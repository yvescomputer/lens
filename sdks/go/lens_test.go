package lens_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/slogtest"
	"time"

	lens "github.com/yvescomputer/lens/sdks/go"
)

var ctx = context.Background()

// record logs with fn and returns the delivered events.
func record(t *testing.T, cfg lens.Config, fn func(*lens.Logger)) []object {
	t.Helper()
	srv := newFakeServer(t, nil)
	cfg.URL, cfg.Token = srv.URL, "lens_test_token"
	log := lens.New(cfg)
	defer log.Close()
	fn(log)
	_ = log.Flush(ctx)
	events, _ := srv.delivered()
	return events
}

type inner struct {
	Region string `json:"region"`
}

type order struct {
	inner
	ID       int               `json:"id"`
	Password string            `json:"password"`
	Note     string            `json:"note,omitempty"`
	Skipped  string            `json:"-"`
	Labels   map[int]string    `json:"labels"`
	Next     *order            `json:"next"`
	Raw      json.RawMessage   `json:"raw"`
	Addr     netip.Addr        `json:"addr"`
	Extra    map[string]string `json:"extra"`
	hidden   int
}

func TestGoValues(t *testing.T) {
	o := &order{inner: inner{"eu"}, ID: 7, Password: "x", Labels: map[int]string{1: "a"}, Raw: json.RawMessage(`{"token":"x","n":12345678901234567}`), Addr: netip.MustParseAddr("192.0.2.1"), hidden: 1}
	o.Next = o
	u, _ := url.Parse("https://ann:hunter2@example.com/x")
	events := record(t, lens.Config{}, func(log *lens.Logger) {
		log.Info(ctx, "bad \xff utf8", lens.Fields{
			"order": o, "url": u, "f": func() {}, "nilerr": error(nil), "nilptr": (*order)(nil), "took": 1500 * time.Millisecond,
			"big": new(big.Int).Lsh(big.NewInt(1), 70), "small": 1e-9, "f32": float32(0.1), "level_name": slog.LevelWarn,
			"wrapped": fmt.Errorf("outer: %w", errors.New("inner")), "joined": errors.Join(errors.New("a"), errors.New("b")),
			"secret_tokens_used": 1, "nilmarshal": (*DemoError)(nil),
		})
	})
	want := object{
		"level": "info", "message": "bad \ufffd utf8",
		"order": object{
			"region": "eu", "id": 7.0, "password": "[redacted]", "labels": object{"1": "a"}, "next": "[circular]",
			"raw": object{"token": "[redacted]", "n": 12345678901234567.0}, "addr": "192.0.2.1", "extra": nil,
		},
		"url": "https://ann:xxxxx@example.com/x", "f": "[unserializable]", "nilerr": nil, "nilptr": nil, "took": 1.5e9,
		"big": "1180591620717411303424", "small": 1e-9, "f32": 0.1, "level_name": "WARN",
		"wrapped":            object{"type": "fmt.wrapError", "message": "outer: inner", "cause": object{"type": "errors.errorString", "message": "inner"}},
		"joined":             object{"type": "errors.joinError", "message": "a\nb", "cause": object{"type": "errors.errorString", "message": "a"}},
		"secret_tokens_used": "[redacted]", "nilmarshal": nil,
	}
	delete(events[0], "_id")
	delete(events[0], "_time")
	if err := compare("event", want, any(events[0])); err != nil {
		t.Error(err)
	}
}

func TestValuesWithPointerMethods(t *testing.T) {
	type job struct {
		Size big.Int
		Link url.URL
	}
	u, _ := url.Parse("https://ann:hunter2@example.com/x")
	events := record(t, lens.Config{}, func(log *lens.Logger) {
		log.Info(ctx, "x", lens.Fields{"job": &job{*big.NewInt(5), *u}, "url": *u})
	})
	want := object{"Size": 5.0, "Link": "https://ann:xxxxx@example.com/x"}
	if err := compare("job", want, events[0]["job"]); err != nil || events[0]["url"] != want["Link"] {
		t.Errorf("%v, %v", err, events[0]["url"])
	}
}

func TestHugeObjectGraphs(t *testing.T) {
	var graph any = 1
	for range 8 { // 100 references per level, 10^16 values
		level := make([]any, 100)
		for i := range level {
			level[i] = graph
		}
		graph = level
	}
	start := time.Now()
	events := record(t, lens.Config{}, func(log *lens.Logger) {
		log.Info(ctx, "x", lens.Fields{"graph": graph, "trace_id": "t"})
	})
	raw, _ := json.Marshal(events[0])
	if time.Since(start) > 2*time.Second || !strings.Contains(string(raw), "[too big]") || events[0]["trace_id"] != "t" {
		t.Errorf("took %v: %.200s", time.Since(start), raw)
	}
}

