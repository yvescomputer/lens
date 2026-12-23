package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
	"github.com/yvescomputer/lens/internal/ingest"
)

type handler func(w http.ResponseWriter, r *http.Request, p *core.Principal) error

func (a *API) Routes(mux *http.ServeMux) {
	for pattern, h := range a.routes() {
		mux.HandleFunc(pattern, a.handle(h))
	}
	for _, path := range []string{"/v1/ingest/{dataset}", "/v1/datasets/{dataset}/ingest", "/v1/logs", "/v1/traces"} {
		mux.HandleFunc("POST "+path, a.ingest)
		mux.HandleFunc("OPTIONS "+path, preflight)
	}
	mux.HandleFunc("GET /healthz", a.health)
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		a.fail(w, r, core.Errorf(404, "route_not_found", "There is no route "+r.Method+" "+r.URL.Path+".", "See /openapi.json for every route."))
	})
}

func (a *API) routes() map[string]handler {
	return map[string]handler{
		"GET /v1/datasets":                                list(a.ListDatasets),
		"POST /v1/datasets":                               create(a.CreateDataset),
		"GET /v1/datasets/{name}":                         get("name", a.GetDataset),
		"PATCH /v1/datasets/{name}":                       update("name", a.UpdateDataset),
		"DELETE /v1/datasets/{name}":                      a.deleteDataset,
		"GET /v1/datasets/{name}/fields":                  a.fields,
		"GET /v1/datasets/{name}/events/{id}/surrounding": a.surrounding,
		"GET /v1/datasets/{name}/traces/{trace_id}":       a.trace,
		"POST /v1/query":                                  a.query,
		"GET /v1/tail":                                    a.tail,
		"POST /v1/patterns":                               ask(a.Patterns),
		"POST /v1/compare":                                ask(a.Compare),
		"GET /v1/saved":                                   list(a.ListSaved),
		"POST /v1/saved":                                  create(a.CreateSaved),
		"PATCH /v1/saved/{id}":                            update("id", a.UpdateSaved),
		"DELETE /v1/saved/{id}":                           remove(a.DeleteSaved),
		"GET /v1/dashboards":                              list(a.ListDashboards),
		"POST /v1/dashboards":                             create(a.CreateDashboard),
		"GET /v1/dashboards/{id}":                         get("id", a.GetDashboard),
		"PATCH /v1/dashboards/{id}":                       update("id", a.UpdateDashboard),
		"DELETE /v1/dashboards/{id}":                      remove(a.DeleteDashboard),
		"GET /v1/monitors":                                list(a.ListMonitors),
		"POST /v1/monitors":                               create(a.CreateMonitor),
		"GET /v1/monitors/{id}":                           get("id", a.GetMonitor),
		"PATCH /v1/monitors/{id}":                         update("id", a.UpdateMonitor),
		"DELETE /v1/monitors/{id}":                        remove(a.DeleteMonitor),
		"GET /v1/monitors/{id}/history":                   a.history,
		"POST /v1/monitors/{id}/test":                     a.testMonitor,
		"GET /v1/usage":                                   a.usageRoute,
	}
}

// handle authenticates, applies the caller's rate limit and writes errors.
func (a *API) handle(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := a.authenticate(r)
		if err == nil {
			if rec, ok := w.(*recorder); ok {
				rec.org = p.OrgID
			}
			err = h(w, r.WithContext(core.WithPrincipal(r.Context(), p)), p)
		}
		if err != nil {
			a.fail(w, r, err)
		}
	}
}

func (a *API) authenticate(r *http.Request) (*core.Principal, error) {
	p, err := a.identity.Authenticate(r)
	if err != nil {
		return nil, err
	}
	if ok, wait := a.perCaller.allow(p.Kind+p.ID, 1); !ok {
		return nil, &rateLimited{wait, "This caller sends too many requests."}
	}
	return p, nil
}

func (a *API) fail(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil && errors.Is(err, context.Canceled) {
		return // the client is gone
	}
	var limited *rateLimited
	if errors.As(err, &limited) {
		limited.header(w)
	}
	httpx.Fail(w, r, err)
}

// maxQuietReply is the size up to which answers are not counted.
const maxQuietReply = 64 << 10

