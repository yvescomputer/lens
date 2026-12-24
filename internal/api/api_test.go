package api

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

func (h *harness) wants(who, method, path, body string, status int, code string) {
	h.t.Helper()
	w := h.do(who, method, path, body)
	if w.Code != status || errorCode(w) != code {
		h.t.Errorf("%s %s %s: got %d %s, want %d %s", method, path, body, w.Code, w.Body, status, code)
	}
}

func TestIngest(t *testing.T) {
	h := newHarness(t, nil)
	got := h.must(200, "ingest", "POST", "/v1/ingest/web", "{\"message\":\"a\"}\nnope\n{\"message\":\"b\"}")
	if got["ingested"] != 2.0 || got["failed"] != 1.0 || got["failures"].([]any)[0].(map[string]any)["index"] != 1.0 {
		t.Errorf("%v", got)
	}
	if got := h.must(200, "ingest", "POST", "/v1/datasets/web/ingest", `{"message":"c"}`); len(got["failures"].([]any)) != 0 {
		t.Errorf("%v", got)
	}
	ds := h.must(200, "owner", "GET", "/v1/datasets/web", "")
	if ds["stats"].(map[string]any)["events"] != 3.0 || ds["retention_days"] != 30.0 {
		t.Errorf("%v", ds)
	}
	if h.identity.audits[0] != "dataset.create web" {
		t.Error(h.identity.audits)
	}
	h.wants("ingest", "POST", "/v1/ingest/Bad%20Name", `{"a":1}`, 400, "invalid_dataset_name")
	h.wants("ingest", "POST", "/v1/ingest/web", ``, 400, "empty_body")
	h.wants("limited", "POST", "/v1/ingest/other", `{"a":1}`, 403, "forbidden")
	h.wants("limited", "POST", "/v1/ingest/web", `{"a":1}`, 200, "")
	for i := range 4 {
		h.must(200, "ingest", "POST", fmt.Sprintf("/v1/ingest/d%d", i), `{"a":1}`)
	}
	h.wants("ingest", "POST", "/v1/ingest/one-too-many", `{"a":1}`, 403, "dataset_limit")

	w := h.do("ingest", "POST", "/v1/logs", `{"resourceLogs":[]}`, "X-Axiom-Dataset", "web")
	if w.Code != 200 || w.Body.String() != "{}" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	w = h.do("query", "POST", "/v1/logs", `{}`)
	if w.Code != 403 || !strings.Contains(w.Body.String(), `"code":7`) {
		t.Errorf("OTLP errors are google.rpc.Status: %d %s", w.Code, w.Body)
	}
}

