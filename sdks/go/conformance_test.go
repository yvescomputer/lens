package lens_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	lens "github.com/yvescomputer/lens/sdks/go"
)

type object = map[string]any

type caseFile struct {
	Defaults      object `json:"defaults"`
	Events        []eventCase
	RedactionKeys struct{ Redacted, Kept []string } `json:"redaction_keys"`
	Traceparent   []struct {
		Header  string
		TraceID string `json:"trace_id"`
		SpanID  string `json:"span_id"`
		Sampled bool
		Invalid bool
	}
	Transport []transportCase
}

type eventCase struct {
	Name     string
	Requires []string
	Config   object
	Calls    []struct {
		Level, Message string
		Fields         any
		With           []object
		Context        []object
	}
	Expect []object
}

type transportCase struct {
	Name   string
	Config object
	Server []answer
	Steps  []object
	Expect object
}

type answer struct {
	Status      int
	Headers     map[string]string
	Reset, Hang bool
}

func loadCases(t *testing.T) caseFile {
	t.Helper()
	raw, err := os.ReadFile("../conformance/cases.json")
	if err != nil {
		t.Skip("sdks/conformance is not part of this checkout")
	}
	var f caseFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

type request struct {
	at        time.Time
	method    string
	path      string
	header    http.Header
	bytes     int
	events    []object
	delivered bool
}

type fakeServer struct {
	*httptest.Server
	mu       sync.Mutex
	answers  []answer
	requests []request
	invalid  []string
}

func newFakeServer(t *testing.T, answers []answer) *fakeServer {
	s := &fakeServer{answers: answers}
	s.Server = httptest.NewServer(s)
	t.Cleanup(func() {
		s.CloseClientConnections()
		s.Close()
	})
	return s
}

func (s *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req := request{at: time.Now(), method: r.Method, path: r.URL.EscapedPath(), header: r.Header}
	z, err := gzip.NewReader(r.Body)
	var body []byte
	if err == nil {
		body, err = io.ReadAll(z)
	}
	for _, line := range bytes.Split(bytes.TrimSuffix(body, []byte("\n")), []byte("\n")) {
		var e object
		if e2 := json.Unmarshal(line, &e); e2 != nil && err == nil {
			err = e2
		}
		if e["message"] != "lens.dropped" {
			req.bytes += len(line) + 1
		}
		req.events = append(req.events, e)
	}

	s.mu.Lock()
	a := answer{Status: 200}
	if n := len(s.answers); n > 0 {
		a = s.answers[min(len(s.requests), n-1)]
	}
	if err != nil {
		s.invalid = append(s.invalid, err.Error())
	}
	req.delivered = !a.Reset && !a.Hang && a.Status == 200
	s.requests = append(s.requests, req)
	s.mu.Unlock()

	switch {
	case a.Reset:
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	case a.Hang:
		<-r.Context().Done()
	default:
		for k, v := range a.Headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(a.Status)
		fmt.Fprintf(w, `{"ingested":%d,"failed":0,"failures":[]}`, len(req.events))
	}
}

func (s *fakeServer) snapshot() []request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]request(nil), s.requests...)
}

// delivered returns the events that got a 200, and the lens.dropped events apart.
func (s *fakeServer) delivered() (events, dropped []object) {
	for _, r := range s.snapshot() {
		for _, e := range r.events {
			if !r.delivered {
				continue
			}
			if e["message"] == "lens.dropped" {
				dropped = append(dropped, e)
			} else {
				events = append(events, e)
			}
		}
	}
	return events, dropped
}

func newLogger(t *testing.T, url string, configs ...object) *lens.Logger {
	t.Helper()
	cfg := lens.Config{URL: url}
	all := object{}
	for _, c := range configs {
		for k, v := range c {
			all[k] = v
		}
	}
	for k, v := range all {
		num, _ := v.(float64)
		ms := time.Duration(num) * time.Millisecond
		switch k {
		case "token":
			cfg.Token = v.(string)
		case "dataset":
			cfg.Dataset = v.(string)
		case "service":
			cfg.Service = v.(string)
		case "env":
			cfg.Env = v.(string)
		case "level":
			cfg.Level = v.(string)
		case "redact":
			if v == false {
				cfg.DisableRedaction = true
			} else {
				for _, key := range v.([]any) {
					cfg.RedactKeys = append(cfg.RedactKeys, key.(string))
				}
			}
		case "flush_interval_ms":
			cfg.FlushInterval = ms
		case "max_batch_events":
			cfg.MaxBatchEvents = int(num)
		case "max_queue":
			cfg.MaxQueue = int(num)
		case "retry_base_ms":
			cfg.RetryBase = ms
		case "close_timeout_ms":
			cfg.CloseTimeout = ms
		default:
			t.Fatalf("unknown config key %q", k)
		}
	}
	return lens.New(cfg)
}

