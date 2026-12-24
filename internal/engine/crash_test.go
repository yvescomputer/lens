package engine

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/objects/objecttest"
	"github.com/yvescomputer/lens/internal/store"
)

// crashSteps are the points at which the child process kills itself with SIGKILL.
var crashSteps = []string{"before-log", "after-log", "after-insert", "segment-copied", "segments-written", "segments-registered", "before-trim", "after-trim", "compaction-written", "compaction-registered",
	"upload-announced", "uploaded", "upload-registered", "evicted", "object-deleted", "fetched"}

// TestCrashChild is the victim. It appends batches, prints every acknowledged one, flushes
// and compacts often, and dies the n-th time it reaches a step.
func TestCrashChild(t *testing.T) {
	dir := os.Getenv("LENS_CRASH_DIR")
	if dir == "" {
		t.Skip("run by TestCrash")
	}
	step := os.Getenv("LENS_CRASH_STEP")
	left, _ := strconv.Atoi(os.Getenv("LENS_CRASH_COUNT"))
	from, _ := strconv.Atoi(os.Getenv("LENS_CRASH_FROM"))
	hook := func(s string) {
		if s != step {
			return
		}
		if left--; left <= 0 {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
	}
	db, err := store.Open(filepath.Join(dir, "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	e, err := open(ctx, Options{Dir: dir, Keys: fakeKeys{}, WALKey: testWALKey, DB: db, Threads: 2, MemoryMB: 512, FlushEvery: time.Hour, Logger: slog.New(slog.DiscardHandler),
		Remote: objecttest.Bucket(t, os.Getenv("LENS_CRASH_REMOTE"))}, hook)
	if err != nil {
		t.Fatal(err)
	}
	for batch := from; batch < from+400; batch++ {
		// Two datasets, so that log files are shared between flushed and unflushed data.
		for _, ds := range []core.DatasetRef{web, other} {
			events := numbered(batch*10, 10)
			if batch%3 == 0 { // a flush then writes two segments
				events[0].Time = events[0].Time.AddDate(0, 0, -1)
			}
			if err := e.Append(ctx, ds, events, 1000); err != nil {
				t.Fatal(err)
			}
			fmt.Printf("ACK %s %d\n", ds.ID, batch)
		}
		if batch%4 == 3 {
			d := e.datasets[web.ID]
			if err := e.flush(ctx, d); err != nil {
				t.Fatal(err)
			}
			if _, err := e.compact(ctx, d, t0.AddDate(0, 0, 9)); err != nil {
				t.Fatal(err)
			}
			if err := e.syncRemote(ctx, time.Now().AddDate(0, 1, 0)); err != nil { // later than merged segments are kept
				t.Fatal(err)
			}
			e.evict(1 << 40)
			if batch%8 == 7 {
				e.count(t, web)
			}
		}
		if batch%9 == 8 {
			if err := e.flush(ctx, e.datasets[other.ID]); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Fatal("never reached " + step)
}

// TestCrash kills the engine at every step, three times in a row on the same data, and
// checks that each acknowledged event exists exactly once.
func TestCrash(t *testing.T) {
	for _, step := range crashSteps {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			dir, remote := t.TempDir(), objecttest.New(t)
			acked := map[string][]int{}
			from := 0
			for round := range 3 {
				cmd := exec.Command(os.Args[0], "-test.run=^TestCrashChild$", "-test.timeout=60s")
				cmd.Env = append(os.Environ(), "LENS_CRASH_DIR="+dir, "LENS_CRASH_STEP="+step, "LENS_CRASH_REMOTE="+remote.URL, fmt.Sprintf("LENS_CRASH_COUNT=%d", 3+2*round), fmt.Sprintf("LENS_CRASH_FROM=%d", from))
				out, err := cmd.Output()
				ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
				if err == nil || !ok || ws.Signal() != syscall.SIGKILL {
					t.Fatalf("the child did not die at the step: %v\n%s", err, out)
				}
				s := bufio.NewScanner(strings.NewReader(string(out)))
				for s.Scan() {
					var ds string
					var batch int
					if n, _ := fmt.Sscanf(s.Text(), "ACK %s %d", &ds, &batch); n == 2 {
						acked[ds] = append(acked[ds], batch)
						from = max(from, batch+1)
					}
				}
				from++ // the batch in flight may be stored without having been acknowledged
				verifyCrash(t, dir, remote, acked)
			}
			if len(acked[web.ID]) < 6 {
				t.Fatalf("only %d batches were acknowledged", len(acked[web.ID]))
			}
		})
	}
}

func verifyCrash(t *testing.T, dir string, remote *objecttest.Server, acked map[string][]int) {
	t.Helper()
	opt := testOptions(t, dir)
	opt.Remote = objecttest.Bucket(t, remote.URL)
	e, err := Open(context.Background(), opt)
	if err != nil {
		t.Fatal(err)
	}
	defer e.stop() // without the flush of Close, so that the next round starts from the crash state
	for _, ds := range []core.DatasetRef{web, other} {
		got := map[int]int{}
		for _, r := range e.mustQuery(t, ds, "web | summarize c = count() by _id | summarize count(), max(c) by first = bin(toint(substring(_id, 3)), 10)") {
			batch := int(r[0].(int64) / 10)
			got[batch] = int(r[1].(int64))
			if r[2].(int64) != 1 {
				t.Errorf("%s: batch %d has an event %d times", ds.ID, batch, r[2])
			}
		}
		for _, b := range acked[ds.ID] {
			if got[b] != 10 {
				t.Errorf("%s: acknowledged batch %d has %d of 10 events", ds.ID, b, got[b])
			}
			delete(got, b)
		}
		for b, n := range got { // written but not acknowledged: whole batches only
			if n != 10 {
				t.Errorf("%s: batch %d is stored in part, %d of 10 events", ds.ID, b, n)
			}
		}
	}
	// Only registered files may be left.
	var files []string
	_ = filepath.WalkDir(e.segDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	n := 0
	for _, d := range e.datasets {
		n += len(d.segs)
	}
	if len(files) != n { // the queries above brought all of them back
		t.Errorf("%d segment files for %d registered segments", len(files), n)
	}
	for _, key := range remote.Keys() {
		var known int
		if err := e.opt.DB.QueryRow(`SELECT count(*) FROM engine_remote WHERE 'segments/' || path = ?`, key).Scan(&known); err != nil || known != 1 {
			t.Error("nobody will ever delete", key, err)
		}
	}
}

// TestTornLog cuts and corrupts the log at many places. Every record before the damage must
// survive, and nothing half written may appear.
func TestTornLog(t *testing.T) {
	src := t.TempDir()
	e, err := Open(context.Background(), testOptions(t, src))
	if err != nil {
		t.Fatal(err)
	}
	var ends []int64 // size of the log after each batch of 10
	for i := range 5 {
		e.mustAppend(t, web, numbered(i*10, 10)...)
		ends = append(ends, e.wal.cur.size)
	}
	path := e.wal.cur.path
	e.stop()
	full, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(full), "event number") || strings.Contains(string(full), "org_a") {
		t.Fatal("the log contains plain text")
	}
	reopen := func(t *testing.T, content []byte) (int64, error) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "wal"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "wal", filepath.Base(path)), content, 0o600); err != nil {
			t.Fatal(err)
		}
		e, err := Open(context.Background(), testOptions(t, dir))
		if err != nil {
			return 0, err
		}
		defer e.stop()
		n := e.count(t, web)
		e.mustAppend(t, web, numbered(1000, 10)...) // and it keeps working
		if m := e.count(t, web); m != n+10 {
			t.Errorf("%d events after appending 10 to %d", m, n)
		}
		return n, nil
	}
	cuts := []int64{0, 5, int64(walFileStart) - 1, int64(walFileStart), int64(walFileStart) + 2}
	for i, end := range ends {
		cuts = append(cuts, end-1, end)
		if i+1 < len(ends) {
			cuts = append(cuts, end+3, (end+ends[i+1])/2)
		}
	}
	for _, cut := range cuts {
		want := int64(0)
		for _, end := range ends {
			if cut >= end {
				want += 10
			}
		}
		if n, err := reopen(t, full[:cut]); err != nil || n != want {
			t.Errorf("cut at %d: %d events, want %d (%v)", cut, n, want, err)
		}
	}
	damage := func(at int64) []byte {
		b := slices.Clone(full)
		b[at] ^= 1
		return b
	}
	if n, err := reopen(t, damage(ends[4]-20)); err != nil || n != 40 {
		t.Errorf("last record damaged: %d events, want 40 (%v)", n, err)
	}
	if n, err := reopen(t, damage(ends[1]+40)); err != nil || n != 40 {
		t.Errorf("a record in the middle damaged: %d events, want 40 (%v)", n, err)
	}
	// A damaged length hides where the next record starts.
	for _, at := range []int64{int64(walFileStart), ends[0], ends[1] + 1, ends[2] + 2, ends[1] + 3} {
		if n, err := reopen(t, damage(at)); err != nil || n != 40 {
			t.Errorf("length at %d damaged: %d events, want 40 (%v)", at, n, err)
		}
	}
	// Records cannot be moved: swapping two makes both unreadable.
	swapped := slices.Clone(full[:ends[0]])
	swapped = append(swapped, full[ends[1]:ends[2]]...)
	swapped = append(swapped, full[ends[0]:ends[1]]...)
	swapped = append(swapped, full[ends[2]:]...)
	if n, err := reopen(t, swapped); err != nil || n != 30 {
		t.Errorf("two records swapped: %d events, want 30 (%v)", n, err)
	}
	if _, err := reopen(t, damage(12)); err == nil {
		t.Error("a damaged header must stop the start, not lose the file")
	}
	opt := testOptions(t, src)
	opt.WALKey = append([]byte{1}, testWALKey[1:]...)
	if _, err := Open(context.Background(), opt); err == nil || !strings.Contains(err.Error(), "root key") {
		t.Errorf("a wrong key must be reported, got %v", err)
	}
}
