package engine

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/store"
)

type fakeKeys struct{}

func (fakeKeys) DataKey(_ context.Context, org string) ([]byte, error) {
	k := sha256.Sum256([]byte("test key of " + org))
	return k[:], nil
}

var (
	testWALKey = make([]byte, 32)
	web        = core.DatasetRef{OrgID: "org_a", ID: "ds_web", Name: "web", RetentionDays: 30}
	other      = core.DatasetRef{OrgID: "org_b", ID: "ds_other", Name: "web", RetentionDays: 30}
)

func testOptions(tb testing.TB, dir string) Options {
	tb.Helper()
	db, err := store.Open(filepath.Join(dir, "meta.db"))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { db.Close() })
	return Options{Dir: dir, Keys: fakeKeys{}, WALKey: testWALKey, DB: db, Threads: 4, MemoryMB: 2048, FlushEvery: time.Hour, Logger: slog.New(slog.NewTextHandler(tb.Output(), nil))}
}

func openTest(tb testing.TB, dir string) *Engine {
	tb.Helper()
	e, err := Open(context.Background(), testOptions(tb, dir))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { e.Close() })
	return e
}

func (e *Engine) mustAppend(tb testing.TB, ds core.DatasetRef, events ...core.Event) {
	tb.Helper()
	if err := e.Append(context.Background(), ds, events, int64(len(events)*300)); err != nil {
		tb.Fatal(err)
	}
}

func (e *Engine) flushNow(tb testing.TB, ds core.DatasetRef) {
	tb.Helper()
	d, err := e.lookup(context.Background(), ds)
	if err != nil || d == nil {
		tb.Fatal("no dataset", err)
	}
	if err := e.flush(context.Background(), d); err != nil {
		tb.Fatal(err)
	}
}

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func (e *Engine) query(ds core.DatasetRef, q string, limit int) (*core.QueryResult, error) {
	return e.Query(context.Background(), core.QueryRequest{Query: q, Start: t0.Add(-240 * time.Hour), End: t0.Add(240 * time.Hour), Limit: limit,
		Resolve: func(context.Context, string) (core.DatasetRef, error) { return ds, nil }})
}

func (e *Engine) mustQuery(tb testing.TB, ds core.DatasetRef, q string) [][]any {
	tb.Helper()
	r, err := e.query(ds, q, 0)
	if err != nil {
		tb.Fatalf("%s\n%v", q, err)
	}
	return r.Rows
}

func (e *Engine) count(tb testing.TB, ds core.DatasetRef) int64 {
	tb.Helper()
	return e.mustQuery(tb, ds, "web | count")[0][0].(int64)
}

func numbered(from, n int) []core.Event {
	out := make([]core.Event, n)
	for i := range out {
		out[i] = core.Event{ID: fmt.Sprintf("ev_%06d", from+i), Time: t0.Add(time.Duration(from+i) * time.Second), Level: "info", Service: "web", Message: fmt.Sprintf("event number %d", from+i), Attrs: map[string]any{"n": from + i}}
	}
	return out
}

func TestSmoke(t *testing.T) {
	e := openTest(t, t.TempDir())
	e.mustAppend(t, web, numbered(0, 100)...)
	for range 2 {
		if n := e.count(t, web); n != 100 {
			t.Fatal(n)
		}
		for _, q := range []string{"web | where n > 50 | summarize count(), avg(n) by service", "web | take 2", "web | summarize count() by bin(_time, 1m)", `web | search "number 42"`} {
			r, err := e.query(web, q, 0)
			if err != nil {
				t.Fatal(q, err)
			}
			t.Log(q, r.Columns, r.Rows, r.Stats)
		}
		e.flushNow(t, web)
	}
}