type DemoError struct {
	msg   string
	cause error
}

func (e *DemoError) Error() string { return e.msg }
func (e *DemoError) Unwrap() error { return e.cause }

type throws struct{}

func (throws) MarshalJSON() ([]byte, error) { return nil, errors.New("no") }
func (throws) String() string               { panic("no") }

// build turns case data into Go values, for fields and for expectations.
func build(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = build(x[i])
		}
		return out
	case object:
		num := func(k string) int { n, _ := x[k].(float64); return int(n) }
		switch x["$type"] {
		case nil:
			out := object{}
			for k := range x {
				out[k] = build(x[k])
			}
			return out
		case "error":
			e := &DemoError{msg: x["message"].(string)}
			if c, ok := x["cause"]; ok {
				e.cause = build(c).(error)
			}
			return e
		case "circular":
			m := object{"id": x["id"]}
			m["self"] = m
			return m
		case "shared":
			shared := build(x["value"])
			return []any{shared, shared}
		case "nan":
			return math.NaN()
		case "inf":
			return math.Inf(1)
		case "-inf":
			return math.Inf(-1)
		case "date":
			at, _ := time.Parse(time.RFC3339Nano, x["value"].(string))
			return at.In(time.FixedZone("test", 3600))
		case "bytes":
			return make([]byte, num("size"))
		case "throws":
			return throws{}
		case "repeat":
			suffix, _ := x["suffix"].(string)
			return strings.Repeat(x["value"].(string), num("count")) + suffix
		case "list":
			out := make([]any, num("count"))
			for i := range out {
				out[i] = build(x["value"])
			}
			return out
		case "nest":
			leaf := x["leaf"]
			if leaf == nil {
				leaf = 1.0
			}
			for range num("depth") {
				leaf = object{"n": leaf}
			}
			return leaf
		}
		panic(fmt.Sprint("unknown $type ", x["$type"]))
	}
	return v
}

func compare(path string, want, got any) error {
	if w, ok := want.(object); ok {
		if m, ok := w["$match"]; ok {
			return match(path, m.(string), w, got)
		}
		g, ok := got.(object)
		if !ok {
			return fmt.Errorf("%s: want an object, got %.200v", path, got)
		}
		for k, v := range w {
			gv, ok := g[k]
			if m, _ := v.(object); !ok && m["$match"] == "stack" {
				continue
			}
			if !ok {
				return fmt.Errorf("%s.%s is missing", path, k)
			}
			if err := compare(path+"."+k, v, gv); err != nil {
				return err
			}
		}
		for k := range g {
			if _, ok := w[k]; !ok {
				return fmt.Errorf("%s.%s is not expected", path, k)
			}
		}
		return nil
	}
	if w, ok := want.([]any); ok {
		g, _ := got.([]any)
		if len(g) != len(w) {
			return fmt.Errorf("%s: want %d items, got %.200v", path, len(w), got)
		}
		for i := range w {
			if err := compare(fmt.Sprintf("%s[%d]", path, i), w[i], g[i]); err != nil {
				return err
			}
		}
		return nil
	}
	if !reflect.DeepEqual(want, got) {
		return fmt.Errorf("%s: want %.200v, got %.200v", path, want, got)
	}
	return nil
}