func TestCauseLimit(t *testing.T) {
	err := errors.New("root")
	for i := range 8 {
		err = fmt.Errorf("%d: %w", i, err)
	}
	events := record(t, lens.Config{}, func(log *lens.Logger) { log.Error(ctx, "x", lens.Err(err)) })
	n := 0
	for e, ok := events[0]["error"].(object); ok; e, ok = e["cause"].(object) {
		n++
	}
	if n != 6 {
		t.Errorf("want the error and 5 causes, got %d", n)
	}
}

func TestSlogHandler(t *testing.T) {
	srv := newFakeServer(t, nil)
	slogtest.Run(t, func(t *testing.T) slog.Handler {
		if strings.HasSuffix(t.Name(), "/zero-time") {
			t.Skip("Lens events always have a time, a record without one gets the current time")
		}
		log := lens.New(lens.Config{URL: srv.URL, Token: "x"})
		t.Cleanup(log.Close)
		return flushing{log.Handler(), log}
	}, func(t *testing.T) map[string]any {
		events, _ := srv.delivered()
		e := events[len(events)-1]
		e[slog.TimeKey], e[slog.LevelKey], e[slog.MessageKey] = e["_time"], e["level"], e["message"]
		return e
	})
}

// flushing sends every record at once, so that slogtest can read it back.
type flushing struct {
	slog.Handler
	log *lens.Logger
}

func (f flushing) Handle(ctx context.Context, r slog.Record) error {
	defer f.log.Flush(ctx)
	return f.Handler.Handle(ctx, r)
}
func (f flushing) WithAttrs(a []slog.Attr) slog.Handler {
	return flushing{f.Handler.WithAttrs(a), f.log}
}
func (f flushing) WithGroup(n string) slog.Handler { return flushing{f.Handler.WithGroup(n), f.log} }

func TestSlogDetails(t *testing.T) {
	events := record(t, lens.Config{Service: "web", Level: "info"}, func(log *lens.Logger) {
		l := slog.New(log.With(lens.Fields{"bound": 1}).Handler())
		l.Debug("hidden")
		c := lens.ContextWith(ctx, lens.Fields{"request_id": "r1"})
		l.WithGroup("http").With("status", 500).ErrorContext(c, "failed", "token", "x", "error", errors.New("boom"))
		l.Log(ctx, slog.LevelError+4, "dead")
	})
	delete(events[0], "_id")
	delete(events[0], "_time")
	want := object{
		"level": "error", "message": "failed", "service": "web", "bound": 1.0, "request_id": "r1",
		"http": object{"status": 500.0, "token": "[redacted]", "error": object{"type": "errors.errorString", "message": "boom"}},
	}
	if err := compare("event", want, any(events[0])); err != nil {
		t.Error(err)
	}
	if len(events) != 2 || events[1]["level"] != "fatal" {
		t.Errorf("got %v", events)
	}
}

func TestMiddleware(t *testing.T) {
	var outgoing string
	events := record(t, lens.Config{}, func(log *lens.Logger) {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /ok/{id}", func(w http.ResponseWriter, r *http.Request) {
			outgoing = lens.Traceparent(r.Context())
			log.Info(r.Context(), "inside")
			w.WriteHeader(201)
			w.Write([]byte("hello"))
			w.(http.Flusher).Flush()
		})
		mux.HandleFunc("/panic", func(http.ResponseWriter, *http.Request) { panic("boom") })
		h := log.Middleware(mux)

		r := httptest.NewRequest("GET", "/ok/7?token=x", nil)
		r.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
		r.Header.Set("X-Request-Id", "r1")
		h.ServeHTTP(httptest.NewRecorder(), r)
		func() {
			defer func() {
				if recover() != "boom" {
					t.Error("the panic must reach the server")
				}
			}()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/panic", nil))
		}()
	})
	inside, ok, failed := events[0], events[1], events[2]
	if inside["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" || inside["span_id"] != ok["span_id"] || inside["request_id"] != "r1" {
		t.Errorf("trace fields: %v", inside)
	}
	if outgoing != fmt.Sprintf("00-%s-%s-01", ok["trace_id"], ok["span_id"]) {
		t.Errorf("outgoing header %q", outgoing)
	}
	if ok["_time"].(string) > inside["_time"].(string) {
		t.Error("a span starts when the request starts")
	}
	// The same shape as in every other SDK with a request log.
	want := object{
		"level": "info", "message": "GET /ok/{id}", "kind": "span", "name": "GET /ok/{id}", "method": "GET", "path": "/ok/7", "route": "/ok/{id}",
		"http_status": 201.0, "bytes": 5.0, "status": "ok", "request_id": "r1", "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736",
		"parent_span_id": "00f067aa0ba902b7", "span_id": ok["span_id"], "duration_ms": ok["duration_ms"],
	}
	delete(ok, "_id")
	delete(ok, "_time")
	if err := compare("request", want, ok); err != nil {
		t.Errorf("%v %v", err, ok)
	}
	if failed["level"] != "error" || failed["status"] != "error" || failed["http_status"] != 500.0 || failed["request_id"] != failed["span_id"] || !strings.Contains(failed["error"].(object)["stack"].(string), "TestMiddleware") || len(failed["trace_id"].(string)) != 32 {
		t.Errorf("panic event: %v", failed)
	}
}

