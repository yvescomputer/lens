package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

// TestInsertWaitsForMemory takes away the memory that the hot buffer needs. Events that are
// in the log must then wait, not disappear, and the health check must say so.
func TestInsertWaitsForMemory(t *testing.T) {
	opt := testOptions(t, t.TempDir())
	opt.MemoryMB = 128
	e, err := Open(context.Background(), opt)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.mustAppend(t, web, numbered(0, 10)...)
	conn, err := e.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "CREATE TABLE hog (x VARCHAR)"); err != nil {
		t.Fatal(err)
	}
	for size := 1 << 20; size > 1<<10; { // fill up to the last kilobytes
		if _, err := conn.ExecContext(context.Background(), fmt.Sprintf("INSERT INTO hog SELECT repeat(chr(CAST(65 + i %% 26 AS INTEGER)), 1000) FROM range(%d) t(i)", size/1000+1)); err != nil {
			size /= 2
		}
	}
	big := numbered(10, 2000)
	for i := range big {
		big[i].Message = strings.Repeat("y", 1000)
	}
	done := make(chan error, 1)
	go func() { done <- e.Append(context.Background(), web, big, 2_000_000) }()
	deadline := time.Now().Add(20 * time.Second)
	for e.Healthy(context.Background()) == nil {
		if time.Now().After(deadline) {
			t.Fatal("the health check never failed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := conn.ExecContext(context.Background(), "DROP TABLE hog"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the append did not go on")
	}
	if err := e.Healthy(context.Background()); err != nil {
		t.Error(err)
	}
	if n := e.count(t, web); n != 2010 {
		t.Error(n)
	}
	e.flushNow(t, web) // the counted rows match the stored ones
	if n := e.count(t, web); n != 2010 {
		t.Error(n)
	}
}

// TestVeryManyFields sends more different attributes than the catalog lists.
func TestVeryManyFields(t *testing.T) {
	e := openTest(t, t.TempDir())
	const n = 6000
	for b := range 6 {
		var evs []core.Event
		for i := range n / 6 {
			k := b*n/6 + i
			evs = append(evs, core.Event{ID: fmt.Sprintf("m%05d", k), Time: t0, Attrs: map[string]any{fmt.Sprintf("dyn.%05d", k): k, "same": 1}})
		}
		e.mustAppend(t, web, evs...)
		if b%2 == 0 {
			e.flushNow(t, web)
		}
	}
	for range 2 {
		for _, k := range []int{0, 999, 1500, 3000, 4500, n - 1} {
			if got := e.mustQuery(t, web, fmt.Sprintf("web | where ['dyn.%05d'] == %d | project _id", k, k)); len(got) != 1 || got[0][0] != fmt.Sprintf("m%05d", k) {
				t.Errorf("field %d: %v", k, got)
			}
		}
		if got := e.mustQuery(t, web, "web | where same == 1 | count")[0][0]; got != int64(n) {
			t.Error(got)
		}
		fields, err := e.Fields(context.Background(), web)
		if err != nil || len(fields) > maxPaths+10 {
			t.Errorf("%d fields, %v", len(fields), err)
		}
		e.flushNow(t, web)
		for {
			ok, err := e.compact(context.Background(), e.datasets[web.ID], t0.AddDate(0, 0, 9))
			if err != nil {
				t.Fatal(err)
			}
			if !ok {
				break
			}
		}
	}
}

// TestSlowTail does not read from a tail. Ingest must not wait for it.
func TestSlowTail(t *testing.T) {
	e := openTest(t, t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := e.Tail(ctx, web, "")
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	for i := range 20 {
		e.mustAppend(t, web, numbered(i*1000, 1000)...)
		time.Sleep(tailEvery / 4)
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Error("appending took", d)
	}
	time.Sleep(2 * tailEvery)
	if n := len(ch); n == 0 || n > 2*tailBatch {
		t.Error("buffered", n)
	}
}

// A reader that stops may hold a few large events, not all that match.
func TestSlowTailOfLargeEvents(t *testing.T) {
	e := openTest(t, t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := e.Tail(ctx, web, "")
	if err != nil {
		t.Fatal(err)
	}
	const size = 500 << 10
	for i := range 6 {
		evs := numbered(i*10, 10)
		for j := range evs {
			evs[j].Attrs["big"] = strings.Repeat("x", size)
		}
		e.mustAppend(t, web, evs...)
		time.Sleep(2 * tailEvery)
	}
	if n := len(ch); n == 0 || n > tailBytes/size {
		t.Errorf("%d events of 500 KB wait for the reader", n)
	}
	for len(ch) > 0 {
		<-ch
	}
	e.mustAppend(t, web, numbered(100, 1)...)
	// On a slow machine a check of the last batch may still have been running. next fails when nothing comes.
	for next(t, ch).ID != numbered(100, 1)[0].ID {
	}
}

// Rows are read in storage order. A result over the size limit has to keep its first rows.
func TestLargeResultKeepsItsFirstRows(t *testing.T) {
	e := openTest(t, t.TempDir())
	for i := range 8 {
		evs := numbered(i*10, 10)
		for j := range evs {
			evs[j].Attrs["big"] = strings.Repeat("x", 1_000_000)
		}
		e.mustAppend(t, web, evs...)
	}
	res, err := e.query(web, "web | sort by n desc", 80)
	if err != nil || !res.Truncated || len(res.Rows) < 50 || len(res.Rows) > 67 {
		t.Fatalf("%d rows, truncated %v, %v", len(res.Rows), res.Truncated, err)
	}
	for i, r := range res.Rows {
		for _, v := range r {
			if m, ok := v.(map[string]any); ok && m["n"] != int64(79-i) {
				t.Fatalf("row %d is event %v", i, m["n"])
			}
		}
	}
}
