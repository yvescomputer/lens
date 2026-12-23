package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

// A damaged segment must not take the rest of the dataset with it, and never gives wrong rows.
func TestDamagedSegments(t *testing.T) {
	dir := t.TempDir()
	e := openTest(t, dir)
	for i := range 8 {
		e.mustAppend(t, web, numbered(i*100, 100)...)
		e.flushNow(t, web)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	files := e.segmentFiles(t)
	change := func(file string, fn func([]byte) []byte) {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, fn(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	change(files[0], func(b []byte) []byte { return b[:len(b)/2] })
	change(files[1], func([]byte) []byte { return nil })
	if err := os.Remove(files[2]); err != nil {
		t.Fatal(err)
	}
	e = openTest(t, dir)
	if n := e.count(t, web); n != 500 {
		t.Errorf("%d events after three files were lost, want 500", n)
	}
	// Bits changed in the middle are found while reading. Queries that need them say so.
	d := e.datasets[web.ID]
	bad := d.segs[0]
	change(filepath.Join(e.segDir, bad.path), func(b []byte) []byte {
		for i := 4; i < len(b)*3/4; i++ {
			b[i] ^= 1
		}
		return b
	})
	if res, err := e.query(web, "web | summarize count() by message", 0); err == nil {
		t.Errorf("%d rows from a damaged file", len(res.Rows))
	}
	for range 2 { // merging fails once and then leaves these files alone
		e.mustAppend(t, web, numbered(1000, 1)...)
		e.flushNow(t, web)
	}
	if ok, err := e.compact(context.Background(), d, t0.AddDate(0, 0, 9)); err == nil {
		t.Error("merged a damaged file", ok)
	}
	if _, err := e.compact(context.Background(), d, t0.AddDate(0, 0, 9)); err != nil {
		t.Error("tried the same again:", err)
	}
}

// copyWhen opens an engine that copies its directory at a step, as a crash would leave it.
func copyWhen(t *testing.T, step string, do func(e *Engine)) (*Engine, bool) {
	t.Helper()
	dir, crashed := t.TempDir(), t.TempDir()
	armed, copied := false, false
	opt := testOptions(t, dir)
	e, err := open(context.Background(), opt, func(s string) {
		if armed && s == step && !copied {
			copied = true
			if err := os.CopyFS(crashed, os.DirFS(dir)); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	e.mustAppend(t, web, numbered(0, 100)...)
	e.mustAppend(t, other, numbered(0, 100)...)
	e.flushNow(t, web)
	e.mustAppend(t, web, numbered(100, 100)...)
	armed = true
	do(e)
	if !copied {
		t.Fatal("never reached", step)
	}
	return openTest(t, crashed), copied
}

func TestCrashWhileDropping(t *testing.T) {
	for _, step := range []string{"segments-retired", "before-trim", "after-trim"} {
		e, _ := copyWhen(t, step, func(e *Engine) {
			if err := e.DropDataset(context.Background(), web); err != nil {
				t.Fatal(err)
			}
		})
		if n := e.count(t, web); n != 0 {
			t.Errorf("%s: %d events are back", step, n)
		}
		if n := e.count(t, other); n != 100 {
			t.Errorf("%s: %d events of the other org", step, n)
		}
		if files := e.segmentFiles(t); len(files) != 0 {
			t.Errorf("%s: files are left: %v", step, files)
		}
	}
	e, _ := copyWhen(t, "segments-retired", func(e *Engine) {
		short := web
		short.RetentionDays = 1
		old := numbered(500, 1)
		old[0].Time = time.Now().AddDate(0, 0, -20)
		e.mustAppend(t, web, old...)
		e.flushNow(t, web)
		if err := e.EnforceRetention(context.Background(), []core.DatasetRef{short}); err != nil {
			t.Fatal(err)
		}
	})
	n := 0
	for _, s := range e.datasets[web.ID].segs {
		if s.max < time.Now().AddDate(0, 0, -1).UnixMicro() {
			t.Error("an old segment is back")
		}
		n++
	}
	if files := e.segmentFiles(t); len(files) != n {
		t.Errorf("%d files for %d segments", len(files), n)
	}
}