func TestQuotaHoldsUnderParallelRequests(t *testing.T) {
	h := newHarness(t, func(d *Deps) { d.Config.FreeIngestBytes = 10_000 })
	body := `{"message":"` + strings.Repeat("x", 986) + `"}` // 1000 bytes
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for range 30 {
		wg.Go(func() {
			w := h.do("ingest", "POST", "/v1/ingest/web", body)
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if codes[200] != 10 || codes[403] != 20 {
		t.Fatalf("%v", codes)
	}
	h.wants("ingest", "POST", "/v1/ingest/web", `{"a":1}`, 403, "quota_exceeded")
	h.advance(15 * 24 * time.Hour) // the next month
	h.must(200, "ingest", "POST", "/v1/ingest/web", `{"a":1}`)
}

func TestFailedWritesAreNotCounted(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.fail = errors.New("disk broke at /secret/path")
	w := h.do("ingest", "POST", "/v1/ingest/web", `{"a":1}`)
	if w.Code != 500 || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if u := h.must(200, "query", "GET", "/v1/usage", ""); u["ingested_bytes"] != 0.0 {
		t.Errorf("%v", u)
	}
}

func TestDiskLimit(t *testing.T) {
	h := newHarness(t, func(d *Deps) { d.Config.MaxDiskBytes = 100 })
	h.must(200, "ingest", "POST", "/v1/ingest/web", `{"a":1}`)
	h.engine.disk = 100
	h.wants("ingest", "POST", "/v1/ingest/web", `{"a":1}`, 507, "disk_full")
}

func TestUsageSurvivesRestart(t *testing.T) {
	h := newHarness(t, nil)
	h.must(200, "ingest", "POST", "/v1/ingest/web", `{"a":1}`)
	if err := h.api.usage.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.must(200, "ingest", "POST", "/v1/ingest/web", `{"a":1}`)
	if err := h.api.Close(); err != nil {
		t.Fatal(err)
	}
	h.api.usage = newMeter(h.api.db, h.clock)
	u := h.must(200, "query", "GET", "/v1/usage", "")
	if u["ingested_bytes"] != 14.0 || u["ingested_events"] != 2.0 || u["period"] != "2026-12" || u["stored_bytes"] != 10.0 {
		t.Errorf("%v", u)
	}
	if l := u["limits"].(map[string]any); l["ingest_bytes_month"] != float64(1<<20) || l["datasets"] != 5.0 {
		t.Errorf("%v", l)
	}
}

func TestUnlimitedOrgs(t *testing.T) {
	h := newHarness(t, func(d *Deps) {
		d.Config.FreeIngestBytes = 5
		d.Unlimited = func(_ context.Context, org string) (bool, error) { return org == "org_a", nil }
	})
	h.must(200, "ingest", "POST", "/v1/ingest/web", `{"message":"long enough"}`)
	h.must(200, "owner", "PATCH", "/v1/datasets/web", `{"retention_days":365}`)
	h.wants("owner", "PATCH", "/v1/datasets/web", `{"retention_days":4000}`, 400, "invalid_retention_days")
	h.wants("foreign", "POST", "/v1/ingest/web", `{"message":"long enough"}`, 403, "quota_exceeded")
	if l := h.must(200, "query", "GET", "/v1/usage", "")["limits"].(map[string]any); l["ingest_bytes_month"] != nil || l["retention_days"] != nil {
		t.Errorf("%v", l)
	}
}

func TestDatasets(t *testing.T) {
	h := newHarness(t, nil)
	h.must(201, "owner", "POST", "/v1/datasets", `{"name":"web","description":"front end","retention_days":7}`)
	h.wants("owner", "POST", "/v1/datasets", `{"name":"web"}`, 409, "dataset_exists")
	h.wants("owner", "POST", "/v1/datasets", `{"name":"x","retention_days":31}`, 400, "invalid_retention_days")
	h.wants("owner", "POST", "/v1/datasets", `{"name":"../x"}`, 400, "invalid_dataset_name")
	h.wants("owner", "POST", "/v1/datasets", `{"name":"x","colour":1}`, 400, "invalid_json")
	h.wants("owner", "DELETE", "/v1/datasets/web", ``, 400, "confirm_required")
	h.wants("owner", "GET", "/v1/datasets/wed", ``, 404, "dataset_not_found")

	h.must(200, "ingest", "POST", "/v1/ingest/web", `{"a":1}`)
	h.engine.fail = errors.New("busy")
	if w := h.do("owner", "DELETE", "/v1/datasets/web?confirm=web", ""); w.Code != 500 {
		t.Errorf("%d", w.Code)
	}
	h.wants("owner", "GET", "/v1/datasets/web", ``, 404, "dataset_not_found") // gone for callers at once
	h.engine.fail = nil
	if err := h.api.enforceRetention(context.Background()); err != nil || len(h.engine.dropped) != 1 || len(h.engine.events) != 0 {
		t.Errorf("the sweep did not finish the job: %v %v", h.engine.dropped, err)
	}
	h.advance(11 * time.Minute)
	for range 2 {
		_ = h.api.enforceRetention(context.Background())
	}
	if len(h.engine.dropped) != 2 {
		t.Errorf("swept %d times", len(h.engine.dropped))
	}
	// A new dataset with the old name starts empty.
	h.must(201, "owner", "POST", "/v1/datasets", `{"name":"web"}`)
	if ds := h.must(200, "owner", "GET", "/v1/datasets/web", ""); ds["stats"].(map[string]any)["events"] != 0.0 {
		t.Errorf("%v", ds)
	}
}

func TestDeleteOrg(t *testing.T) {
	h := newHarness(t, nil)
	h.must(200, "owner", "POST", "/v1/ingest/web", `{"a":1}`)
	h.must(200, "foreign", "POST", "/v1/ingest/web", `{"a":1}`)
	for _, who := range []string{"owner", "foreign"} {
		h.must(201, who, "POST", "/v1/saved", `{"name":"s","query":"['web']"}`)
		h.must(201, who, "POST", "/v1/monitors", `{"name":"m","query":"['web']","threshold":1}`)
	}
	for range 2 { // identity repeats the call until it succeeds
		if err := h.api.DeleteOrg(context.Background(), "org_a"); err != nil {
			t.Fatal(err)
		}
	}
	for who, want := range map[string]int{"owner": 0, "foreign": 1} {
		for _, path := range []string{"/v1/datasets", "/v1/saved", "/v1/monitors"} {
			if n := len(h.must(200, who, "GET", path, "")["items"].([]any)); n != want {
				t.Errorf("%s %s: %d", who, path, n)
			}
		}
	}
	if u := h.must(200, "owner", "GET", "/v1/usage", ""); u["ingested_events"] != 0.0 {
		t.Errorf("%v", u)
	}
}

func TestQuery(t *testing.T) {
	h := newHarness(t, nil)
	h.must(200, "ingest", "POST", "/v1/ingest/web", `{"a":1}`)
	got := h.must(200, "query", "POST", "/v1/query", `{"query":"['web'] | count","start":"now-15m"}`)
	if got["start"] != "2026-12-20T11:45:00Z" || got["end"] != "2026-12-20T12:00:00Z" {
		t.Errorf("%v", got)
	}
	w := h.do("query", "POST", "/v1/query", `{"query":"['web'] | count","format":"markdown"}`)
	if w.Header().Get("Content-Type") != "text/markdown; charset=utf-8" || !strings.HasPrefix(w.Body.String(), "| count_ |\n|---|\n| 1 |\n") {
		t.Errorf("%s", w.Body)
	}
	h.wants("query", "POST", "/v1/query", `{"query":"['web']","format":"xml"}`, 400, "invalid_format")
	h.wants("query", "POST", "/v1/query", `{"query":"['web']","limit":50001}`, 400, "invalid_limit")
	h.wants("query", "POST", "/v1/query", `{"query":"['web']","start":"yesterday"}`, 400, "invalid_time")
	h.wants("query", "POST", "/v1/query", `{"query":"['web']","start":"now","end":"now-1h"}`, 400, "invalid_range")
	h.wants("query", "POST", "/v1/query", `{"query":"['nope']"}`, 404, "dataset_not_found")
	h.wants("query", "POST", "/v1/query", `{"query":"`+strings.Repeat("a", maxQueryLength+1)+`"}`, 400, "invalid_query")

	got = h.must(200, "query", "POST", "/v1/compare", `{"dataset":"web","start":"now-10m"}`)
	if got["matched"] != 600.0 { // the fake reports how far back the baseline starts
		t.Errorf("%v", got)
	}
	h.wants("query", "POST", "/v1/compare", `{"dataset":"web","baseline_start":"now-3h"}`, 400, "invalid_range")
	h.wants("query", "POST", "/v1/patterns", `{"dataset":"web","limit":201}`, 400, "invalid_limit")

	items := h.must(200, "query", "GET", "/v1/datasets/web/traces/abc", "")["items"].([]any)
	if e := items[0].(map[string]any); e["_id"] == nil || e["attrs"].(map[string]any)["http"] == nil || len(e["attrs"].(map[string]any)) != 1 {
		t.Errorf("%v", items)
	}
	h.wants("query", "GET", "/v1/datasets/web/traces/a%22b", "", 400, "invalid_trace_id")
	if n := len(h.must(200, "query", "GET", "/v1/datasets/web/events/abc/surrounding?before=1&after=2", "")["items"].([]any)); n != 3 {
		t.Error(n)
	}
	h.wants("query", "GET", "/v1/datasets/web/events/abc/surrounding?before=501", "", 400, "invalid_range")
	h.wants("query", "GET", "/v1/datasets/web/events/abc/surrounding?before=x", "", 400, "invalid_range")
}

func TestParseTime(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]string{
		"now": "2026-12-20T12:00:00Z", "now-1d": "2026-12-19T12:00:00Z", "now + 5m": "2026-12-20T12:05:00Z", "now-2w": "2026-12-06T12:00:00Z",
		"2026-01-02": "2026-01-02T00:00:00Z", "2026-01-02T03:04:05+02:00": "2026-01-02T01:04:05Z",
		"now-": "", "now5m": "", "now-1y": "", "1h": "", "": "", "now-99999999d": "",
	} {
		got, err := ParseTime(in, now)
		if (err != nil) != (want == "") || err == nil && got.Format(time.RFC3339) != want {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
}

func TestQuerySlots(t *testing.T) {
	h := newHarness(t, nil)
	h.must(200, "ingest", "POST", "/v1/ingest/web", `{"a":1}`)
	h.must(200, "foreign", "POST", "/v1/ingest/web", `{"a":1}`)
	h.engine.block = make(chan struct{})
	var wg sync.WaitGroup
	for range maxQueriesPerOrg {
		wg.Go(func() { h.do("query", "POST", "/v1/query", `{"query":"['web']"}`) })
	}
	for {
		h.engine.mu.Lock()
		n := len(h.engine.touched)
		h.engine.mu.Unlock()
		if n == maxQueriesPerOrg {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if h.api.queries.acquire(context.Background(), "org_a", 10*time.Millisecond) {
		t.Error("the org got one more slot")
	}
	if !h.api.queries.acquire(context.Background(), "org_b", 0) {
		t.Error("one org blocks another")
	}
	h.api.queries.release("org_b")
	close(h.engine.block)
	wg.Wait()
	if len(h.api.queries.slots) != 0 {
		t.Errorf("%d gates left", len(h.api.queries.slots))
	}
}

func TestQueryTimeoutIsExplained(t *testing.T) {
	ctx, cancel := context.WithTimeoutCause(context.Background(), time.Millisecond, errQueryTimeout)
	defer cancel()
	<-ctx.Done()
	var e *core.Error
	if err := explain(ctx, ctx.Err()); !errors.As(err, &e) || e.Code != "query_timeout" {
		t.Error(err)
	}
}

func TestRateLimits(t *testing.T) {
	h := newHarness(t, nil)
	h.must(200, "ingest", "POST", "/v1/ingest/web", `{"a":1}`)
	for range 100 {
		h.must(200, "query", "POST", "/v1/query", `{"query":"['web']"}`)
	}
	w := h.do("query", "POST", "/v1/query", `{"query":"['web']"}`)
	if w.Code != 429 || w.Header().Get("Retry-After") != "1" || errorCode(w) != "rate_limited" {
		t.Fatalf("%d %q %s", w.Code, w.Header().Get("Retry-After"), w.Body)
	}
	h.must(200, "member", "POST", "/v1/query", `{"query":"['web']"}`) // others are not affected
	h.advance(time.Second)
	h.must(200, "query", "POST", "/v1/query", `{"query":"['web']"}`)

	codes := map[int]int{}
	for range 1200 { // without a token, by address
		codes[h.do("", "GET", "/v1/usage", "").Code]++
	}
	if codes[429] < 200 || codes[401] < 800 {
		t.Errorf("%v", codes)
	}
	if h.do("", "GET", "/healthz", "").Code != 200 {
		t.Error("health checks must not be rate limited")
	}
	h.advance(time.Hour)
	h.api.perIP.allow("x", 1)
	if len(h.api.perIP.buckets) != 1 {
		t.Errorf("%d idle buckets kept", len(h.api.perIP.buckets))
	}
	if ipKey("2001:db8:1:2:3::4") != ipKey("2001:db8:1:2::9") || ipKey("198.51.100.1") == ipKey("198.51.100.2") {
		t.Error("ipKey")
	}
}

func TestTail(t *testing.T) {
	h := newHarness(t, nil)
	h.must(201, "owner", "POST", "/v1/datasets", `{"name":"web"}`)
	h.api.heartbeat = 20 * time.Millisecond
	srv := httptest.NewServer(h.handler)
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/v1/tail?dataset=web", nil)
	req.Header.Set("Authorization", "Bearer query")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatal(ct)
	}
	lines := make(chan string, 1000)
	go func() {
		defer close(lines)
		for s := bufio.NewScanner(res.Body); s.Scan(); {
			lines <- s.Text()
		}
	}()
	until := func(prefix string) string {
		t.Helper()
		for timeout := time.After(5 * time.Second); ; {
			select {
			case l, ok := <-lines:
				if !ok {
					t.Fatalf("the stream ended before %q", prefix)
				}
				if strings.HasPrefix(l, prefix) {
					return l
				}
			case <-timeout:
				t.Fatalf("no %q", prefix)
			}
		}
	}
	until(": connected")
	h.engine.tail <- core.Event{ID: "e1", Message: "line one\nline two"}
	until("event: log")
	if l := until("data: "); !strings.Contains(l, `"message":"line one\nline two"`) {
		t.Error(l)
	}
	until(": heartbeat")
	h.identity.mu.Lock()
	delete(h.identity.principals, "query") // the token is revoked
	h.identity.mu.Unlock()
	until("event: end")
	for range lines {
	}
}

func TestTailsEndAtShutdown(t *testing.T) {
	h := newHarness(t, nil)
	h.must(201, "owner", "POST", "/v1/datasets", `{"name":"web"}`)
	done := make(chan struct{})
	go func() { h.do("query", "GET", "/v1/tail?dataset=web", ""); close(done) }()
	time.Sleep(20 * time.Millisecond)
	h.api.CloseTails()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the tail is still open")
	}
	h.wants("query", "GET", "/v1/tail?dataset=web", "", 503, "shutting_down")
}

func TestHeadersAndErrors(t *testing.T) {
	var log bytes.Buffer
	h := newHarness(t, func(d *Deps) {
		d.Logger = slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})
	w := h.do("owner", "GET", "/v1/datasets/my-secret-name?token=lens_abc", "")
	for k, want := range map[string]string{"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "Cross-Origin-Resource-Policy": "same-origin", "Cache-Control": "no-store", "Access-Control-Allow-Origin": ""} {
		if got := w.Header().Get(k); got != want {
			t.Errorf("%s: %q", k, got)
		}
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'; script-src 'self';") || !strings.HasPrefix(w.Header().Get("X-Request-Id"), "req_") {
		t.Errorf("%v", w.Header())
	}
	line := log.String()
	if !strings.Contains(line, `"route":"/v1/datasets/{name}"`) || strings.Contains(line, "lens_abc") || strings.Contains(line, "my-secret-name") {
		t.Error(line)
	}
	h.wants("owner", "GET", "/v1/nope", "", 404, "route_not_found")
	h.wants("owner", "PUT", "/v1/datasets", "", 404, "route_not_found")

	w = h.do("", "OPTIONS", "/v1/ingest/web", "")
	if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "*" || w.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("%d %v", w.Code, w.Header())
	}
	w = h.do("", "OPTIONS", "/v1/query", "")
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("only ingest is open to other origins")
	}

	log.Reset()
	broken := h.api.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("kaboom") }))
	rec := httptest.NewRecorder()
	broken.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "kaboom") || !strings.Contains(log.String(), "kaboom") || !strings.Contains(log.String(), `"status":500`) {
		t.Errorf("%d %s %s", rec.Code, rec.Body, log.String())
	}
}

