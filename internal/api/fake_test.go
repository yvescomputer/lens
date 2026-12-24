package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/lql"
	"github.com/yvescomputer/lens/internal/monitor"
	"github.com/yvescomputer/lens/internal/store"
)

// fakeEngine keeps events per dataset id and answers queries with their count.
type fakeEngine struct {
	mu       sync.Mutex
	events   map[string][]core.Event
	dropped  []string
	retained []core.DatasetRef
	disk     int64
	fail     error
	block    chan struct{}
	tail     chan core.Event
	touched  []string // names of datasets any read reached
}

func (e *fakeEngine) touch(ds core.DatasetRef) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.touched = append(e.touched, ds.OrgID+"/"+ds.Name)
}

func (e *fakeEngine) Append(_ context.Context, ds core.DatasetRef, events []core.Event, _ int64) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.fail != nil {
		return e.fail
	}
	e.events[ds.ID] = append(e.events[ds.ID], events...)
	return nil
}

func (e *fakeEngine) Query(ctx context.Context, req core.QueryRequest) (*core.QueryResult, error) {
	name, err := lql.DatasetOf(req.Query)
	if err != nil {
		return nil, err
	}
	ds, err := req.Resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	e.touch(ds)
	if e.block != nil {
		select {
		case <-e.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if strings.Contains(req.Query, "trace_id ==") {
		res := &core.QueryResult{Dataset: name, Columns: []core.Column{{Name: "_time", Type: "datetime"}, {Name: "_id", Type: "string"}, {Name: "message", Type: "string"}, {Name: "http", Type: "dynamic"}, {Name: "gone", Type: "string"}}}
		for _, ev := range e.events[ds.ID] {
			res.Rows = append(res.Rows, []any{ev.Time, ev.ID, ev.Message, map[string]any{"status": 200}, nil})
		}
		return res, nil
	}
	return &core.QueryResult{Dataset: name, Start: req.Start, End: req.End, Columns: []core.Column{{Name: "count_", Type: "long"}}, Rows: [][]any{{int64(len(e.events[ds.ID]))}}}, nil
}

func (e *fakeEngine) Tail(ctx context.Context, ds core.DatasetRef, _ string) (<-chan core.Event, error) {
	e.touch(ds)
	return e.tail, nil
}

func (e *fakeEngine) Fields(_ context.Context, ds core.DatasetRef) ([]core.Field, error) {
	e.touch(ds)
	return nil, nil
}

func (e *fakeEngine) Stats(_ context.Context, ds core.DatasetRef) (core.DatasetStats, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return core.DatasetStats{Events: int64(len(e.events[ds.ID])), StoredBytes: 10}, nil
}

func (e *fakeEngine) Patterns(_ context.Context, req core.PatternRequest) (*core.PatternResult, error) {
	e.touch(req.Dataset)
	return &core.PatternResult{}, nil
}

func (e *fakeEngine) Compare(_ context.Context, req core.CompareRequest) (*core.CompareResult, error) {
	e.touch(req.Dataset)
	return &core.CompareResult{Matched: int64(req.Start.Sub(req.BaselineStart).Seconds())}, nil
}

func (e *fakeEngine) Surrounding(_ context.Context, ds core.DatasetRef, _ string, before, after int) ([]core.Event, error) {
	e.touch(ds)
	return make([]core.Event, before+after), nil
}

func (e *fakeEngine) DropDataset(_ context.Context, ds core.DatasetRef) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.fail != nil {
		return e.fail
	}
	delete(e.events, ds.ID)
	e.dropped = append(e.dropped, ds.ID)
	return nil
}

func (e *fakeEngine) EnforceRetention(_ context.Context, refs []core.DatasetRef) error {
	e.retained = refs
	return nil
}
func (e *fakeEngine) DiskBytes() int64 { return e.disk }
func (e *fakeEngine) Close() error     { return nil }

// fakeIdentity knows principals by bearer token.
type fakeIdentity struct {
	mu         sync.Mutex
	principals map[string]*core.Principal
	audits     []string
}

func (f *fakeIdentity) Authenticate(r *http.Request) (*core.Principal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p := f.principals[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]; p != nil {
		return p, nil
	}
	return nil, core.Errorf(401, "unauthorized", "Unknown token.", "Send a token.")
}
func (f *fakeIdentity) Routes(*http.ServeMux) {}
func (f *fakeIdentity) Audit(_ context.Context, p *core.Principal, _ *http.Request, action, target string, _ map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audits = append(f.audits, action+" "+target)
}
func (f *fakeIdentity) SendMail(context.Context, core.Mail) error { return nil }
func (f *fakeIdentity) MemberEmail(_ context.Context, _, userID string) (string, error) {
	if userID == "" {
		return "", nil
	}
	return "ada@example.com", nil
}

func (f *fakeIdentity) OrgEmails(context.Context, string) ([]string, error) {
	return []string{"ada@example.com"}, nil
}

type plainSealer struct{}

func (plainSealer) Seal(_ string, b []byte) ([]byte, error) { return b, nil }
func (plainSealer) Open(_ string, b []byte) ([]byte, error) { return b, nil }

type harness struct {
	t        *testing.T
	api      *API
	engine   *fakeEngine
	identity *fakeIdentity
	handler  http.Handler
	now      time.Time
	mu       sync.Mutex
}

func (h *harness) clock() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now
}