// send writes an answer. A client that reads slowly keeps it in memory for minutes, so large ones
// count against the budget of the org.
func send(w http.ResponseWriter, status int, contentType string, body []byte) error {
	if rec, ok := w.(*recorder); ok && len(body) > maxQuietReply {
		n := int64(len(body))
		if !rec.replies.take(rec.org, n) {
			return &rateLimited{5 * time.Second, "Too many large answers are being sent at once."}
		}
		defer rec.replies.give(rec.org, n)
	}
	httpx.Send(w, status, contentType, body)
	return nil
}

func sendJSON(w http.ResponseWriter, status int, v any) error {
	b, err := httpx.Encode(v)
	if err != nil {
		return err
	}
	return send(w, status, "application/json; charset=utf-8", b)
}

func items[T any](w http.ResponseWriter, list []T, err error) error {
	if err != nil {
		return err
	}
	if list == nil {
		list = []T{}
	}
	return sendJSON(w, 200, map[string]any{"items": list})
}

func object[T any](w http.ResponseWriter, status int, v *T, err error) error {
	if err != nil {
		return err
	}
	return sendJSON(w, status, v)
}

func list[T any](f func(context.Context, *core.Principal) ([]T, error)) handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		v, err := f(r.Context(), p)
		return items(w, v, err)
	}
}

func get[T any](key string, f func(context.Context, *core.Principal, string) (*T, error)) handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		v, err := f(r.Context(), p, r.PathValue(key))
		return object(w, 200, v, err)
	}
}

func ask[In, Out any](f func(context.Context, *core.Principal, In) (*Out, error)) handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		var in In
		if err := need(p, core.ScopeQuery); err != nil {
			return err
		}
		if err := httpx.Read(w, r, &in); err != nil {
			return err
		}
		v, err := f(r.Context(), p, in)
		return object(w, 200, v, err)
	}
}

func create[In, Out any](f func(context.Context, *core.Principal, *http.Request, In) (*Out, error)) handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		var in In
		if err := need(p, core.ScopeManage); err != nil {
			return err
		}
		if err := httpx.Read(w, r, &in); err != nil {
			return err
		}
		v, err := f(r.Context(), p, r, in)
		return object(w, 201, v, err)
	}
}

func update[In, Out any](key string, f func(context.Context, *core.Principal, *http.Request, string, In) (*Out, error)) handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		var in In
		if err := need(p, core.ScopeManage); err != nil {
			return err
		}
		if err := httpx.Read(w, r, &in); err != nil {
			return err
		}
		v, err := f(r.Context(), p, r, r.PathValue(key), in)
		return object(w, 200, v, err)
	}
}

func remove(f func(context.Context, *core.Principal, *http.Request, string) error) handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		err := f(r.Context(), p, r, r.PathValue("id"))
		if err == nil {
			w.WriteHeader(http.StatusNoContent)
		}
		return err
	}
}

