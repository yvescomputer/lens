package engine

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

func openSmall(t *testing.T, dir string, memoryMB int) *Engine {
	t.Helper()
	opt := testOptions(t, dir)
	opt.MemoryMB = memoryMB
	e, err := Open(context.Background(), opt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}

func tooLarge(err error) bool {
	var e *core.Error
	return errors.As(err, &e) && e.Code == "query_too_large"
}

// Queries that use up all memory must fail alone. The events of others still get stored.
func TestHungryQueriesDoNotStopIngest(t *testing.T) {
	e := openSmall(t, t.TempDir(), 200)
	r := rand.New(rand.NewPCG(1, 2))
	for b := range 60 {
		evs := numbered(b*5000, 5000)
		for i := range evs {
			evs[i].Attrs["d"], evs[i].Attrs["u"] = r.Float64(), fmt.Sprintf("usr_%x", r.Uint64())
		}
		e.mustAppend(t, web, evs...)
		if b%20 == 19 {
			e.flushNow(t, web)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var failed atomic.Int64
	done := make(chan struct{})
	for range 4 {
		go func() {
			defer func() { done <- struct{}{} }()
			for ctx.Err() == nil {
				if _, err := e.query(web, "web | summarize arg_max(d, *) by n", 0); err != nil {
					failed.Add(1)
				}
			}
		}()
	}
	n := 0
	for began := time.Now(); time.Since(began) < 8*time.Second; n++ {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		if err := e.Append(ctx, other, numbered(n%50*500, 500), 100_000); err != nil {
			t.Fatalf("append %d: %v", n, err)
		}
		cancel()
	}
	cancel()
	for range 4 {
		<-done
	}
	if failed.Load() == 0 {
		t.Error("no query ran out of memory, so this tests nothing")
	}
	if got := e.count(t, other); got != int64(n*500) {
		t.Errorf("%d of %d events", got, n*500)
	}
}

// Taking large lists apart needs many times their size. They must reach a segment anyway, or
// the hot buffer stays full for everyone and the server cannot start again.
func TestFlushOfLargeLists(t *testing.T) {
	dir := t.TempDir()
	e := openSmall(t, dir, 200)
	list := make([]any, 100_000)
	for i := range list {
		list[i] = i
	}
	for i := range 6 {
		evs := numbered(i*10, 10)
		for j := range evs {
			evs[j].Attrs["list"] = list
		}
		e.mustAppend(t, web, evs...)
	}
	e.flushNow(t, web)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = openSmall(t, dir, 200)
	if n := e.count(t, web); n != 60 {
		t.Error(n)
	}
	if got := e.mustQuery(t, web, "web | where _id == 'ev_000033' | project n"); len(got) != 1 || got[0][0] != int64(33) {
		t.Error(got)
	}
	if res, err := e.query(web, "web | sort by _time asc", 3); err != nil || len(res.Rows) == 0 {
		t.Error("whole events:", err)
	}
}

// A batch may be much larger in memory than on the wire, so it is stored in parts.
func TestAppendInParts(t *testing.T) {
	e := openTest(t, t.TempDir())
	evs := numbered(0, 50)
	for i := range evs {
		evs[i].Attrs["big"] = strings.Repeat("x", 1_000_000)
	}
	before := e.wal.next
	e.mustAppend(t, web, evs...)
	if n := e.wal.next - before; n != 3 {
		t.Errorf("%d log records", n)
	}
	if n := e.count(t, web); n != 50 {
		t.Error(n)
	}
	var raw int64
	for _, st := range e.datasets[web.ID].active.parts {
		raw += st.raw
	}
	if raw < 50*300-10 || raw > 50*300 {
		t.Error("raw bytes", raw)
	}
}

// DuckDB takes about a hundred bytes of memory outside its limit for every byte of SQL. Each
// of the nested objects here is read from all the fields inside.
func TestQueryOverManyColumns(t *testing.T) {
	e := openTest(t, t.TempDir())
	const depth = 25
	inner := map[string]any{}
	for i := range 900 {
		inner[fmt.Sprintf("f%d", i)] = 1
	}
	for range depth - 1 {
		inner = map[string]any{"a": inner}
	}
	for i := range 12 {
		ev := numbered(i, 1)[0]
		ev.Attrs = map[string]any{"a": inner}
		e.mustAppend(t, web, ev)
		e.flushNow(t, web)
	}
	conds := make([]string, depth)
	for i := range conds {
		conds[i] = "isnull(a" + strings.Repeat(".a", i) + ")"
	}
	_, err := e.query(web, "web | where "+strings.Join(conds, " or "), 0)
	if !tooLarge(err) || !strings.Contains(err.Error(), "too many fields") {
		t.Error(err)
	}
	if n := e.mustQuery(t, web, "web | where isnotnull(a"+strings.Repeat(".a", depth-1)+") | count")[0][0]; n != int64(12) {
		t.Error(n)
	}
}

func TestLongLists(t *testing.T) {
	e := openTest(t, t.TempDir())
	evs := numbered(0, 60)
	for i := range evs {
		evs[i].Message = fmt.Sprint(i, strings.Repeat("x", 100_000))
	}
	e.mustAppend(t, web, evs...)
	for _, f := range []string{"make_list(message)", "make_set(message)", "topk(message, 100)"} {
		if _, err := e.query(web, "web | summarize "+f, 0); !tooLarge(err) {
			t.Errorf("%s: %v", f, err)
		}
	}
	for _, f := range []string{"make_list(message, 10)", "make_set(message, 10)", "topk(message, 10)"} {
		if got := e.mustQuery(t, web, "web | summarize x = "+f+" | project array_length(x)")[0][0]; got != int64(10) {
			t.Errorf("%s: %v", f, got)
		}
	}
}

// Many has conditions in one has_any are tested together and must find the same.
func TestLongHasAny(t *testing.T) {
	e := openTest(t, t.TempDir())
	texts := []string{"alpha beta", "alphabet", "a.b", "axb", "GAMMA!", "x-", "-", "delta_1", "naïve", "", "end z9", "z99"}
	evs := numbered(0, len(texts))
	for i := range evs {
		evs[i].Message = texts[i]
	}
	e.mustAppend(t, web, evs...)
	words := []string{"beta", "a.b", "gamma", "-", "x-", "delta", "na", "z9", "nope", "(", "\\", "1"}
	var single, list []string
	for _, w := range words {
		lit := "'" + strings.ReplaceAll(w, `\`, `\\`) + "'"
		single, list = append(single, "message has "+lit), append(list, lit)
	}
	want := rowsJSON(t, e.mustQuery(t, web, "web | where "+strings.Join(single, " or ")+" | sort by _time asc | project message"))
	got := rowsJSON(t, e.mustQuery(t, web, "web | where message has_any ("+strings.Join(list, ", ")+") | sort by _time asc | project message"))
	if got != want || !strings.Contains(want, "GAMMA") {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// Every regular expression takes megabytes per thread that DuckDB does not count.
func TestManyRegexes(t *testing.T) {
	e := openTest(t, t.TempDir())
	e.mustAppend(t, web, numbered(0, 1)...)
	conds := make([]string, 101)
	for i := range conds {
		conds[i] = fmt.Sprintf("message has 'w%d'", i)
	}
	if _, err := e.query(web, "web | where "+strings.Join(conds, " or "), 0); err == nil || !strings.Contains(err.Error(), "at most 100") {
		t.Error(err)
	}
	if _, err := e.query(web, "web | where "+strings.Join(conds[:100], " or "), 0); err != nil {
		t.Error(err)
	}
}

// One org with slow queries must leave slots for the others.
func TestSlotsAreShared(t *testing.T) {
	e := openTest(t, t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan func(), 100)
	for range 100 {
		go func() {
			_, done, err := e.slot(ctx, web.OrgID)
			if err != nil {
				done = func() {}
			}
			started <- done
		}()
	}
	for range cap(e.slots) / 2 {
		defer (<-started)()
	}
	quick, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	_, done, err := e.slot(quick, other.OrgID)
	if err != nil {
		t.Fatal("another org waits:", err)
	}
	done()
	cancel()
	for range 100 - cap(e.slots)/2 {
		(<-started)()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.shares) != 1 || e.shares[web.OrgID].users != cap(e.slots)/2 {
		t.Error("shares are left behind", len(e.shares))
	}
}

// Fields that the full catalog cannot take must not make every batch build the schema again.
func TestFullCatalogKeepsItsSchema(t *testing.T) {
	e := openTest(t, t.TempDir())
	fields := func(from, n int) core.Event {
		ev := numbered(from, 1)[0]
		for i := range n {
			ev.Attrs[fmt.Sprintf("f%d", from+i)] = 1
		}
		return ev
	}
	for i := range 12 {
		e.mustAppend(t, web, fields(i*500, 500))
	}
	e.count(t, web)
	d := e.datasets[web.ID]
	e.mu.Lock()
	before := d.schema
	e.mu.Unlock()
	e.mustAppend(t, web, fields(100_000, 500))
	e.mu.Lock()
	defer e.mu.Unlock()
	if before == nil || d.schema != before {
		t.Error("the schema was thrown away")
	}
}

// Looking for the closest name takes milliseconds per unknown field, so only a few get one.
func TestManyUnknownFields(t *testing.T) {
	e := openTest(t, t.TempDir())
	ev := numbered(0, 1)
	for i := range 990 {
		ev[0].Attrs[fmt.Sprintf("%s%04d", strings.Repeat("abcdefghij", 6), i)] = 1
	}
	e.mustAppend(t, web, ev...)
	names := make([]string, 290)
	for i := range names {
		names[i] = fmt.Sprintf("f%04d%s", i, strings.Repeat("x", 59))
	}
	began := time.Now()
	res, err := e.query(web, "web | project "+strings.Join(names, ", "), 0)
	if err != nil || len(res.Warnings) != 5 {
		t.Error(res, err)
	}
	if took := time.Since(began); took > 5*time.Second { // a slow machine with -race needs one
		t.Error("took", took)
	}
}

func TestPatternsOfRandomText(t *testing.T) {
	d := newDrain()
	word := func(i int) string {
		return strings.Map(func(r rune) rune { return r - '0' + 'a' }, fmt.Sprintf("%06d", i))
	}
	for i := range 2 * maxClusters {
		c := d.add(word(i) + " " + word(i+7) + " " + word(i+13))
		c.count++
	}
	if len(d.all) > maxClusters+maxGroupSize {
		t.Error(len(d.all), "clusters")
	}
}

// A column of more than 100 MB gets several pages, and DuckDB 2.0.1 fails to skip encrypted
// pages. So flushes are split, and compaction stops before that size.
func TestSkippingInLargeSegments(t *testing.T) {
	e := openSmall(t, t.TempDir(), 3000)
	r := rand.New(rand.NewPCG(3, 4))
	text := make([]byte, 40_000)
	for i := range text {
		text[i] = 'a' + byte(r.IntN(26))
	}
	check := func(when string, n int) {
		t.Helper()
		for from := 0; from < n; from += n / 10 {
			q := fmt.Sprintf("web | where _time >= datetime(%s) | summarize count(), countif(strlen(message) == %d)", numbered(from, 1)[0].Time.Format(time.RFC3339), len(text))
			if got := e.mustQuery(t, web, q)[0]; got[0] != int64(n-from) || got[1] != int64(n-from) {
				t.Fatalf("%s, from %d: %v", when, from, got)
			}
		}
		if res, err := e.query(web, "web | sort by _time desc", 20); err != nil || res.Rows[0][1] != numbered(n-1, 1)[0].ID {
			t.Fatalf("%s: newest events: %v", when, err)
		}
	}
	n := 0
	add := func(count int) {
		for ; count > 0; count -= 250 {
			evs := numbered(n, 250)
			for i := range evs {
				evs[i].Message = string(text[n+i:]) + string(text[:n+i]) // all different, or they are stored once
			}
			e.mustAppend(t, web, evs...)
			n += 250
		}
	}
	add(4000)
	e.flushNow(t, web)
	check("one flush of 160 MB", n)
	for range 6 {
		add(500)
		e.flushNow(t, web)
	}
	for {
		if ok, err := e.compact(context.Background(), e.datasets[web.ID], t0.AddDate(0, 0, 9)); err != nil {
			t.Fatal(err)
		} else if !ok {
			break
		}
	}
	check("compacted", n)
	if s := len(e.datasets[web.ID].segs); s > 5 {
		t.Error(s, "segments")
	}
}
