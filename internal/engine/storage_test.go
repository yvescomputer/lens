package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

func (e *Engine) segmentFiles(t *testing.T) (out []string) {
	t.Helper()
	err := filepath.WalkDir(e.segDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestNothingReadableOnDisk looks for event text and field names in every file, including
// SQLite and the log, and tries to read a segment without its key and with a wrong one.
func TestNothingReadableOnDisk(t *testing.T) {
	dir := t.TempDir()
	e := openTest(t, dir)
	ev := core.Event{ID: "marker_id", Time: t0, Level: "error", Service: "markerservice", Message: "marker message text", TraceID: "markertrace",
		Attrs: map[string]any{"markerfield": "markervalue", "nested": map[string]any{"markerkey": "markerdeep"}, "markerlist": []any{"markeritem"}}}
	e.mustAppend(t, web, ev)
	check := func(stage string) {
		n := 0
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			n++
			if bytes.Contains(b, []byte("marker")) {
				t.Errorf("%s: %s contains plain text", stage, p)
			}
			if info, _ := d.Info(); strings.HasPrefix(p, e.segDir) && info.Mode().Perm() != 0o600 {
				t.Errorf("%s has mode %v", p, info.Mode())
			}
			return nil
		})
		if n < 2 {
			t.Errorf("%s: only %d files checked", stage, n)
		}
	}
	check("hot")
	e.flushNow(t, web)
	check("segment")
	files := e.segmentFiles(t)
	if len(files) != 1 {
		t.Fatal(files)
	}
	ctx := context.Background()
	if _, err := e.db.ExecContext(ctx, "SELECT * FROM read_parquet("+quote(files[0])+")"); err == nil || !strings.Contains(err.Error(), "encrypted") {
		t.Errorf("read without a key: %v", err)
	}
	slot, err := e.keys.add(ctx, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.ExecContext(ctx, "SELECT * FROM read_parquet("+quote(files[0])+", encryption_config = {footer_key: "+quote(keyName(slot))+"})"); err == nil {
		t.Error("read with a wrong key worked")
	}
	// The org's data key itself is not the file key either.
	k, _ := fakeKeys{}.DataKey(ctx, web.OrgID)
	if slot, err = e.keys.add(ctx, k); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.ExecContext(ctx, "SELECT * FROM read_parquet("+quote(files[0])+", encryption_config = {footer_key: "+quote(keyName(slot))+"})"); err == nil {
		t.Error("segments must have their own keys")
	}
}

func TestLockdown(t *testing.T) {
	e := openTest(t, t.TempDir())
	outside := filepath.Join(t.TempDir(), "x")
	for _, stmt := range []string{
		"SELECT * FROM read_text('/etc/hostname')", "COPY (SELECT 1) TO " + quote(outside), "SELECT * FROM read_csv(" + quote(e.segDir+"/../meta.db") + ")",
		"ATTACH " + quote(outside), "INSTALL httpfs", "LOAD httpfs", "SET threads = 64", "SET enable_external_access = true", "SET lock_configuration = false",
		"SET temp_directory = '/tmp'", "RESET allowed_directories",
	} {
		if _, err := e.db.ExecContext(context.Background(), stmt); err == nil {
			t.Errorf("%s was allowed", stmt)
		}
	}
}

func TestIsolation(t *testing.T) {
	e := openTest(t, t.TempDir())
	e.mustAppend(t, web, numbered(0, 5)...)
	e.mustAppend(t, other, core.Event{ID: "x", Time: t0, Message: "their secret", Attrs: map[string]any{"their_field": 1}})
	for range 2 {
		for _, q := range []string{`web | search "secret" | count`, `web | where message contains "secret" | count`, `web | where isnotnull(their_field) | count`} {
			if n := e.mustQuery(t, web, q)[0][0]; n != int64(0) {
				t.Errorf("%s: %v", q, n)
			}
		}
		fields, err := e.Fields(context.Background(), web)
		if err != nil || slices.ContainsFunc(fields, func(f core.Field) bool { return f.Name == "their_field" }) {
			t.Error("fields of another org", err)
		}
		// A reference with the right dataset and the wrong org is refused.
		wrong := core.DatasetRef{OrgID: web.OrgID, ID: other.ID, Name: "web"}
		if _, err := e.query(wrong, "web | count", 0); err == nil {
			t.Error("cross-org reference was accepted")
		}
		if err := e.DropDataset(context.Background(), wrong); err == nil {
			t.Error("cross-org drop was accepted")
		}
		e.flushNow(t, web)
		e.flushNow(t, other)
	}
	for _, bad := range []string{"", "../x", "A", "a/b", "a'b"} {
		if err := e.Append(context.Background(), core.DatasetRef{OrgID: "org", ID: bad}, numbered(0, 1), 1); err == nil {
			t.Errorf("id %q was accepted", bad)
		}
	}
}

func TestReopenAndStats(t *testing.T) {
	dir := t.TempDir()
	e := openTest(t, dir)
	e.mustAppend(t, web, numbered(0, 100)...)
	e.flushNow(t, web)
	e.mustAppend(t, web, numbered(100, 50)...)
	st, err := e.Stats(context.Background(), web)
	if err != nil || st.Events != 150 || st.PendingInMemory != 50 || st.RawBytes != 150*300 || st.StoredBytes == 0 || !st.FirstEvent.Equal(t0) || !st.LastEvent.Equal(t0.Add(149*time.Second)) {
		t.Errorf("%+v %v", st, err)
	}
	if e.DiskBytes() < st.StoredBytes+int64(walFileStart) {
		t.Error("disk size", e.DiskBytes())
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.Append(context.Background(), web, numbered(0, 1), 1); err == nil {
		t.Error("append after close")
	}
	e = openTest(t, dir)
	if st, _ = e.Stats(context.Background(), web); st.Events != 150 || st.PendingInMemory != 0 {
		t.Errorf("after reopening: %+v", st)
	}
	if n := e.mustQuery(t, web, "web | where n >= 120 | count")[0][0]; n != int64(30) {
		t.Error(n)
	}
	fields, err := e.Fields(context.Background(), web)
	if err != nil {
		t.Fatal(err)
	}
	last := fields[len(fields)-1]
	if last.Name != "n" || last.Type != "long" || last.Count != 150 || len(last.Examples) != maxExamples {
		t.Errorf("%+v", last)
	}
	// Nothing flushed is left in the log.
	logs, _ := os.ReadDir(filepath.Join(dir, "wal"))
	if len(logs) != 0 {
		t.Errorf("%d log files left", len(logs))
	}
}

func TestRetentionAndDrop(t *testing.T) {
	dir := t.TempDir()
	e := openTest(t, dir)
	now := time.Now().UTC()
	mk := func(id string, age time.Duration, field string) core.Event {
		return core.Event{ID: id, Time: now.Add(-age), Message: id, Attrs: map[string]any{field: 1}}
	}
	day := 24 * time.Hour
	e.mustAppend(t, web, mk("old", 40*day, "old_field"), mk("edge", 29*day, "kept_field"), mk("new", time.Hour, "kept_field"))
	e.flushNow(t, web)
	if n := len(e.segmentFiles(t)); n != 3 {
		t.Fatalf("%d segments, want one per day", n)
	}
	// A query that started before keeps its files until it is done.
	d := e.datasets[web.ID]
	v, err := e.view(context.Background(), d, d.names(), minTime, maxTime)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.EnforceRetention(context.Background(), []core.DatasetRef{web}); err != nil {
		t.Fatal(err)
	}
	if n := len(e.segmentFiles(t)); n != 3 {
		t.Errorf("%d files while a query reads them", n)
	}
	v.close()
	if n := len(e.segmentFiles(t)); n != 2 {
		t.Errorf("%d files after retention, want 2", n)
	}
	fields, _ := e.Fields(context.Background(), web)
	if slices.ContainsFunc(fields, func(f core.Field) bool { return f.Name == "old_field" }) {
		t.Error("a field of expired events is still listed")
	}
	st, _ := e.Stats(context.Background(), web)
	if st.Events != 2 {
		t.Error(st.Events)
	}

	e.mustAppend(t, web, numbered(0, 10)...)
	e.mustAppend(t, other, numbered(0, 10)...)
	for range 2 { // dropping twice is fine
		if err := e.DropDataset(context.Background(), web); err != nil {
			t.Fatal(err)
		}
	}
	e.stop()
	e = openTest(t, dir)
	if n := e.count(t, web); n != 0 {
		t.Errorf("%d events came back after a drop", n)
	}
	if n := e.count(t, other); n != 10 {
		t.Errorf("the other dataset has %d events", n)
	}
	if n := len(e.segmentFiles(t)); n != 0 {
		t.Errorf("%d files left", n)
	}
	if _, err := os.Stat(filepath.Join(e.segDir, web.OrgID)); !os.IsNotExist(err) {
		t.Error("the directory of the dropped dataset is still there")
	}
	e.mustAppend(t, web, numbered(0, 3)...)
	if n := e.count(t, web); n != 3 {
		t.Error("a dropped dataset can be used again", n)
	}
}

// TestCompactionKeepsEverything merges segments whose attributes differ in type and number,
// so that columns appear, disappear and change type.
func TestCompactionKeepsEverything(t *testing.T) {
	e := openTest(t, t.TempDir())
	var all []core.Event
	id := 0
	add := func(attrs map[string]any) {
		all = append(all, core.Event{ID: fmt.Sprintf("e%05d", id), Time: t0.Add(time.Duration(id) * time.Second), Message: "m", Attrs: attrs})
		id++
	}
	for seg := range 8 {
		start := len(all)
		for i := range 60 {
			a := map[string]any{"seg": seg, "common": i}
			switch seg {
			case 0:
				a["v"] = i
			case 1:
				a["v"] = float64(i) + 0.5
			case 2:
				a["v"] = fmt.Sprint(i)
			case 3:
				a["v"] = i%2 == 0
			case 4:
				a["v"] = []any{i, map[string]any{"z": nil}}
			case 5:
				a["v"] = int64(1)<<60 + int64(i)
			case 6:
				for j := range 200 { // more attributes than columns
					a[fmt.Sprintf("wide.%d.x", (i+j)%400)] = j
				}
			case 7:
				if i == 0 {
					a["rare"] = "once"
				}
			}
			add(a)
		}
		e.mustAppend(t, web, all[start:]...)
		e.flushNow(t, web)
	}
	const q = "web | sort by _id asc"
	r, err := e.query(web, q, 5000)
	if err != nil {
		t.Fatal(err)
	}
	before := rowsJSON(t, r.Rows)
	fieldsBefore, _ := e.Fields(context.Background(), web)
	d := e.datasets[web.ID]
	for {
		ok, err := e.compact(context.Background(), d, t0.AddDate(0, 0, 9))
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
	}
	if len(d.segs) != 1 || len(e.segmentFiles(t)) != 1 {
		t.Fatalf("%d segments", len(d.segs))
	}
	if n := len(d.segs[0].meta.Cols); n > maxSegmentColumns || n < 100 {
		t.Errorf("%d columns", n)
	}
	if r, err = e.query(web, q, 5000); err != nil {
		t.Fatal(err)
	}
	if after := rowsJSON(t, r.Rows); after != before {
		t.Error("events changed in compaction")
	}
	fieldsAfter, _ := e.Fields(context.Background(), web)
	if fmt.Sprint(fieldsBefore) != fmt.Sprint(fieldsAfter) {
		t.Error("fields changed in compaction")
	}
	for i, ev := range all { // and they are what was sent
		if len(r.Rows) != len(all) || r.Rows[i][1] != ev.ID {
			t.Fatal("row order or count")
		}
		got := rowsJSON(t, [][]any{{r.Rows[i][7]}})
		want := rowsJSON(t, [][]any{{ev.Attrs}})
		if got != want {
			t.Fatalf("%s\n got %s\nwant %s", ev.ID, got, want)
		}
	}
	if n := e.mustQuery(t, web, "web | where v == 1152921504606846977 | count")[0][0]; n != int64(1) {
		t.Error("big integer", n)
	}
	if n := e.mustQuery(t, web, "web | where ['wide.7.x'] > 3 | count")[0][0]; n != int64(4) {
		t.Error("wide field", n)
	}
}

func TestPickCompaction(t *testing.T) {
	mk := func(day int64, raws ...int64) (out []*segment) {
		for _, r := range raws {
			out = append(out, &segment{day: day, size: r})
		}
		return out
	}
	const mb = 1 << 20
	for _, c := range []struct {
		name string
		segs []*segment
		want int
	}{
		{"few today", mk(5, 1, 1, 1), 0},
		{"enough today", mk(5, 1, 1, 1, 1, 1, 1), 6},
		{"a large one is not rewritten for tiny ones", mk(5, 1, 1, 1, 1, 1, 1, 50*mb), 6},
		{"yesterday", mk(4, 10*mb, 50*mb), 2},
		{"late events do not rewrite yesterday", mk(4, 1, 1, 50*mb), 2},
		{"a single one", mk(4, 50*mb), 0},
		{"full ones stay", mk(4, 300*mb, 300*mb), 0},
		{"at most the maximum", mk(4, 200*mb, 200*mb, 200*mb), 2},
		{"different days", append(mk(3, 1), mk(4, 1)...), 0},
	} {
		if got := len(pickCompaction(c.segs, 5, 512*mb)); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

// Late events come in small flushes for days that were merged long ago.
func TestLateEventsAreCheap(t *testing.T) {
	const day, flushes, size = 40 << 20, 500, 2 << 10
	segs := []*segment{{day: 4, size: day}}
	var written int64
	for range flushes {
		segs = append(segs, &segment{day: 4, size: size})
		for run := pickCompaction(segs, 5, maxSegmentText); run != nil; run = pickCompaction(segs, 5, maxSegmentText) {
			merged := &segment{day: 4}
			for _, s := range run {
				merged.size += s.size
			}
			written += merged.size
			segs = append(without(segs, run), merged)
		}
	}
	if written > 5*day || len(segs) > 10 {
		t.Errorf("%d MB written again for %d KB of late events, %d segments", written>>20, flushes*size>>10, len(segs))
	}
}

func TestConcurrentUse(t *testing.T) {
	dir := t.TempDir()
	opt := testOptions(t, dir)
	opt.FlushEvery, opt.FlushBytes = 100*time.Millisecond, 200<<10
	e, err := Open(context.Background(), opt)
	if err != nil {
		t.Fatal(err)
	}
	const writers, batches = 8, 40
	var writing, reading sync.WaitGroup
	stop := make(chan struct{})
	for w := range writers {
		writing.Go(func() {
			for b := range batches {
				if err := e.Append(context.Background(), web, numbered((w*batches+b)*20, 20), 5000); err != nil {
					t.Error(err)
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
	for range 4 {
		reading.Go(func() {
			last := int64(0)
			for {
				select {
				case <-stop:
					return
				default:
				}
				// Counts never go down and ids never repeat, whatever is flushed meanwhile.
				r, err := e.query(web, "web | summarize count(), dcount(_id), sum(n)", 0)
				if err != nil {
					t.Error(err)
					return
				}
				n, ids := r.Rows[0][0].(int64), r.Rows[0][1].(int64)
				if n < last || n != ids {
					t.Errorf("count %d after %d, %d ids", n, last, ids)
				}
				last = n
			}
		})
	}
	writing.Wait()
	close(stop)
	reading.Wait()
	if n := e.count(t, web); n != writers*batches*20 {
		t.Error(n)
	}
	d := e.datasets[web.ID]
	e.mu.Lock()
	t.Logf("%d segments after compaction", len(d.segs))
	e.mu.Unlock()
	if err := e.Close(); err != nil {
		t.Error(err)
	}
}

func TestQueryLimits(t *testing.T) {
	e := openTest(t, t.TempDir())
	e.mustAppend(t, web, numbered(0, 20000)...)
	var ce *core.Error

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	slow := "web | extend a = hash(strcat(message, message)) | where message matches regex \"(a|b|e|v)*z{1,50}(x|y|z)*\" or tostring(a) contains \"zz\" | summarize make_list(message, 10000), dcount(a), topk(message, 10), topk(a, 100) by hash(message, 5000)"
	began := time.Now()
	req := core.QueryRequest{Query: slow, Start: t0, End: t0.AddDate(0, 0, 9), Resolve: func(context.Context, string) (core.DatasetRef, error) { return web, nil }}
	for ctx.Err() == nil {
		if _, err := e.Query(ctx, req); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	if time.Since(began) > 3*time.Second {
		t.Error("cancelling took", time.Since(began))
	}
	ctx, cancel = context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	if _, err := e.Query(ctx, req); err == nil {
		t.Error("no timeout")
	}
	for i := 0; i < cap(e.slots); i++ {
		e.slots <- struct{}{}
	}
	ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := e.Query(ctx, req); !errors.As(err, &ce) || ce.Status != 429 {
		t.Error("a full server must answer 429, got", err)
	}
	for range cap(e.slots) {
		<-e.slots
	}
	r, err := e.query(web, "web", 100000)
	if err != nil || len(r.Rows) != 20000 || r.Truncated {
		t.Error("all rows", len(r.Rows), err)
	}
	e.mustAppend(t, web, numbered(20000, 40000)...)
	if r, err = e.query(web, "web", 100000); err != nil || len(r.Rows) != maxRows || !r.Truncated {
		t.Error("the row cap", len(r.Rows), err)
	}
}

func TestMemoryLimit(t *testing.T) {
	opt := testOptions(t, t.TempDir())
	opt.MemoryMB = 128
	e, err := Open(context.Background(), opt)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	big := strings.Repeat("x", 1000)
	for b := range 60 {
		events := numbered(b*1000, 1000)
		for i := range events {
			events[i].Message += big
		}
		// Together more than fits in the hot buffer.
		if err := e.Append(context.Background(), web, events, 1200*1000); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.count(t, web); n != 60000 {
		t.Fatal(n)
	}
	_, err = e.query(web, "web | summarize make_list(strcat(message, _id), 10000), make_list(strcat(_id, message), 10000), make_list(strcat(_id, message, _id), 10000) by n % 3", 0)
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != "query_too_large" {
		t.Errorf("got %v", err)
	}
	e.mustAppend(t, web, numbered(60000, 10)...) // and ingest goes on
	if n := e.count(t, web); n != 60010 {
		t.Error(n)
	}
}

// TestQueriesThatFail runs queries that compile but cannot finish. The caller must get an
// explanation, never an internal error.
func TestQueriesThatFail(t *testing.T) {
	opt := testOptions(t, t.TempDir())
	opt.MemoryMB = 256
	e, err := Open(context.Background(), opt)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	evs := numbered(0, 100)
	for i := range evs {
		evs[i].Attrs["huge"], evs[i].Attrs["big"] = 1.7e308, int64(1)<<62
	}
	e.mustAppend(t, web, evs...)
	for q, want := range map[string]string{
		"web | extend x = message" + strings.Repeat(" | extend x = strcat(x, x)", 40) + " | project strlen(x)":                        "query_too_large",
		"web | extend x = \"a\"" + strings.Repeat(" | extend x = replace_string(x, \"a\", \"aa\")", 40) + " | project strlen(x)":      "query_too_large",
		"web | extend x = \"a\"" + strings.Repeat(" | extend x = replace_regex(x, \"a\", \"aaaaaaaa\")", 40) + " | project strlen(x)": "query_too_large",
		"web | extend x = message" + strings.Repeat(" | extend x = tostring(split(x, \"\"))", 40) + " | project strlen(x)":            "query_too_large",
		"web | extend x = big + big + big": "query_failed",
		"web | where message matches regex \"((((\\pL{30}){30}\\d{10}){30}x{1,100}){1,20})\"":             "",
		"web | summarize a = avg(huge * 10), b = stdev(huge), c = sum(huge), d = avg(huge), e = sum(big)": "",
		"web | summarize stdev(huge) by n": "",
		"web | summarize x = make_list(huge * 10), y = max(huge * 10), z = make_list(huge) by n | take 1": "",
		"web | extend x = huge / 0.0001 | project x, y = x + x, z = huge + huge":                          "",
		"web | where _time > datetime(1700-01-01) and _time < datetime(2399-01-01) | count":               "",
		"web | extend x = _time + 100000d | project x, startofweek(x), format_datetime(x, \"yyyy\")":      "",
	} {
		r, err := e.query(web, q, 10)
		var ce *core.Error
		switch {
		case err == nil && want == "":
			if s := rowsJSON(t, r.Rows); strings.Contains(s, "Inf") || strings.Contains(s, "inf") {
				t.Errorf("%.60s: %s", q, s)
			}
		case !errors.As(err, &ce) || ce.Status != 400 || want != "" && ce.Code != want:
			t.Errorf("%.60s: %v", q, err)
		default:
			t.Logf("%.60s: %v", q, err)
		}
	}
	if n := e.count(t, web); n != 100 {
		t.Error("the engine works on after failures", n)
	}
}