func (h *harness) advance(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.now = h.now.Add(d)
}

func newHarness(t *testing.T, change func(*Deps)) *harness {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	all := []string{core.ScopeIngest, core.ScopeQuery, core.ScopeManage}
	h := &harness{t: t, now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
		engine: &fakeEngine{events: map[string][]core.Event{}, tail: make(chan core.Event, 10)},
		identity: &fakeIdentity{principals: map[string]*core.Principal{
			"owner":   {Kind: "session", ID: "s1", UserID: "u1", OrgID: "org_a", Role: core.RoleOwner, Scopes: all},
			"member":  {Kind: "session", ID: "s2", UserID: "u2", OrgID: "org_a", Role: core.RoleMember, Scopes: []string{core.ScopeQuery}},
			"ingest":  {Kind: "token", ID: "t1", OrgID: "org_a", Scopes: []string{core.ScopeIngest}},
			"query":   {Kind: "token", ID: "t2", OrgID: "org_a", Scopes: []string{core.ScopeQuery}},
			"manage":  {Kind: "token", ID: "t3", OrgID: "org_a", Scopes: []string{core.ScopeManage}},
			"limited": {Kind: "token", ID: "t4", OrgID: "org_a", Scopes: all, Datasets: []string{"web"}},
			"oauth":   {Kind: "oauth", ID: "g1", UserID: "u1", OrgID: "org_a", Scopes: []string{core.ScopeQuery, core.ScopeManage}},
			"foreign": {Kind: "session", ID: "s9", UserID: "u9", OrgID: "org_b", Role: core.RoleOwner, Scopes: all},
			"orgless": {Kind: "session", ID: "s8", UserID: "u8", Scopes: all},
		}}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mon, err := monitor.New(monitor.Deps{DB: db, Engine: h.engine, Identity: h.identity, Sealer: plainSealer{}, SecretKey: []byte("k"), Origin: "https://lens.example.com", Logger: log, Now: h.clock})
	if err != nil {
		t.Fatal(err)
	}
	d := Deps{Engine: h.engine, Identity: h.identity, DB: db, Monitors: mon, Logger: log, Now: h.clock,
		Config: Config{FreeIngestBytes: 1 << 20, FreeRetentionDays: 30, FreeDatasets: 5}}
	if change != nil {
		change(&d)
	}
	if h.api, err = New(d); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.api.Routes(mux)
	h.handler = h.api.Handler(mux)
	return h
}

func (h *harness) do(who, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if who != "" {
		r.Header.Set("Authorization", "Bearer "+who)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}

// must sends a request that has to succeed and returns the decoded object.
func (h *harness) must(status int, who, method, path, body string) map[string]any {
	h.t.Helper()
	w := h.do(who, method, path, body)
	if w.Code != status {
		h.t.Fatalf("%s %s %s: %d %s", who, method, path, w.Code, w.Body)
	}
	var out map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			h.t.Fatalf("%s %s: %v in %s", method, path, err, w.Body)
		}
	}
	return out
}

func errorCode(w *httptest.ResponseRecorder) string {
	var out struct{ Error core.Error }
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out.Error.Code
}
