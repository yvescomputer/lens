package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

func next(t *testing.T, ch <-chan core.Event) core.Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("the tail ended")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event arrived")
	}
	return core.Event{}
}

func TestTail(t *testing.T) {
	e := openTest(t, t.TempDir())
	if _, err := e.Tail(context.Background(), web, "level = = 3"); err == nil {
		t.Fatal("a broken filter must fail at once")
	}
	e.mustAppend(t, web, numbered(0, 10)...) // before the tail: not delivered
	ctx, cancel := context.WithCancel(context.Background())
	all, err := e.Tail(ctx, web, "")
	if err != nil {
		t.Fatal(err)
	}
	some, err := e.Tail(ctx, web, `n % 2 == 1 and fresh == "yes"`) // fresh is unknown so far
	if err != nil {
		t.Fatal(err)
	}
	late := func(from int) []core.Event {
		evs := numbered(from, 4)
		for i := range evs {
			evs[i].Attrs["fresh"] = "yes"
			evs[i].Time = t0.AddDate(-1, 0, 0) // old event times still count as new arrivals
		}
		return evs
	}
	for round := range 3 {
		from := 100 + 10*round
		e.mustAppend(t, web, late(from)...)
		e.flushNow(t, web) // before the tail looked at the rows
		for i := range 4 {
			if ev := next(t, all); ev.ID != numbered(from+i, 1)[0].ID || ev.Attrs["fresh"] != "yes" {
				t.Errorf("round %d: got %+v", round, ev)
			}
		}
		if a, b := next(t, some), next(t, some); a.Attrs["n"] != int64(from+1) || b.Attrs["n"] != int64(from+3) {
			t.Errorf("filtered: %v %v", a.Attrs, b.Attrs)
		}
	}
	e.mustAppend(t, other, numbered(0, 1)...)
	select {
	case ev := <-all:
		t.Errorf("unexpected %+v", ev)
	case <-time.After(2 * tailEvery):
	}
	cancel()
	for _, ch := range []<-chan core.Event{all, some} {
		select {
		case _, ok := <-ch:
			if ok {
				t.Error("an extra event")
			}
		case <-time.After(5 * time.Second):
			t.Error("the channel stays open after cancel")
		}
	}
	d := e.datasets[web.ID]
	for i := 0; ; i++ { // everything held is given back
		e.mu.Lock()
		n := len(d.tails)
		e.mu.Unlock()
		if n == 0 {
			break
		}
		if i > 100 {
			t.Fatal("tails left")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var tables int
	if err := e.db.QueryRow("SELECT count(*) FROM duckdb_tables() WHERE table_name LIKE 'h%'").Scan(&tables); err != nil || tables != 1 {
		t.Errorf("%d hot tables left, want the one of the other dataset (%v)", tables, err)
	}
}

func TestSurrounding(t *testing.T) {
	e := openTest(t, t.TempDir())
	evs := numbered(0, 60)
	for i := range evs {
		evs[i].Time = t0.Add(time.Duration(i/5) * time.Hour) // five events share each time
	}
	e.mustAppend(t, web, evs[:30]...)
	e.flushNow(t, web)
	e.mustAppend(t, web, evs[30:]...)
	for _, c := range []struct{ at, before, after, from, to int }{{30, 7, 8, 23, 39}, {0, 5, 2, 0, 3}, {59, 2, 5, 57, 60}, {12, 0, 0, 12, 13}, {32, 100, 100, 0, 60}} {
		got, err := e.Surrounding(context.Background(), web, evs[c.at].ID, c.before, c.after)
		if err != nil {
			t.Fatal(err)
		}
		var ids, want []string
		for _, ev := range got {
			ids = append(ids, ev.ID)
		}
		for _, ev := range evs[c.from:c.to] {
			want = append(want, ev.ID)
		}
		if !slices.Equal(ids, want) {
			t.Errorf("around %d: %v, want %v", c.at, ids, want)
		}
	}
	var ce *core.Error
	for _, id := range []string{"nope", `x" or true or "`, ""} {
		if _, err := e.Surrounding(context.Background(), web, id, 1, 1); !errors.As(err, &ce) || ce.Status != 404 {
			t.Errorf("%q: %v", id, err)
		}
	}
	if id := core.NewID("evt"); true {
		if at, ok := idTime(id); !ok || time.Since(at) > time.Minute || time.Until(at) > time.Minute {
			t.Error("the time in a new id", id, at, ok)
		}
	}
}

func TestMasking(t *testing.T) {
	for in, want := range map[string]string{
		"GET /api/users/8412/orders took 35ms":                     "GET /api/users/<*>/orders took <*>",
		"user 3f2504e0-4f89-11d3-9a0c-0305e82c3301 signed in":      "user <*> signed in",
		"connect to 10.0.4.17:5432 failed":                         "connect to <*> failed",
		"connect to [2001:db8::8a2e:370:7334]:443 failed":          "connect to <*> failed",
		"commit 9f86d081884c7d659a2f done":                         "commit <*> done",
		`could not parse "some text here", got 'x'`:                `could not parse "<*>", got '<*>'`,
		"don't stop, it's fine":                                    "don't stop, it's fine",
		"http2 stream reset, p95 high, sha256 ok, utf8":            "http2 stream reset, p95 high, sha256 ok, utf8",
		"duration=12.5ms status=200 path=/v1/items/99?limit=20":    "duration=<*> status=<*> path=/v1/items/<*>?limit=<*>",
		"at 2026-01-02T03:04:05.123Z the job order_8f3a21bc ended": "at <*> the job <*> ended",
		"":                             noMessageName,
		"line one\nline two 5":         "line one",
		"0xdeadbeef01 and -17 and 99%": "<*> and <*> and <*>",
		"/var/log/app/2026-01-02/part-00017.gz removed": "/var/log/app/<*>/<*> removed",
	} {
		if got := strings.Join(tokenize(in), " "); got != want {
			t.Errorf("%q\n got %s\nwant %s", in, got, want)
		}
	}
	long := tokenize(strings.Repeat("a b c ", 1000))
	if len(long) > maxTokens+1 {
		t.Error(len(long))
	}
}

func TestPatterns(t *testing.T) {
	e := openTest(t, t.TempDir())
	var evs []core.Event
	add := func(n int, level, service string, msg func(i int) string) {
		for i := range n {
			id := len(evs)
			evs = append(evs, core.Event{ID: fmt.Sprintf("p%05d", id), Time: t0.Add(time.Duration(i) * 3600 * time.Second / time.Duration(n)), Level: level, Service: service, Message: msg(i)})
		}
	}
	names := []string{"ada", "bob", "cleo", "dan", "eve"}
	add(500, "info", "api", func(i int) string { return fmt.Sprintf("GET /users/%d 200 in %dms", i, i%90) })
	add(300, "info", "auth", func(i int) string { return "user " + names[i%5] + " signed in from 10.0.0." + fmt.Sprint(i%250) })
	add(20, "error", "api", func(i int) string { return "connection to database lost" })
	add(5, "", "", func(int) string { return "" })
	e.mustAppend(t, web, evs[:400]...)
	e.flushNow(t, web)
	e.mustAppend(t, web, evs[400:]...)
	req := core.PatternRequest{Dataset: web, Start: t0, End: t0.Add(time.Hour)}
	res, err := e.Patterns(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range res.Patterns {
		got = append(got, fmt.Sprintf("%d %s %v %v", p.Count, p.Template, p.Levels, p.Services))
		var sum int64
		for _, n := range p.Histo {
			sum += n
		}
		if sum != p.Count || len(p.Histo) != histoBuckets || p.SampleID == "" || p.First.Before(t0) || p.Last.Before(p.First) || math.Abs(p.Share-float64(p.Count)/825) > 1e-9 {
			t.Errorf("%+v", p)
		}
		i := slices.IndexFunc(evs, func(ev core.Event) bool { return ev.ID == p.SampleID })
		if evs[i].Message != p.Sample {
			t.Errorf("sample %q of %s", p.Sample, p.SampleID)
		}
	}
	want := []string{"500 GET /users/<*> <*> in <*> [info] [api]", "300 user <*> signed in from <*> [info] [auth]", "20 connection to database lost [error] [api]", "5 (no message) [] []"}
	if !slices.Equal(got, want) || res.Matched != 825 || res.Sampled {
		t.Errorf("matched %d\n%s", res.Matched, strings.Join(got, "\n"))
	}
	req.Filter, req.Limit = `level == "error" or service == "auth"`, 1
	if res, err = e.Patterns(context.Background(), req); err != nil || res.Matched != 320 || len(res.Patterns) != 1 || res.Patterns[0].Count != 300 {
		t.Errorf("%+v %v", res, err)
	}
	req.Filter = "level = = 1"
	if _, err = e.Patterns(context.Background(), req); err == nil {
		t.Error("a broken filter")
	}
	req.Dataset, req.Filter = core.DatasetRef{OrgID: "org_a", ID: "ds_none", Name: "none"}, ""
	if res, err = e.Patterns(context.Background(), req); err != nil || res.Matched != 0 || res.Patterns == nil {
		t.Errorf("a dataset without events: %+v %v", res, err)
	}
}

func TestPatternsSample(t *testing.T) {
	e := openTest(t, t.TempDir())
	for b := range 5 {
		evs := numbered(b*100000, 100000)
		for i := range evs {
			evs[i].Time, evs[i].Attrs = t0, nil
			if i%4 == 0 {
				evs[i].Message = "something else"
			}
		}
		e.mustAppend(t, web, evs...)
	}
	res, err := e.Patterns(context.Background(), core.PatternRequest{Dataset: web, Start: t0, End: t0.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Sampled || res.Matched != 500000 || len(res.Patterns) != 2 {
		t.Fatalf("%+v", res)
	}
	if p := res.Patterns[0]; math.Abs(float64(p.Count)-375000) > 5000 || math.Abs(p.Share-0.75) > 0.01 {
		t.Errorf("the estimate is off: %d, %f", p.Count, p.Share)
	}
}

func TestCompare(t *testing.T) {
	e := openTest(t, t.TempDir())
	var evs []core.Event
	add := func(at time.Time, n int, mk func(i int) core.Event) {
		for i := range n {
			ev := mk(i)
			ev.ID, ev.Time = fmt.Sprintf("c%06d", len(evs)), at.Add(time.Duration(i)*time.Second/4)
			ev.Attrs["request_id"] = fmt.Sprintf("req-%06d", len(evs)) // unique, must not be reported
			ev.Attrs["stable"] = i % 3
			evs = append(evs, ev)
		}
	}
	version := func(bad int) func(i int) core.Event {
		return func(i int) core.Event {
			ev := core.Event{Level: "info", Service: "api", Message: fmt.Sprintf("handled request %d", i), Attrs: map[string]any{"version": "1.0", "duration_ms": 10 + i%80, "geo": map[string]any{"country": []string{"CH", "DE", "US"}[i%3]}}}
			if i%100 < bad {
				ev.Level, ev.Message = "error", fmt.Sprintf("payment provider timeout after %d ms", 5000+i)
				ev.Attrs["version"], ev.Attrs["duration_ms"] = "1.1", 5000+i
			}
			return ev
		}
	}
	base, cur := t0, t0.Add(time.Hour)
	add(base, 8000, version(0))
	add(cur, 4000, version(20))
	e.mustAppend(t, web, evs[:9000]...)
	e.flushNow(t, web)
	e.mustAppend(t, web, evs[9000:]...)
	req := core.CompareRequest{Dataset: web, Start: cur, End: cur.Add(time.Hour)}
	res, err := e.Compare(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Matched != 4000 || res.BaselineMatched != 8000 {
		t.Errorf("%d and %d events", res.Matched, res.BaselineMatched)
	}
	got := map[string]core.Difference{}
	for _, d := range res.Differences {
		got[d.Field+"="+d.Value] = d
		if d.Field == "request_id" || d.Field == "stable" || d.Field == "geo.country" {
			t.Errorf("not a difference: %+v", d)
		}
	}
	for k, want := range map[string]core.Difference{
		"version=1.1":               {Kind: "new", Count: 800, BaselineCount: 0},
		"level=error":               {Kind: "new", Count: 800, BaselineCount: 0},
		"level=info":                {Kind: "less", Count: 3200, BaselineCount: 8000},
		"duration_ms=1000 to 10000": {Kind: "new", Count: 800, BaselineCount: 0},
	} {
		if d := got[k]; d.Kind != want.Kind || d.Count != want.Count || d.BaselineCount != want.BaselineCount || d.Score < 100 {
			t.Errorf("%s: %+v", k, d)
		}
	}
	if len(res.NewPatterns) != 1 || res.NewPatterns[0].Template != "payment provider timeout after <*> ms" || res.NewPatterns[0].Count != 800 {
		t.Errorf("%+v", res.NewPatterns)
	}
	if !slices.IsSortedFunc(res.Differences, func(a, b core.Difference) int { return cmp.Compare(b.Score, a.Score) }) {
		t.Error("the largest change must come first")
	}
	// The same traffic in both windows has no differences.
	req.Start, req.End, req.BaselineStart, req.BaselineEnd = base.Add(1000*time.Second), base.Add(2000*time.Second), base, base.Add(1000*time.Second)
	if res, err = e.Compare(context.Background(), req); err != nil || len(res.Differences) != 0 || len(res.NewPatterns) != 0 || res.Matched != 4000 || res.BaselineMatched != 4000 {
		t.Errorf("%+v %v", res, err)
	}
	req.Filter = `level == "none"`
	if res, err = e.Compare(context.Background(), req); err != nil || res.Matched != 0 || res.Differences == nil || res.NewPatterns == nil {
		t.Errorf("%+v %v", res, err)
	}
}

func TestSurprise(t *testing.T) {
	// 2 * sum(observed * ln(observed / expected)) over the table 30 70 / 10 90.
	if g := surprise(30, 100, 10, 100); g != 12.97 {
		t.Error(g)
	}
	if surprise(3, 100, 0, 100) > surprise(3000, 10000, 2000, 10000) {
		t.Error("little evidence ranks above much")
	}
	if g := surprise(50, 100, 500, 1000); g != 0 {
		t.Error(g)
	}
	if g := surprise(100, 100, 0, 100); math.IsNaN(g) || g < 200 {
		t.Error(g)
	}
}