func (a *API) deleteDataset(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	err := a.DeleteDataset(r.Context(), p, r, r.PathValue("name"), r.URL.Query().Get("confirm"))
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

func (a *API) fields(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	f, err := a.Fields(r.Context(), p, r.PathValue("name"))
	return items(w, f, err)
}

func (a *API) surrounding(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	n := [2]int{20, 20}
	for i, key := range []string{"before", "after"} {
		if s := r.URL.Query().Get(key); s != "" {
			v, err := strconv.Atoi(s)
			if err != nil {
				return invalidField("range", key+" must be a number.", "Send a number between 0 and 500.")
			}
			n[i] = v
		}
	}
	events, err := a.Surrounding(r.Context(), p, r.PathValue("name"), r.PathValue("id"), n[0], n[1])
	return items(w, events, err)
}

func (a *API) trace(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	events, err := a.Trace(r.Context(), p, r.PathValue("name"), r.PathValue("trace_id"))
	return items(w, events, err)
}

func (a *API) history(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	checks, err := a.MonitorHistory(r.Context(), p, r.PathValue("id"))
	return items(w, checks, err)
}

func (a *API) testMonitor(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if r.URL.Query().Get("notify") == "true" {
		res, err := a.TestNotification(r.Context(), p, r, r.PathValue("id"))
		return object(w, 200, res, err)
	}
	res, err := a.TestMonitor(r.Context(), p, r.PathValue("id"))
	return object(w, 200, res, err)
}

func (a *API) usageRoute(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	u, err := a.Usage(r.Context(), p)
	return object(w, 200, u, err)
}

func (a *API) query(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := need(p, core.ScopeQuery); err != nil {
		return err
	}
	var in struct {
		QueryInput
		Format string `json:"format"`
	}
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	if in.Format != "" && in.Format != "json" && in.Format != "markdown" {
		return invalidField("format", "The format "+quote(in.Format)+" is not known.", "Use json or markdown.")
	}
	res, err := a.Query(r.Context(), p, in.QueryInput)
	if err != nil {
		return err
	}
	if in.Format == "markdown" {
		return send(w, 200, "text/markdown; charset=utf-8", []byte(Markdown(res)))
	}
	return sendJSON(w, 200, res)
}

func (a *API) tail(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := need(p, core.ScopeQuery); err != nil {
		return err
	}
	if !a.tails.acquire(r.Context(), p.OrgID, 0) {
		return &rateLimited{10 * time.Second, "This organisation has too many open tails."}
	}
	defer a.tails.release(p.OrgID)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(a.tailsDone, cancel)()
	events, err := a.Tail(ctx, p, r.URL.Query().Get("dataset"), r.URL.Query().Get("filter"))
	if a.tailsDone.Err() != nil {
		return core.Errorf(503, "shutting_down", "The server is restarting.", "Connect again in a few seconds.")
	}
	if err != nil {
		return err
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	write := func(s string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second)) // replaces the server's limit for whole responses
		_, err := w.Write([]byte(s))
		return err == nil && rc.Flush() == nil
	}
	if !write(": connected\n\n") {
		return nil
	}
	beat := time.NewTicker(a.heartbeat)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e, ok := <-events:
			if !ok {
				return nil
			}
			b, err := json.Marshal(e)
			if err != nil {
				return nil
			}
			if !write("event: log\ndata: " + string(b) + "\n\n") {
				return nil
			}
		case <-beat.C:
			// A revoked token or ended session must not keep reading.
			if again, err := a.identity.Authenticate(r); err != nil || again.OrgID != p.OrgID || !again.Has(core.ScopeQuery) {
				write("event: end\ndata: {\"reason\":\"unauthorized\"}\n\n")
				return nil
			}
			if !write(": heartbeat\n\n") {
				return nil
			}
		}
	}
}

func cors(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Expose-Headers", "X-Request-Id, Retry-After")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
}

func preflight(w http.ResponseWriter, _ *http.Request) {
	cors(w)
	h := w.Header()
	h.Set("Access-Control-Allow-Methods", "POST")
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Content-Encoding, X-Lens-Dataset, X-Axiom-Dataset")
	h.Set("Access-Control-Max-Age", "86400")
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) ingest(w http.ResponseWriter, r *http.Request) {
	cors(w)
	otlp := r.PathValue("dataset") == ""
	fail := func(err error) {
		var e *core.Error
		if !otlp || !errors.As(err, &e) {
			a.fail(w, r, err)
			return
		}
		var limited *rateLimited
		if errors.As(err, &limited) {
			limited.header(w)
		}
		ingest.WriteOTLPError(w, ingest.IsProtobuf(r), e)
	}
	p, err := a.authenticate(r)
	if err != nil {
		fail(err)
		return
	}
	if err := need(p, core.ScopeIngest); err != nil {
		fail(err)
		return
	}
	name := r.PathValue("dataset")
	for _, h := range []string{"X-Lens-Dataset", "X-Axiom-Dataset"} {
		if name == "" {
			name = r.Header.Get(h)
		}
	}
	if name == "" {
		name = "default"
	}
	ds, err := a.ingestTarget(r.Context(), p, r, name)
	if err != nil {
		fail(err)
		return
	}
	if err := a.mayIngest(r.Context(), ds.OrgID); err != nil { // before the body costs anything
		fail(err)
		return
	}
	body := &countedBody{ReadCloser: r.Body, budget: a.bodies, key: ds.OrgID}
	defer body.release()
	r.Body = body
	wire, err := ingest.ReadWire(w, r)
	if err != nil {
		fail(err)
		return
	}
	res, err := a.parseAndStore(r, ds, wire)
	if err != nil {
		fail(err)
		return
	}
	if otlp {
		rejected := "rejectedLogRecords"
		if r.URL.Path == "/v1/traces" {
			rejected = "rejectedSpans"
		}
		ingest.WriteOTLP(w, ingest.IsProtobuf(r), rejected, res.Failures)
		return
	}
	failed := len(res.Failures)
	shown := res.Failures[:min(failed, 100)]
	if shown == nil {
		shown = []ingest.Failure{}
	}
	httpx.JSON(w, 200, map[string]any{"ingested": len(res.Events), "failed": failed, "failures": shown})
}

