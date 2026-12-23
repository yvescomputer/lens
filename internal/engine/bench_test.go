package engine

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

// wire is the NDJSON form an SDK sends.
func wire(ev *core.Event) []byte {
	doc := map[string]any{"_time": ev.Time.Format(time.RFC3339Nano), "level": ev.Level, "service": ev.Service, "message": ev.Message}
	if ev.TraceID != "" {
		doc["trace_id"], doc["span_id"] = ev.TraceID, ev.SpanID
	}
	for k, v := range ev.Attrs {
		doc[k] = v
	}
	b, err := json.Marshal(doc)
	if err != nil {
		panic(err)
	}
	return append(b, '\n')
}

func percentile(d []time.Duration, p float64) time.Duration {
	s := slices.Clone(d)
	slices.Sort(s)
	return s[min(int(p*float64(len(s))), len(s)-1)]
}

// TestBenchmark produces the numbers in docs/BENCHMARKS.md. It is skipped unless
// LENS_BENCH_EVENTS is set; LENS_BENCH_DIR chooses the disk.
func TestBenchmark(t *testing.T) {
	total, _ := strconv.Atoi(os.Getenv("LENS_BENCH_EVENTS"))
	if total <= 0 {
		t.Skip("set LENS_BENCH_EVENTS, for example to 2000000")
	}
	const writers, batch = 8, 1000
	total -= total % (writers * batch * 10)
	dir, err := os.MkdirTemp(os.Getenv("LENS_BENCH_DIR"), "lens-bench-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	start := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	span := 24 * time.Hour

	opt := testOptions(t, dir)
	opt.Threads, opt.FlushEvery = 8, time.Minute
	ctx := context.Background()
	e, err := Open(ctx, opt)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { e.Close() }()

	// The day comes in ten parts, because all events at once take gigabytes of memory as Go
	// maps. Generating them and measuring their JSON is not part of any result.
	const parts = 10
	gens := make([]*logGen, writers)
	for w := range gens {
		gens[w] = newLogGen(uint64(w + 1))
	}
	latency := make([][]time.Duration, writers)
	var rawBytes, gzBytes atomic.Int64
	var acked, stored time.Duration
	var wg sync.WaitGroup
	for p := range parts {
		events := make([][]core.Event, writers)
		raw := make([][]int64, writers)
		for w := range writers {
			wg.Go(func() {
				// Every writer sends its events in order, as a service would, but they overlap.
				events[w] = gens[w].events(total/writers/parts, start.Add(span/parts*time.Duration(p)), span/parts)
				var gz bytes.Buffer
				z := gzip.NewWriter(&gz)
				for b := 0; b < len(events[w]); b += batch {
					var n int64
					for i := range events[w][b : b+batch] {
						line := wire(&events[w][b+i])
						n += int64(len(line))
						_, _ = z.Write(line)
					}
					raw[w] = append(raw[w], n)
					rawBytes.Add(n)
				}
				_ = z.Close()
				gzBytes.Add(int64(gz.Len()))
			})
		}
		wg.Wait()
		runtime.GC()
		began := time.Now()
		for w := range writers {
			wg.Go(func() {
				for i := range raw[w] {
					at := time.Now()
					if err := e.Append(ctx, web, events[w][i*batch:(i+1)*batch], raw[w][i]); err != nil {
						t.Error(err)
						return
					}
					latency[w] = append(latency[w], time.Since(at))
				}
			})
		}
		wg.Wait()
		acked += time.Since(began)
		if err := e.flush(ctx, e.datasets[web.ID]); err != nil {
			t.Fatal(err)
		}
		stored += time.Since(began)
	}
	mb := func(n int64) float64 { return float64(n) / 1e6 }
	fmt.Printf("events %d, NDJSON %.1f MB (%d bytes per event), gzip of the NDJSON %.1f MB\n", total, mb(rawBytes.Load()), rawBytes.Load()/int64(total), mb(gzBytes.Load()))
	all := slices.Concat(latency...)
	fmt.Printf("ingest: %d writers, %d events per batch: acknowledged %.0f events/s (%.0f MB/s JSON), all in segments %.0f events/s; batch latency p50 %v p99 %v max %v\n",
		writers, batch, float64(total)/acked.Seconds(), mb(rawBytes.Load())/acked.Seconds(), float64(total)/stored.Seconds(), percentile(all, .5), percentile(all, .99), percentile(all, 1))
	runtime.GC()

	size := func(label string) {
		st, err := e.Stats(ctx, web)
		if err != nil || st.Events != int64(total) {
			t.Fatal(st, err)
		}
		fmt.Printf("%s: %d segments, %.1f MB, %.1f bytes per event, %.1f times smaller than the NDJSON\n",
			label, len(e.datasets[web.ID].segs), mb(st.StoredBytes), float64(st.StoredBytes)/float64(total), float64(rawBytes.Load())/float64(st.StoredBytes))
	}
	size("after flushing")
	began := time.Now()
	merges := 0
	for {
		ok, err := e.compact(ctx, e.datasets[web.ID], time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		merges++
	}
	fmt.Printf("compaction of the finished day: %d merges in %v\n", merges, time.Since(began).Round(time.Millisecond))
	size("after compaction")
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	began = time.Now()
	if e, err = Open(ctx, opt); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("open: %v\n", time.Since(began).Round(time.Millisecond))

	run := func(q string, from, to time.Time) *core.QueryResult {
		r, err := e.Query(ctx, core.QueryRequest{Query: q, Start: from, End: to, Resolve: func(context.Context, string) (core.DatasetRef, error) { return web, nil }})
		if err != nil {
			t.Fatal(q, err)
		}
		return r
	}
	one := run("web | where isnotempty(trace_id) | take 1", start.Add(5*time.Hour), start.Add(6*time.Hour)).Rows[0]
	noon := start.Add(12 * time.Hour)
	fmt.Println("\nquery | range | median | slowest of 15 | rows")
	for _, c := range []struct {
		q    string
		from time.Time
		to   time.Time
	}{
		{"web", noon, noon.Add(time.Hour)},
		{"web", start, start.Add(span)},
		{"web | where level == \"error\"", start, start.Add(span)},
		{"web | where trace_id == \"" + one[5].(string) + "\"", start, start.Add(span)},
		{"web | where message contains \"connection reset\" | take 100", start, start.Add(span)},
		{"web | search \"usr_000123\"", noon, noon.Add(time.Hour)},
		{"web | search \"usr_000123\"", start, start.Add(span)},
		{"web | summarize count() by bin(_time, 1m), level", noon, noon.Add(time.Hour)},
		{"web | summarize count() by bin(_time, 15m), level", start, start.Add(span)},
		{"web | where http.status >= 500 | summarize count() by http.path | top 10 by count_", start, start.Add(span)},
		{"web | summarize percentiles(duration_ms, 50, 95, 99) by service", start, start.Add(span)},
		{"web | summarize users = dcount(user_id) by bin(_time, 1h)", start, start.Add(span)},
		{"web | parse message with \"job \" job:string \" \" * | where isnotempty(job) | summarize count() by job", start, start.Add(span)},
		{"web | where message matches regex \"took [0-9]{3,}\" | count", start, start.Add(span)},
	} {
		var took []time.Duration
		var r *core.QueryResult
		for range 15 {
			at := time.Now()
			r = run(c.q, c.from, c.to)
			took = append(took, time.Since(at))
		}
		fmt.Printf("`%s` | %v | %.0f ms | %.0f ms | %d\n", c.q, c.to.Sub(c.from), percentile(took, .5).Seconds()*1000, percentile(took, 1).Seconds()*1000, len(r.Rows))
	}
	for name, fn := range map[string]func() error{
		"Patterns, 1 h": func() error {
			_, err := e.Patterns(ctx, core.PatternRequest{Dataset: web, Start: noon, End: noon.Add(time.Hour)})
			return err
		},
		"Patterns, 24 h (sampled)": func() error {
			_, err := e.Patterns(ctx, core.PatternRequest{Dataset: web, Start: start, End: start.Add(span)})
			return err
		},
		"Compare, 1 h with the hour before": func() error {
			_, err := e.Compare(ctx, core.CompareRequest{Dataset: web, Start: noon, End: noon.Add(time.Hour)})
			return err
		},
		"Fields": func() error { _, err := e.Fields(ctx, web); return err },
		"Surrounding, 50 before and after": func() error {
			_, err := e.Surrounding(ctx, web, one[1].(string), 50, 50)
			return err
		},
	} {
		var took []time.Duration
		for range 5 {
			at := time.Now()
			if err := fn(); err != nil {
				t.Fatal(name, err)
			}
			took = append(took, time.Since(at))
		}
		fmt.Printf("%s | median %.0f ms | slowest of 5 %.0f ms\n", name, percentile(took, .5).Seconds()*1000, percentile(took, 1).Seconds()*1000)
	}

	// Small batches: what one caller waits for a durable answer.
	small := newLogGen(99).events(20000, start.Add(span), time.Hour)
	for _, n := range []int{1, 100} {
		var took []time.Duration
		for i := range 200 {
			at := time.Now()
			if err := e.Append(ctx, other, small[(i*n)%10000:(i*n)%10000+n], int64(n*400)); err != nil {
				t.Fatal(err)
			}
			took = append(took, time.Since(at))
		}
		fmt.Printf("one writer, %d events per batch: p50 %v p99 %v\n", n, percentile(took, .5), percentile(took, .99))
	}
}

// BenchmarkAppend measures encoding, logging and inserting batches of 1000 events.
func BenchmarkAppend(b *testing.B) {
	opt := testOptions(b, b.TempDir())
	e, err := Open(context.Background(), opt)
	if err != nil {
		b.Fatal(err)
	}
	defer e.Close()
	evs := newLogGen(1).events(1000, t0, time.Hour)
	b.ReportAllocs()
	for b.Loop() {
		e.mustAppend(b, web, evs...)
	}
	b.ReportMetric(float64(b.N)*1000/b.Elapsed().Seconds(), "events/s")
}