func match(path, kind string, m object, got any) error {
	s, _ := got.(string)
	ok := false
	switch kind {
	case "type_name":
		want := m["value"].(string)
		ok = s == want || (strings.HasSuffix(s, want) && strings.ContainsAny(s[len(s)-len(want)-1:len(s)-len(want)], `.:\/$`))
	case "stack":
		ok = s != ""
	case "time":
		want, _ := time.Parse(time.RFC3339Nano, m["value"].(string))
		at, err := time.Parse(time.RFC3339Nano, s)
		ok = err == nil && at.UnixMilli() == want.UnixMilli() && strings.HasSuffix(s, "Z")
	case "number":
		n, isNum := got.(float64)
		ok = isNum && n >= m["min"].(float64) && n <= m["max"].(float64)
	}
	if !ok {
		return fmt.Errorf("%s: %.200v does not match %v", path, got, m)
	}
	return nil
}

var idForm = regexp.MustCompile(`^[0-9A-Za-z_-]{16,64}$`)

func TestConformanceEvents(t *testing.T) {
	cases := loadCases(t)
	for _, c := range cases.Events {
		t.Run(c.Name, func(t *testing.T) {
			srv := newFakeServer(t, nil)
			root := newLogger(t, srv.URL, cases.Defaults, c.Config)
			defer root.Close()
			for _, call := range c.Calls {
				ctx := context.Background()
				for _, f := range call.Context {
					ctx = lens.ContextWith(ctx, build(f).(object))
				}
				log := root
				for _, f := range call.With {
					log = log.With(build(f).(object))
				}
				methods := map[string]func(context.Context, string, ...lens.Fields){
					"trace": log.Trace, "debug": log.Debug, "info": log.Info, "warn": log.Warn, "error": log.Error, "fatal": log.Fatal,
				}
				var fields []lens.Fields
				switch f := build(call.Fields).(type) {
				case error:
					fields = append(fields, lens.Err(f))
				case object:
					fields = append(fields, f)
				}
				methods[call.Level](ctx, call.Message, fields...)
			}
			_ = root.Flush(context.Background())
			events, _ := srv.delivered()
			if len(events) != len(c.Expect) {
				t.Fatalf("want %d events, got %d", len(c.Expect), len(events))
			}
			seen := map[any]bool{}
			for i, e := range events {
				if id, _ := e["_id"].(string); !idForm.MatchString(id) || seen[id] {
					t.Errorf("bad _id %q", id)
				}
				seen[e["_id"]] = true
				at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(e["_time"]))
				if err != nil || time.Since(at).Abs() > time.Minute {
					t.Errorf("bad _time %v", e["_time"])
				}
				delete(e, "_id")
				delete(e, "_time")
				if err := compare("event", build(c.Expect[i]), any(e)); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

func TestConformanceRedactionKeys(t *testing.T) {
	cases := loadCases(t)
	srv := newFakeServer(t, nil)
	log := newLogger(t, srv.URL, cases.Defaults)
	defer log.Close()
	fields, want := lens.Fields{}, object{"level": "info", "message": "keys", "service": "conformance", "env": "test"}
	for _, k := range cases.RedactionKeys.Redacted {
		fields[k], want[k] = 1, "[redacted]"
	}
	for _, k := range cases.RedactionKeys.Kept {
		fields[k], want[k] = 1, 1.0
	}
	log.Info(context.Background(), "keys", fields)
	_ = log.Flush(context.Background())
	events, _ := srv.delivered()
	delete(events[0], "_id")
	delete(events[0], "_time")
	if err := compare("event", want, any(events[0])); err != nil {
		t.Error(err)
	}
}

func TestConformanceTraceparent(t *testing.T) {
	for _, c := range loadCases(t).Traceparent {
		got, ok := lens.ParseTraceparent(c.Header)
		if ok == c.Invalid || (ok && got != lens.TraceContext{TraceID: c.TraceID, SpanID: c.SpanID, Sampled: c.Sampled}) {
			t.Errorf("%q: got %+v, %v", c.Header, got, ok)
		}
	}
}

func TestConformanceTransport(t *testing.T) {
	cases := loadCases(t)
	for _, c := range cases.Transport {
		t.Run(c.Name, func(t *testing.T) {
			stderr := captureStderr(t)
			srv := newFakeServer(t, c.Server)
			log := newLogger(t, srv.URL, cases.Defaults, c.Config)
			next := 0
			for _, step := range c.Steps {
				start := time.Now()
				if n, ok := step["log"].(float64); ok {
					for range int(n) {
						f := lens.Fields{"n": next}
						if size, ok := step["size"].(float64); ok {
							f["pad"] = strings.Repeat("a", int(size))
						}
						log.Info(context.Background(), "m", f)
						next++
					}
				}
				if step["flush"] == true {
					_ = log.Flush(context.Background())
				}
				if step["close"] == true {
					log.Close()
				}
				if n, ok := step["wait_delivered"].(float64); ok {
					for events, _ := srv.delivered(); len(events) < int(n) && time.Since(start) < 5*time.Second; events, _ = srv.delivered() {
						time.Sleep(5 * time.Millisecond)
					}
				}
				if limit, ok := step["within_ms"].(float64); ok && time.Since(start) > time.Duration(limit)*time.Millisecond {
					t.Errorf("step %v took %v", step, time.Since(start))
				}
			}
			log.Close()
			checkTransport(t, c, srv, stderr())
		})
	}
}

func checkTransport(t *testing.T, c transportCase, srv *fakeServer, stderr string) {
	requests := srv.snapshot()
	events, dropped := srv.delivered()
	for _, msg := range srv.invalid {
		t.Error("invalid request:", msg)
	}
	lost := 0
	for _, e := range dropped {
		lost += int(e["dropped"].(float64))
		if e["level"] != "warn" || e["service"] != "conformance" || e["env"] != "test" || !idForm.MatchString(fmt.Sprint(e["_id"])) || e["_time"] == nil {
			t.Errorf("bad lens.dropped event: %v", e)
		}
	}
	if want, _ := c.Expect["dropped"].(float64); lost != int(want) {
		t.Errorf("dropped: want %v, got %d", want, lost)
	}
	for key, v := range c.Expect {
		num, _ := v.(float64)
		n := int(num)
		switch key {
		case "requests":
			if len(requests) != n {
				t.Errorf("want %d requests, got %d", n, len(requests))
			}
		case "min_requests":
			if len(requests) < n {
				t.Errorf("want at least %d requests, got %d", n, len(requests))
			}
		case "delivered":
			from, to := int(v.([]any)[0].(float64)), int(v.([]any)[1].(float64))
			if len(events) != to-from {
				t.Errorf("want %d delivered events, got %d", to-from, len(events))
			}
			for i, e := range events {
				if e["n"] != float64(from+i) {
					t.Fatalf("event %d has n=%v", i, e["n"])
				}
			}
		case "dropped":
		case "max_batch_events", "max_batch_bytes":
			for _, r := range requests {
				if (key == "max_batch_events" && len(r.events) > n) || (key == "max_batch_bytes" && r.bytes > n) {
					t.Errorf("batch of %d events and %d bytes", len(r.events), r.bytes)
				}
			}
		case "same_ids":
			ids := func(r request) (out []any) {
				for _, e := range r.events {
					out = append(out, e["_id"])
				}
				return out
			}
			for _, r := range requests[1:] {
				if !reflect.DeepEqual(ids(r), ids(requests[0])) {
					t.Error("a retry changed the ids")
				}
			}
		case "min_gap_ms":
			if gap := requests[1].at.Sub(requests[0].at); gap < time.Duration(n)*time.Millisecond {
				t.Errorf("retried after %v", gap)
			}
		case "headers":
			for _, r := range requests {
				got := []string{r.method, r.path, r.header.Get("Authorization"), r.header.Get("Content-Type"), r.header.Get("Content-Encoding"), r.header.Get("User-Agent")}
				want := []string{"POST", "/v1/ingest/app", "Bearer lens_test_token", "application/x-ndjson", "gzip", "lens-go/" + lens.Version}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("want %q, got %q", want, got)
				}
			}
		case "warnings":
			if got := strings.Count("\n"+stderr, "\nlens:"); got != n {
				t.Errorf("want %d warnings, got %q", n, stderr)
			}
		default:
			t.Errorf("unknown expectation %q", key)
		}
	}
	if strings.Contains(stderr, "lens_test_token") {
		t.Error("the token was printed")
	}
}

// captureStderr redirects os.Stderr until the returned function is called.
func captureStderr(t *testing.T) func() string {
	old := os.Stderr
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = f
	t.Cleanup(func() { os.Stderr = old; f.Close() })
	return func() string {
		os.Stderr = old
		b, _ := os.ReadFile(f.Name())
		return string(b)
	}
}