func TestMiddlewareKeepsTheWriterUsable(t *testing.T) {
	events := record(t, lens.Config{}, func(log *lens.Logger) {
		h := log.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/copy" {
				_, _ = io.Copy(w, strings.NewReader("copied"))
				return
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")
			conn.Close()
		}))
		handled := make(chan bool, 2)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(w, r)
			handled <- true
		}))
		defer srv.Close()
		for _, path := range []string{"/copy", "/socket"} {
			res, err := http.Get(srv.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			<-handled
		}
	})
	if len(events) != 2 || events[0]["bytes"] != 6.0 || events[1]["http_status"] != 101.0 {
		t.Errorf("got %v", events)
	}
}

type panicking struct{}

func (panicking) RoundTrip(*http.Request) (*http.Response, error) { panic("boom") }

func TestPanickingClientDoesNotReachTheApp(t *testing.T) {
	stderr := captureStderr(t)
	log := lens.New(lens.Config{Token: "x", HTTPClient: &http.Client{Transport: panicking{}}, RetryBase: time.Millisecond})
	log.Info(ctx, "x")
	log.Close()
	if out := stderr(); !strings.Contains(out, "after 5 tries") {
		t.Errorf("got %q", out)
	}
}

func TestConsoleWithoutToken(t *testing.T) {
	stderr := captureStderr(t)
	log := lens.New(lens.Config{Service: "web"})
	log.Warn(ctx, "careful", lens.Fields{"password": "x", "n": 1})
	log.Close()
	if out := stderr(); !strings.Contains(out, `WARN  careful {"n":1,"password":"[redacted]","service":"web"}`) {
		t.Errorf("got %q", out)
	}
}

func TestEnvironment(t *testing.T) {
	srv := newFakeServer(t, nil)
	for k, v := range map[string]string{"LENS_TOKEN": "lens_env", "LENS_DATASET": "from-env", "LENS_URL": srv.URL + "/", "LENS_SERVICE": "svc", "LENS_ENV": "prod"} {
		t.Setenv(k, v)
	}
	log := lens.New(lens.Config{})
	log.Info(ctx, "x")
	log.Close()
	r := srv.snapshot()[0]
	if r.path != "/v1/ingest/from-env" || r.header.Get("Authorization") != "Bearer lens_env" || r.events[0]["service"] != "svc" || r.events[0]["env"] != "prod" {
		t.Errorf("got %+v", r)
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	stderr := captureStderr(t)
	target := newFakeServer(t, nil)
	srv := newFakeServer(t, []answer{{Status: 307, Headers: map[string]string{"Location": target.URL}}})
	log := lens.New(lens.Config{URL: srv.URL, Token: "x"})
	log.Info(ctx, "x")
	log.Close()
	if len(target.snapshot()) != 0 || !strings.Contains(stderr(), "status 307") {
		t.Error("the redirect was followed")
	}
}

func TestConcurrentUse(t *testing.T) {
	events := record(t, lens.Config{}, func(log *lens.Logger) {
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				child := log.With(lens.Fields{"g": g})
				for i := range 500 {
					child.Info(ctx, "x", lens.Fields{"i": i})
					if i%100 == 0 {
						_ = log.Flush(ctx)
					}
				}
			}()
		}
		wg.Wait()
	})
	ids := map[any]bool{}
	for _, e := range events {
		ids[e["_id"]] = true
	}
	if len(ids) != 4000 {
		t.Errorf("want 4000 events, got %d", len(ids))
	}
}

func TestFlushHonoursContext(t *testing.T) {
	captureStderr(t)
	srv := newFakeServer(t, []answer{{Hang: true}})
	log := lens.New(lens.Config{URL: srv.URL, Token: "x", CloseTimeout: 50 * time.Millisecond})
	defer log.Close()
	log.Info(ctx, "x")
	c, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := log.Flush(c); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
}

func BenchmarkInfo(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	log := lens.New(lens.Config{URL: srv.URL, Token: "x"})
	defer log.Close()
	b.ReportAllocs()
	for i := range b.N {
		log.Info(ctx, "user signed in", lens.Fields{"user_id": i, "path": "/api/login", "ok": true})
	}
}