type sickEngine struct {
	*fakeEngine
	err   error
	calls int
}

func (e *sickEngine) Healthy(context.Context) error { e.calls++; return e.err }

func TestHealth(t *testing.T) {
	sick := &sickEngine{}
	h := newHarness(t, func(d *Deps) { sick.fakeEngine = d.Engine.(*fakeEngine); d.Engine = sick })
	for range 5 {
		if h.do("", "GET", "/healthz", "").Code != 200 {
			t.Error("not healthy")
		}
	}
	if sick.calls != 1 {
		t.Errorf("checked %d times in one moment", sick.calls)
	}
	sick.err = errors.New("read-only file system")
	h.advance(healthFresh)
	if w := h.do("", "GET", "/healthz", ""); w.Code != 503 || strings.Contains(w.Body.String(), "file system") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestDashboards(t *testing.T) {
	h := newHarness(t, nil)
	h.must(201, "owner", "POST", "/v1/datasets", `{"name":"web"}`)
	d := h.must(201, "owner", "POST", "/v1/dashboards", `{"name":" Main ","panels":[{"title":"Errors","query":"['web'] | count","viz":"stat"}]}`)
	panel := d["panels"].([]any)[0].(map[string]any)
	if d["name"] != "Main" || d["range"] != "1h" || panel["w"] != 6.0 || panel["h"] != 4.0 || panel["id"] == "" {
		t.Errorf("%v", d)
	}
	path := "/v1/dashboards/" + d["id"].(string)
	for body, code := range map[string]string{
		`{"panels":[{"query":"['web']","viz":"pie"}]}`:                           "invalid_panels",
		`{"panels":[{"query":"['web']","w":13}]}`:                                "invalid_panels",
		`{"panels":[{"id":"a","query":"['web']"},{"id":"a","query":"['web']"}]}`: "invalid_panels",
		`{"range":"soon"}`: "invalid_range",
		`{"name":""}`:      "invalid_name",
	} {
		h.wants("owner", "PATCH", path, body, 400, code)
	}
	w := h.do("owner", "PATCH", path, `{"panels":[{"query":"['web']"},{"query":"['nope']"}]}`)
	if w.Code != 404 || !strings.Contains(w.Body.String(), "Panel 2: ") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	// A dashboard stays editable when the dataset of one of its panels is gone.
	h.must(204, "owner", "DELETE", "/v1/datasets/web?confirm=web", "")
	h.must(200, "owner", "PATCH", path, `{"name":"Old","panels":[{"id":"p","title":"Errors","query":"['web'] | count","viz":"stat","w":3,"h":3}]}`)
}

func TestMonitorMailsMe(t *testing.T) {
	h := newHarness(t, nil)
	h.must(201, "owner", "POST", "/v1/datasets", `{"name":"web"}`)
	m := h.must(201, "owner", "POST", "/v1/monitors", `{"name":"m","query":"['web']","threshold":1,"notify":{"emails":["me"]}}`)
	if got := fmt.Sprint(m["notify"]); !strings.Contains(got, "[ada@example.com]") {
		t.Error(got)
	}
}

func TestMonitorSecretsNeedManage(t *testing.T) {
	h := newHarness(t, nil)
	h.must(201, "owner", "POST", "/v1/datasets", `{"name":"web"}`)
	m := h.must(201, "owner", "POST", "/v1/monitors", `{"name":"m","query":"['web']","threshold":1,"notify":{"emails":[],"webhook":"https://hooks.example.com/T000/secret"}}`)
	path := "/v1/monitors/" + m["id"].(string)
	if !strings.HasPrefix(m["webhook_secret"].(string), "whsec_") {
		t.Errorf("%v", m)
	}
	for _, p := range []string{path, "/v1/monitors"} {
		if body := h.do("member", "GET", p, "").Body.String(); strings.Contains(body, "T000") || strings.Contains(body, "whsec_") || !strings.Contains(body, "https://hooks.example.com/[hidden]") {
			t.Errorf("%s: %s", p, body)
		}
	}
	h.wants("member", "POST", path+"/test?notify=true", "", 403, "missing_scope")
	if got := h.must(200, "member", "POST", path+"/test", ""); got["state"] != "ok" || got["value"] != 0.0 {
		t.Errorf("%v", got)
	}
}

func TestCompressedIngest(t *testing.T) {
	h := newHarness(t, nil)
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write([]byte(`{"message":"zipped"}`))
	_ = z.Close()
	if w := h.do("ingest", "POST", "/v1/ingest/web", b.String(), "Content-Encoding", "gzip"); w.Code != 200 {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if u := h.must(200, "query", "GET", "/v1/usage", ""); u["ingested_bytes"] != 20.0 {
		t.Errorf("usage counts uncompressed bytes: %v", u)
	}
}

func TestMarkdownCells(t *testing.T) {
	for in, want := range map[any]string{"a|b\nc": `a\|b c`, 1.5: "1.5", nil: "", true: "true", strings.Repeat("é", 600): strings.Repeat("é", 500) + "..."} {
		if got := Cell(in); got != want {
			t.Errorf("%v: %q", in, got)
		}
	}
	if got := Cell(map[string]any{"a": 1}); got != `{"a":1}` {
		t.Error(got)
	}
	for _, rows := range [][][]any{nil, {{"x"}}} {
		if got := Markdown(&core.QueryResult{Dataset: "web", Columns: []core.Column{{Name: "a"}}, Rows: rows, Warnings: []string{"No event has the field b."}}); !strings.HasSuffix(got, "\nWarning: No event has the field b.\n") {
			t.Errorf("%q", got)
		}
	}
}

func TestPaidPlans(t *testing.T) {
	var plan *core.Plan
	h := newHarness(t, func(d *Deps) {
		d.Config.FreeIngestBytes = 10
		d.Plan = func(_ context.Context, org string) (*core.Plan, error) {
			if org != "org_a" {
				return nil, nil
			}
			return plan, nil
		}
	})
	event := `{"message":"0123456789"}`
	h.wants("ingest", "POST", "/v1/ingest/web", event, 403, "quota_exceeded")
	if !strings.Contains(h.do("ingest", "POST", "/v1/ingest/web", event).Body.String(), "Settings, Plan") {
		t.Error("the error does not say how to get more")
	}
	plan = &core.Plan{Name: "pro", IngestBytes: 1000, RetentionDays: 90, Datasets: 200}
	h.wants("ingest", "POST", "/v1/ingest/web", event, 403, "quota_exceeded") // remembered for a minute
	h.api.PlanChanged("org_a")
	h.must(200, "ingest", "POST", "/v1/ingest/web", event)
	u := h.must(200, "query", "GET", "/v1/usage", "")
	if l := u["limits"].(map[string]any); u["plan"] != "pro" || l["ingest_bytes_month"] != 1000.0 || l["retention_days"] != 90.0 || l["datasets"] != 200.0 {
		t.Errorf("%v", u)
	}
	h.must(200, "owner", "PATCH", "/v1/datasets/web", `{"retention_days":90}`)
	kept := func() int {
		h.api.PlanChanged("org_a")
		if err := h.api.enforceRetention(context.Background()); err != nil {
			t.Fatal(err)
		}
		return h.engine.retained[0].RetentionDays
	}
	if n := kept(); n != 90 {
		t.Errorf("kept %d days", n)
	}
	plan = nil // it ended, and the time after it too
	if n := kept(); n != 30 {
		t.Errorf("kept %d days", n)
	}
	if ds := h.must(200, "owner", "GET", "/v1/datasets/web", ""); ds["retention_days"] != 90.0 {
		t.Errorf("a new plan should bring the old setting back: %v", ds)
	}
	if n, err := h.api.UsedBytes(context.Background(), "org_a", "2026-11"); n != 0 || err != nil {
		t.Errorf("%d %v", n, err)
	}
}