func (a *API) parseAndStore(r *http.Request, ds core.DatasetRef, wire []byte) (res ingest.Result, err error) {
	if !a.parses.acquire(r.Context(), ds.OrgID, parseWait) {
		return res, waited(r.Context(), "This organisation sends too many batches at once.")
	}
	defer a.parses.release(ds.OrgID)
	body, leave, err := a.decompress(r, wire)
	if err != nil {
		return res, err
	}
	defer leave()
	opt := ingest.Options{Now: a.now().UTC(), Retention: time.Duration(ds.RetentionDays) * 24 * time.Hour}
	switch r.URL.Path {
	case "/v1/logs":
		res, err = ingest.OTLPLogs(body, ingest.IsProtobuf(r), opt)
	case "/v1/traces":
		res, err = ingest.OTLPTraces(body, ingest.IsProtobuf(r), opt)
	default:
		res, err = ingest.JSON(body, opt)
	}
	if err != nil {
		return res, err
	}
	// Once accepted, the write finishes even if the client hangs up.
	// One resource repeated on every record can turn a kilobyte into 50 MB, which must not be free.
	raw := max(len(body), res.Size/10)
	return res, a.Append(context.WithoutCancel(r.Context()), ds, res.Events, int64(raw))
}

func waited(ctx context.Context, msg string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return &rateLimited{5 * time.Second, msg}
}

// decompress takes the narrowest lane the body fits in. The size is only known afterwards. leave
// must be called when the events are not needed any more.
func (a *API) decompress(r *http.Request, wire []byte) (body []byte, leave func(), err error) {
	for _, l := range a.lanes {
		t := time.NewTimer(parseWait)
		defer t.Stop()
		select {
		case l.slots <- struct{}{}:
		case <-t.C:
			return nil, nil, waited(r.Context(), "The server is busy with other batches.")
		case <-r.Context().Done():
			return nil, nil, r.Context().Err()
		}
		if body, err = ingest.Decompress(r, wire, l.max); err == nil {
			return body, func() { <-l.slots }, nil
		}
		<-l.slots
		if !errors.Is(err, ingest.ErrTooLarge) {
			break
		}
	}
	return nil, nil, err
}

// ingestTarget finds the dataset, or creates it for callers that are not limited to certain datasets.
func (a *API) ingestTarget(ctx context.Context, p *core.Principal, r *http.Request, name string) (core.DatasetRef, error) {
	row, err := a.lookup(ctx, p, name)
	if err == nil {
		return row.ref, nil
	}
	var e *core.Error
	if !errors.As(err, &e) || e.Code != "dataset_not_found" || len(p.Datasets) > 0 {
		return core.DatasetRef{}, err
	}
	row, created, err := a.insertDataset(ctx, p.OrgID, DatasetInput{Name: name})
	if err != nil {
		return core.DatasetRef{}, err
	}
	if created {
		a.identity.Audit(ctx, p, r, "dataset.create", name, map[string]any{"by": "ingest"})
	}
	return row.ref, nil
}

func (a *API) health(w http.ResponseWriter, _ *http.Request) {
	if !a.checkHealth() {
		httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		return
	}
	httpx.JSON(w, 200, map[string]string{"status": "ok"})
}

// checkHealth remembers its answer for a moment, because the check writes to disk and anyone may ask.
func (a *API) checkHealth() bool {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	if now := a.now(); a.healthAt.IsZero() || now.Sub(a.healthAt) >= healthFresh {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := a.healthy(ctx)
		if err != nil {
			a.log.Error("health check failed", "error", err)
		}
		a.healthAt, a.healthOK = now, err == nil
	}
	return a.healthOK
}

// healthy writes to the metadata database and, when the engine offers it, to the write-ahead log.
func (a *API) healthy(ctx context.Context) error {
	if _, err := a.db.ExecContext(ctx, `INSERT INTO health (id, checked_at) VALUES (1, ?) ON CONFLICT (id) DO UPDATE SET checked_at=excluded.checked_at`, a.now().UnixMilli()); err != nil {
		return fmt.Errorf("metadata database: %w", err)
	}
	if e, ok := a.engine.(interface{ Healthy(context.Context) error }); ok {
		if err := e.Healthy(ctx); err != nil {
			return fmt.Errorf("engine: %w", err)
		}
	}
	return nil
}
