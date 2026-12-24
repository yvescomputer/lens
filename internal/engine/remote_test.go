package engine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/objects/objecttest"
)

func openRemote(t *testing.T, dir string, s *objecttest.Server, change func(*Options)) *Engine {
	t.Helper()
	opt := testOptions(t, dir)
	opt.Remote = objecttest.Bucket(t, s.URL)
	if change != nil {
		change(&opt)
	}
	e, err := Open(context.Background(), opt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}

func (e *Engine) mustSync(t *testing.T, now time.Time) {
	t.Helper()
	if err := e.syncRemote(context.Background(), now); err != nil {
		t.Fatal(err)
	}
}

// days stores 100 events on each of n days, in one segment a day.
func (e *Engine) days(t *testing.T, ds core.DatasetRef, n int) {
	t.Helper()
	for day := range n {
		events := numbered(day*100, 100)
		for i := range events {
			events[i].Time = t0.AddDate(0, 0, day).Add(time.Duration(i) * time.Second)
		}
		e.mustAppend(t, ds, events...)
	}
	e.flushNow(t, ds)
}

func errorCode(err error) string {
	var known *core.Error
	if errors.As(err, &known) {
		return known.Code
	}
	return ""
}

const everything = 1 << 40 // more room than there is, so all idle files have to go

func TestRemote(t *testing.T) {
	for _, versioned := range []bool{false, true} {
		s := objecttest.New(t)
		s.Versioned = versioned
		dir := t.TempDir()
		e := openRemote(t, dir, s, nil)
		e.days(t, web, 5)
		e.days(t, other, 3)
		e.mustSync(t, time.Now())
		if n := len(s.Keys()); n != 0 {
			t.Fatalf("%d new segments were stored before they could be merged", n)
		}
		later := time.Now().Add(2 * time.Hour)
		e.mustSync(t, later)
		e.mustSync(t, later)
		if len(s.Keys()) != 8 || s.Calls("PUT") != 8 {
			t.Fatalf("%d objects after %d uploads, want 8", len(s.Keys()), s.Calls("PUT"))
		}
		for _, key := range s.Keys() {
			s.Change(key, func(b []byte) []byte {
				if bytes.Contains(b, []byte("event number")) || bytes.Contains(b, []byte("message")) {
					t.Error("the storage can read", key)
				}
				return b
			})
		}
		before := e.DiskBytes()
		if len(e.segmentFiles(t)) != 8 {
			t.Error("files went although there is room")
		}
		e.evict(everything)
		if files := e.segmentFiles(t); len(files) != 0 || e.segBytes.Load() != 0 || before == 0 {
			t.Errorf("still here: %v, %d bytes", files, e.segBytes.Load())
		}
		if st, err := e.Stats(context.Background(), web); err != nil || st.Events != 500 || st.StoredBytes == 0 {
			t.Error("statistics without files:", st, err)
		}

		// A query brings back the days it needs and no others.
		one := core.QueryRequest{Query: "web | count", Start: t0.AddDate(0, 0, 2), End: t0.AddDate(0, 0, 3), Resolve: func(context.Context, string) (core.DatasetRef, error) { return web, nil }}
		if r, err := e.Query(context.Background(), one); err != nil || r.Rows[0][0] != int64(100) {
			t.Fatal(r, err)
		}
		if n := len(e.segmentFiles(t)); n != 1 || s.Calls("GET") != 1 {
			t.Errorf("%d files after a query for one day, %d downloads", n, s.Calls("GET"))
		}
		if n := e.count(t, web); n != 500 || s.Calls("GET") != 5 {
			t.Errorf("%d events, %d downloads", n, s.Calls("GET"))
		}
		if e.count(t, web); s.Calls("GET") != 5 {
			t.Error("loaded files again that are here")
		}
		e.evict(everything)

		// A start without the files, and without the settings.
		e.stop()
		if _, err := Open(context.Background(), testOptions(t, dir)); err == nil || !strings.Contains(err.Error(), "only in the object storage") {
			t.Fatal("started without the storage its logs are in:", err)
		}
		e = openRemote(t, dir, s, nil)
		if n := e.count(t, web); n != 500 {
			t.Error(n)
		}

		// A late event is merged into its day. The old object stays for backups, then it goes.
		e.evict(everything)
		late := numbered(9999, 1)
		late[0].Time = t0.AddDate(0, 0, 1)
		e.mustAppend(t, web, late...)
		e.flushNow(t, web)
		e.mustSync(t, later) // merges
		e.mustSync(t, later.Add(2*time.Hour))
		if n := len(s.Keys()); n != 9 {
			t.Errorf("%d objects after a merge, want the old one too", n)
		}
		e.mustSync(t, time.Now().Add(keepMerged+time.Hour))
		if n := s.Kept(); n != 8 {
			t.Errorf("%d objects long after a merge", n)
		}
		if n := e.count(t, web); n != 501 {
			t.Error(n)
		}

		// What is deleted here is deleted there at once.
		short := web
		short.RetentionDays = int(time.Since(t0).Hours()/24) - 1
		if err := e.EnforceRetention(context.Background(), []core.DatasetRef{short}); err != nil {
			t.Fatal(err)
		}
		n := e.count(t, web)
		if e.mustSync(t, time.Now()); n >= 501 || n == 0 || s.Kept() != int(n/100)+3 {
			t.Errorf("%d objects for %d events", s.Kept(), n)
		}
		e.evict(everything)
		if err := e.DropDataset(context.Background(), web); err != nil {
			t.Fatal(err)
		}
		if e.mustSync(t, time.Now()); s.Kept() != 3 || e.count(t, other) != 300 {
			t.Errorf("%d objects after dropping a dataset, want the 3 of the other org", s.Kept())
		}
		e.Close()
	}
}

func TestRemoteOutage(t *testing.T) {
	s, dir := objecttest.New(t), t.TempDir()
	e := openRemote(t, dir, s, nil)
	later := time.Now().Add(2 * time.Hour)
	e.days(t, web, 2)
	e.mustSync(t, later)
	e.evict(everything)
	s.Fail(func(string, string) int { return 403 }) // an answer that is not worth repeating
	e.days(t, other, 2)
	if err := e.syncRemote(context.Background(), later); err == nil {
		t.Error("nobody hears about the outage")
	}
	e.evict(everything)
	if n := e.count(t, other); n != 200 {
		t.Errorf("%d of 200 events that were never stored elsewhere", n)
	}
	e.mustAppend(t, web, numbered(5000, 50)...)
	if _, err := e.query(web, "web | count", 0); errorCode(err) != "storage_unavailable" {
		t.Error(err)
	}
	fresh := core.QueryRequest{Query: "web | count", Start: t0.Add(5000 * time.Second), End: t0.AddDate(0, 0, 1), Resolve: func(context.Context, string) (core.DatasetRef, error) { return web, nil }}
	if r, err := e.Query(context.Background(), fresh); err != nil || r.Rows[0][0] != int64(50) {
		t.Error("new logs must work without the storage:", err)
	}
	s.Down(false)
	if n := e.count(t, web); n != 250 {
		t.Error(n)
	}
	e.mustSync(t, later)
	if n := len(s.Keys()); n != 4 {
		t.Errorf("%d objects after the outage", n)
	}

	// A slow storage ends the query, and what arrived is kept.
	e.evict(everything)
	block := make(chan struct{})
	var once sync.Once
	s.Fail(func(method, _ string) int {
		if method == "GET" {
			wait := false
			once.Do(func() { wait = true })
			if wait {
				<-block
			}
		}
		return 0
	})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	d := e.datasets[web.ID]
	if _, err := e.bring(ctx, d.segs); errorCode(err) != "still_loading" {
		t.Error(err)
	}
	close(block)
	if n := e.count(t, web); n != 250 {
		t.Error(n)
	}
}

func TestRemoteDamage(t *testing.T) {
	s, dir := objecttest.New(t), t.TempDir()
	e := openRemote(t, dir, s, nil)
	e.days(t, web, 4)
	e.mustSync(t, time.Now().Add(2*time.Hour))
	e.evict(everything)
	keys := s.Keys()
	s.Change(keys[0], func([]byte) []byte { return nil })
	if n := e.count(t, web); n != 300 {
		t.Errorf("%d events after one object was lost, want 300", n)
	}
	e.evict(everything)
	good := []byte(nil)
	s.Change(keys[1], func(b []byte) []byte {
		good = bytes.Clone(b)
		b[len(b)/2] ^= 1
		return b
	})
	if _, err := e.query(web, "web | count", 0); errorCode(err) != "storage_unavailable" {
		t.Error("changed content:", err)
	}
	for _, f := range e.segmentFiles(t) {
		if strings.HasSuffix(f, filepath.Base(keys[1])) || strings.HasSuffix(f, ".tmp") {
			t.Error("kept what it could not trust:", f)
		}
	}
	s.Change(keys[1], func([]byte) []byte { return good })
	if n := e.count(t, web); n != 300 {
		t.Error(n)
	}
	// A file that was cut off here is replaced from the storage.
	e.stop()
	for _, f := range e.segmentFiles(t) {
		if err := os.Truncate(f, 10); err != nil {
			t.Fatal(err)
		}
	}
	e = openRemote(t, dir, s, nil)
	if n := e.count(t, web); n != 300 {
		t.Error(n)
	}
	if err := e.DropDataset(context.Background(), web); err != nil {
		t.Fatal(err)
	}
	e.mustSync(t, time.Now())
	var left int
	if err := e.opt.DB.QueryRow(`SELECT (SELECT count(*) FROM engine_segments) + (SELECT count(*) FROM engine_remote)`).Scan(&left); err != nil || left != 0 || s.Kept() != 0 {
		t.Errorf("%d rows and %d objects are left, %v", left, s.Kept(), err)
	}
}

// TestRemoteLimit runs everything at once with hardly any room here.
func TestRemoteLimit(t *testing.T) {
	s, dir := objecttest.New(t), t.TempDir()
	const room = 100_000
	e := openRemote(t, dir, s, func(o *Options) {
		o.LocalBytes, o.FlushEvery, o.FlushBytes = room, 40*time.Millisecond, 50<<10
	})
	const days, each = 12, 200
	var writing, reading sync.WaitGroup
	stop := make(chan struct{})
	for w := range 3 {
		writing.Go(func() {
			for b := range days * 10 {
				events := numbered((w*days*10+b)*each, each)
				for i := range events {
					events[i].Time = t0.AddDate(0, 0, b%days).Add(time.Duration(i) * time.Millisecond)
				}
				if err := e.Append(context.Background(), web, events, 5000); err != nil {
					t.Error(err)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
	for r := range 4 {
		reading.Go(func() {
			last := make([]int64, days)
			for n := r; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				day := n % days
				res, err := e.Query(context.Background(), core.QueryRequest{Query: "web | summarize count(), dcount(_id)", Start: t0.AddDate(0, 0, day), End: t0.AddDate(0, 0, day).Add(time.Hour),
					Resolve: func(context.Context, string) (core.DatasetRef, error) { return web, nil }})
				if code := errorCode(err); code == "too_many_queries" || code == "query_too_large" {
					continue // more old logs than there is room for
				}
				if err != nil {
					t.Error(err)
					return
				}
				c, ids := res.Rows[0][0].(int64), res.Rows[0][1].(int64)
				if c < last[day] || c != ids {
					t.Errorf("day %d: count %d after %d, %d ids", day, c, last[day], ids)
				}
				last[day] = c
			}
		})
	}
	writing.Wait()
	close(stop)
	reading.Wait()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		e.mu.Lock()
		hot := e.hotBytes
		e.mu.Unlock()
		if hot == 0 && e.segBytes.Load() <= room {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d bytes are here, and %d in memory", e.segBytes.Load(), hot)
		}
	}
	var sum int64
	for day := range days {
		res, err := e.Query(context.Background(), core.QueryRequest{Query: "web | count", Start: t0.AddDate(0, 0, day), End: t0.AddDate(0, 0, day).Add(time.Hour),
			Resolve: func(context.Context, string) (core.DatasetRef, error) { return web, nil }})
		if err != nil {
			t.Fatal(err)
		}
		sum += res.Rows[0][0].(int64)
	}
	if want := int64(3 * days * 10 * each); sum != want {
		t.Errorf("%d events, want %d", sum, want)
	}
	var here int64
	for _, f := range e.segmentFiles(t) {
		if info, err := os.Stat(f); err == nil {
			here += info.Size()
		}
	}
	if here > room*5/4 {
		t.Errorf("%d bytes on this disk, the limit is %d", here, room)
	}
	if s.Calls("PUT") == 0 || s.Calls("GET") == 0 {
		t.Error("the limit was never reached")
	}
	t.Logf("%d uploads, %d downloads, %d objects, %d bytes here", s.Calls("PUT"), s.Calls("GET"), len(s.Keys()), here)
}
