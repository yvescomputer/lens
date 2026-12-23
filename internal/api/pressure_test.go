package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
	"github.com/yvescomputer/lens/internal/ingest"
)

func (h *harness) post(who, path string, body io.Reader, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, body)
	r.Header.Set("Authorization", "Bearer "+who)
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}

type unread struct{ t *testing.T }

func (u unread) Read([]byte) (int, error) {
	u.t.Error("the body was read")
	return 0, io.EOF
}

func TestHopelessIngestIsRefusedBeforeTheBodyIsRead(t *testing.T) {
	h := newHarness(t, func(d *Deps) { d.Config.FreeIngestBytes, d.Config.MaxDiskBytes = 7, 100 })
	h.must(200, "ingest", "POST", "/v1/ingest/web", `{"a":1}`)
	if w := h.post("ingest", "/v1/ingest/web", unread{t}); w.Code != 403 || errorCode(w) != "quota_exceeded" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	h.engine.disk = 100
	if w := h.post("ingest", "/v1/ingest/web", unread{t}); w.Code != 507 {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestBudget(t *testing.T) {
	b := newBudget(100, 30)
	for i, step := range []struct {
		key  string
		n    int64
		want bool
	}{{"a", 50, true}, {"a", 1, false}, {"b", 20, true}, {"b", 10, true}, {"b", 1, false}, {"c", 21, false}, {"c", 20, true}} {
		if got := b.take(step.key, step.n); got != step.want {
			t.Errorf("step %d: %v", i, got)
		}
	}
	b.give("a", 50)
	b.give("b", 30)
	b.give("c", 20)
	if b.used != 0 || len(b.keys) != 0 {
		t.Errorf("%+v", b)
	}
	b = newBudget(1000, 1000)
	if !b.take("a", 1000) || !b.take("b", 10) || b.take("b", 1) {
		t.Error("a full budget must leave room for small bodies, and only for them")
	}
}

func TestSlowBodiesAreLimited(t *testing.T) {
	h := newHarness(t, nil)
	h.api.bodies = newBudget(1000, 100)
	slow, finish := io.Pipe()
	done := make(chan int)
	go func() { done <- h.post("ingest", "/v1/ingest/web", slow).Code }()
	_, _ = finish.Write([]byte(`{"message":"half`))
	_, _ = finish.Write([]byte(" ")) // read only after the first part was counted
	w := h.post("ingest", "/v1/ingest/web", strings.NewReader(`{"message":"`+strings.Repeat("x", 80)+`"}`))
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := h.post("foreign", "/v1/ingest/web", strings.NewReader(`{"a":1}`)); w.Code != 200 {
		t.Errorf("another org: %d %s", w.Code, w.Body)
	}
	_, _ = finish.Write([]byte(`"}`))
	_ = finish.Close()
	if code := <-done; code != 200 {
		t.Error(code)
	}
	if h.api.bodies.used != 0 {
		t.Error("bytes were not given back", h.api.bodies.used)
	}
}

// A body that is small on the wire but large in memory must not take a slot small ones need.
func TestLargeBodiesGoOneAtATime(t *testing.T) {
	h := newHarness(t, func(d *Deps) { d.Config.FreeIngestBytes = 0 })
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write([]byte(`{"message":"` + strings.Repeat("x", 3<<20) + `"}`))
	_ = z.Close()
	large := func() (*http.Request, []byte) {
		r := httptest.NewRequest("POST", "/v1/ingest/web", nil)
		r.Header.Set("Content-Encoding", "gzip")
		return r, b.Bytes()
	}
	_, leave, err := h.api.decompress(large())
	if err != nil {
		t.Fatal(err)
	}
	if len(h.api.lanes[0].slots) != 0 || len(h.api.lanes[1].slots) != 1 {
		t.Fatal("the large body is in the wrong lane")
	}
	r, wire := large()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, _, err := h.api.decompress(r.WithContext(ctx), wire); err != context.DeadlineExceeded {
		t.Errorf("a second large body went ahead: %v", err)
	}
	if w := h.do("ingest", "POST", "/v1/ingest/web", `{"a":1}`); w.Code != 200 {
		t.Errorf("a small body waited: %d", w.Code)
	}
	leave()
	r = httptest.NewRequest("POST", "/v1/ingest/web", nil)
	if _, _, err := h.api.decompress(r, make([]byte, ingest.MaxRaw+1)); err != ingest.ErrTooLarge {
		t.Errorf("%v", err)
	}
	if len(h.api.lanes[0].slots)+len(h.api.lanes[1].slots) != 0 {
		t.Error("a slot was not given back")
	}
}

func TestOneOrgCannotTakeAllParseSlots(t *testing.T) {
	h := newHarness(t, nil)
	for range maxParsesPerOrg {
		if !h.api.parses.acquire(context.Background(), "org_a", 0) {
			t.Fatal("no slot")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := h.api.parseAndStore(httptest.NewRequestWithContext(ctx, "POST", "/v1/ingest/web", nil), core.DatasetRef{OrgID: "org_a"}, []byte(`{}`)); err == nil {
		t.Error("a fifth batch of one org went ahead")
	}
	h.must(200, "foreign", "POST", "/v1/ingest/web", `{"a":1}`)
}

// stuckWriter is a client that stops reading.
type stuckWriter struct {
	http.ResponseWriter
	stuck, resume chan struct{}
}

func (w *stuckWriter) Write(b []byte) (int, error) {
	w.stuck <- struct{}{}
	<-w.resume
	return w.ResponseWriter.Write(b)
}

func TestSlowReadersOfLargeAnswersAreLimited(t *testing.T) {
	h := newHarness(t, nil)
	h.api.replies = newBudget(1<<30, 300<<10)
	reply := h.api.Handler(h.api.handle(func(w http.ResponseWriter, r *http.Request, _ *core.Principal) error {
		return sendJSON(w, 200, strings.Repeat("<", 200<<10))
	}))
	get := func(w http.ResponseWriter, who string) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+who)
		reply.ServeHTTP(w, r)
	}
	slow := &stuckWriter{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	done := make(chan struct{})
	go func() { get(slow, "query"); close(done) }()
	<-slow.stuck
	for who, want := range map[string]int{"query": 429, "foreign": 200} {
		w := httptest.NewRecorder()
		if get(w, who); w.Code != want {
			t.Errorf("%s: %d", who, w.Code)
		}
	}
	close(slow.resume)
	<-done
	w := httptest.NewRecorder()
	if get(w, "query"); w.Code != 200 || w.Body.Len() != 200<<10+3 { // the text is not escaped for HTML
		t.Errorf("%d, %d bytes", w.Code, w.Body.Len())
	}
	if h.api.replies.used != 0 {
		t.Error("bytes were not given back", h.api.replies.used)
	}
}

func TestStoredTextIsLimited(t *testing.T) {
	h := newHarness(t, nil)
	h.must(201, "owner", "POST", "/v1/datasets", `{"name":"web"}`)
	query := "['web'] // " + strings.Repeat("<", 32_000)
	panel := `{"title":"t","query":"` + query + `"}`
	dashboard := `{"name":"d","panels":[` + strings.Repeat(panel+",", 29) + panel + `]}` // 1 MB
	for range 3 {
		h.must(201, "owner", "POST", "/v1/dashboards", dashboard)
	}
	id := h.must(201, "owner", "POST", "/v1/dashboards", dashboard)["id"].(string)
	h.wants("owner", "POST", "/v1/dashboards", dashboard, 403, "limit_reached")
	h.must(200, "owner", "PATCH", "/v1/dashboards/"+id, dashboard) // its own old text does not count
	small := h.must(201, "owner", "POST", "/v1/dashboards", `{"name":"d","panels":[]}`)["id"].(string)
	h.wants("owner", "PATCH", "/v1/dashboards/"+small, dashboard, 403, "limit_reached")

	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i := range 25 {
				if h.do("owner", "POST", "/v1/saved", fmt.Sprintf(`{"name":"s%d","query":"%s"}`, i, query)).Code == 201 {
					ok.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if n := int(ok.Load()); n != maxStoredText/len(query) {
		t.Errorf("%d saved queries of 32 KB fit", n)
	}
}

func TestDeletingADatasetLeavesOthersAlone(t *testing.T) {
	h := newHarness(t, nil)
	for _, who := range []string{"foreign", "owner"} {
		h.must(200, who, "POST", "/v1/ingest/web", `{"a":1}`)
		h.must(204, who, "DELETE", "/v1/datasets/web?confirm=web", "")
	}
	if n := len(h.engine.dropped); n != 2 {
		t.Errorf("two deletes dropped %d datasets", n)
	}
}

func TestAnswersThatCannotBeEncodedAreErrors(t *testing.T) {
	w := httptest.NewRecorder()
	httpx.JSON(w, 200, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))
	if w.Code != 500 || errorCode(w) != "internal" {
		t.Errorf("%d %q", w.Code, w.Body)
	}
	h := newHarness(t, nil)
	h.must(201, "owner", "POST", "/v1/datasets", `{"name":"web"}`)
	for _, edge := range []string{`"end":"9999-12-31T23:59:59-23:00"`, `"start":"0000-01-01T00:00:00+23:00"`} {
		h.wants("query", "POST", "/v1/query", `{"query":"['web']",`+edge+`}`, 400, "invalid_time")
	}
}

func TestRepeatedResourcesCount(t *testing.T) {
	h := newHarness(t, nil)
	body := `{"resourceLogs":[{"resource":{"attributes":[{"key":"a","value":{"stringValue":"` + strings.Repeat("x", 10_000) + `"}}]},"scopeLogs":[{"logRecords":[` +
		strings.Repeat(`{},`, 999) + `{}]}]}]}`
	if w := h.do("ingest", "POST", "/v1/logs", body, "X-Lens-Dataset", "web", "Content-Type", "application/json"); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if u := h.must(200, "query", "GET", "/v1/usage", "")["ingested_bytes"].(float64); u < 1_000_000 || u > 1_100_000 {
		t.Errorf("10 MB of events from %d bytes counted as %.0f", len(body), u)
	}
}
