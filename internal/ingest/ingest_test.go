package ingest

import (
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/yvescomputer/lens/internal/core"
)

var (
	now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	opt = Options{Now: now, Retention: 30 * 24 * time.Hour}
)

func one(t *testing.T, body string) core.Event {
	t.Helper()
	res, err := JSON([]byte(body), opt)
	if err != nil || len(res.Events) != 1 || len(res.Failures) != 0 {
		t.Fatalf("JSON(%s) = %+v, %v", body, res, err)
	}
	return res.Events[0]
}

func TestTimeKeys(t *testing.T) {
	want := time.Date(2026, 12, 20, 11, 30, 0, 0, time.UTC)
	for _, v := range []string{
		`"2026-12-20T11:30:00Z"`, `"2026-12-20T12:30:00+01:00"`, `"2026-12-20 11:30:00"`,
		`1797766200`, `1797766200.0`, `1797766200000`, `1797766200000000`, `1797766200000000000`, `"1797766200000"`,
	} {
		for _, k := range timeKeys {
			e := one(t, fmt.Sprintf(`{%q:%s,"message":"x"}`, k, v))
			if !e.Time.Equal(want) || e.Attrs != nil {
				t.Errorf("%s=%s: time %s attrs %v", k, v, e.Time, e.Attrs)
			}
		}
	}
	if e := one(t, `{"time":1797766200.25}`); !e.Time.Equal(want.Add(250 * time.Millisecond)) {
		t.Errorf("fractional seconds: %s", e.Time)
	}
	for _, body := range []string{`{"message":"x"}`, `{"time":"2026-12-20T13:00:01Z"}`, `{"time":"soon"}`, `{"time":-4}`} {
		if e := one(t, body); !e.Time.Equal(now) {
			t.Errorf("%s: time %s, want now", body, e.Time)
		}
	}
	if e := one(t, `{"time":"soon"}`); e.Attrs["time"] != "soon" {
		t.Error("an unreadable time must stay in attrs")
	}
	if e := one(t, `{"time":"2026-12-20T12:59:00Z"}`); !e.Time.Equal(now.Add(59 * time.Minute)) {
		t.Errorf("a clock less than an hour ahead is kept: %s", e.Time)
	}
	res, err := JSON([]byte(`{"time":"2026-11-01T00:00:00Z"}`), opt)
	if err != nil || len(res.Failures) != 1 || !strings.Contains(res.Failures[0].Error, "retention of 30 days") {
		t.Errorf("too old: %+v %v", res, err)
	}
}

func TestLevels(t *testing.T) {
	for in, want := range map[string]string{
		`"WARNING"`: "warn", `"Critical"`: "fatal", `"panic"`: "fatal", `"emerg"`: "fatal", `"alert"`: "fatal", `"notice"`: "info",
		`10`: "trace", `20`: "debug", `30`: "info", `40`: "warn", `50`: "error", `60`: "fatal", `35`: "info", `"error"`: "error", `"30"`: "info",
	} {
		for _, k := range levelKeys {
			if e := one(t, fmt.Sprintf(`{%q:%s}`, k, in)); e.Level != want || e.Attrs != nil {
				t.Errorf("%s=%s: level %q attrs %v", k, in, e.Level, e.Attrs)
			}
		}
	}
	if e := one(t, `{"level":"purple"}`); e.Level != "" || e.Attrs["level"] != "purple" {
		t.Errorf("unknown level: %+v", e)
	}
}

func TestFieldMapping(t *testing.T) {
	e := one(t, `{"msg":"hi","message":"first","service.name":"web","logger":"app.db","traceId":"abc","span":{"id":"def"},
		"http":{"status":200,"ms":1.5},"big":9007199254740993,"list":[1,"a",null],"_id":"client-id-1"}`)
	want := core.Event{ID: "client-id-1", Time: now, Message: "first", Service: "web", TraceID: "abc", SpanID: "def", Attrs: map[string]any{
		"msg": "hi", "logger": "app.db", "http": map[string]any{"status": int64(200), "ms": 1.5}, "big": int64(9007199254740993), "list": []any{int64(1), "a", nil},
	}}
	if !reflect.DeepEqual(e, want) {
		t.Errorf("got  %+v\nwant %+v", e, want)
	}
	if e := one(t, `{"logger":"app.db"}`); e.Service != "app.db" || e.Attrs["logger"] != "app.db" {
		t.Errorf("logger is the last resort and stays: %+v", e)
	}
	if e := one(t, `{"service":{"name":"api","version":"2"},"body":{"a":1},"log":{"level":"warn"}}`); e.Service != "api" || e.Level != "warn" || e.Message != "" ||
		!reflect.DeepEqual(e.Attrs, map[string]any{"service": map[string]any{"version": "2"}, "body": map[string]any{"a": int64(1)}}) {
		t.Errorf("nested names: %+v", e)
	}
	if e := one(t, `{"_id":"no spaces allowed"}`); e.ID == "" || strings.Contains(e.ID, " ") || e.Attrs["_id"] == nil {
		t.Errorf("a bad _id is replaced: %+v", e)
	}
}

func TestLimitsPerEvent(t *testing.T) {
	e := one(t, `{"message":"`+strings.Repeat("é", MaxString)+`","nul":"a\u0000b"}`)
	if len(e.Message) > MaxString+64 || !strings.HasSuffix(e.Message, "[cut, 131072 bytes in total]") {
		t.Errorf("cut message ends with %q", e.Message[len(e.Message)-40:])
	}
	if e.Attrs["nul"] != "a\uFFFDb" {
		t.Errorf("NUL: %q", e.Attrs["nul"])
	}
	deep := one(t, strings.Repeat(`{"a":`, 30)+`1`+strings.Repeat(`}`, 30))
	depth, v := 1, any(deep.Attrs)
	for {
		m, ok := v.(map[string]any)
		if !ok {
			break
		}
		v, depth = m["a"], depth+1
	}
	if s, ok := v.(string); !ok || !json.Valid([]byte(s)) || depth != MaxDepth+1 {
		t.Errorf("depth %d, rest %v", depth, v)
	}
	res, err := JSON([]byte(`[{"a":"`+strings.Repeat("x", MaxEvent)+`"},{"b":1},7]`), opt)
	if err != nil || len(res.Events) != 1 || len(res.Failures) != 2 || res.Failures[0].Index != 0 || res.Failures[1].Index != 2 {
		t.Errorf("mixed batch: %d events, %+v, %v", len(res.Events), res.Failures, err)
	}
}

func TestBodyShapes(t *testing.T) {
	for body, want := range map[string][2]int{
		`{"a":1}`:                       {1, 0},
		"{\n \"a\": 1\n}":               {1, 0},
		`[]`:                            {0, 0},
		`[{"a":1},{"a":2}]`:             {2, 0},
		"{\"a\":1}\n\n{\"a\":2}\r\n":    {2, 0},
		"{\"a\":1}\n{broken\n{\"a\":2}": {2, 1},
		"{\"a\":1}\n[1]":                {1, 1},
	} {
		res, err := JSON([]byte(body), opt)
		if err != nil || len(res.Events) != want[0] || len(res.Failures) != want[1] {
			t.Errorf("%q: %+v %v", body, res, err)
		}
	}
	for body, code := range map[string]string{"": "empty_body", "  ": "empty_body", "hello": "invalid_json", `{"a":`: "invalid_json", `[{"a":1}`: "invalid_json",
		`[{"a":1}] x`: "invalid_json", `[{"a":1} {"b":1}]`: "invalid_json", "[" + strings.Repeat("{},", MaxEvents) + "{}]": "too_many_events"} {
		_, err := JSON([]byte(body), opt)
		var e *core.Error
		if !errors.As(err, &e) || e.Code != code {
			t.Errorf("%.30q: %v, want %s", body, err, code)
		}
	}
}

func FuzzJSON(f *testing.F) {
	f.Add([]byte(`[{"time":1e300,"level":-1,"trace":{"id":{}}}]`))
	f.Add([]byte("{\"a\":1}\n{"))
	f.Fuzz(func(t *testing.T, b []byte) {
		res, err := JSON(b, opt)
		if err != nil {
			return
		}
		for _, e := range res.Events {
			if _, err := json.Marshal(e); err != nil || e.ID == "" || e.Time.IsZero() {
				t.Fatalf("%q: %+v %v", b, e, err)
			}
		}
	})
}

func FuzzOTLP(f *testing.F) {
	f.Add(logsFixture(), true)
	f.Add([]byte(logsJSON), false)
	f.Fuzz(func(t *testing.T, b []byte, protobuf bool) {
		for _, parse := range []func([]byte, bool, Options) (Result, error){OTLPLogs, OTLPTraces} {
			res, _ := parse(b, protobuf, opt)
			for _, e := range res.Events {
				if _, err := json.Marshal(e); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}

func compressed(enc string, raw []byte) []byte {
	var b bytes.Buffer
	if enc == "gzip" {
		w := gzip.NewWriter(&b)
		_, _ = w.Write(raw)
		_ = w.Close()
	} else {
		w, _ := zstd.NewWriter(&b)
		_, _ = w.Write(raw)
		_ = w.Close()
	}
	return b.Bytes()
}

func TestCompression(t *testing.T) {
	read := func(enc string, body []byte) ([]byte, error) {
		r := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		if enc != "" {
			r.Header.Set("Content-Encoding", enc)
		}
		wire, err := ReadWire(httptest.NewRecorder(), r)
		if err != nil {
			return nil, err
		}
		return Decompress(r, wire, MaxRaw)
	}
	want := []byte(strings.Repeat(`{"a":1}`, 1000))
	for _, enc := range []string{"gzip", "zstd"} {
		if got, err := read(enc, compressed(enc, want)); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: %v", enc, err)
		}
		bomb := compressed(enc, make([]byte, MaxRaw+1))
		if len(bomb) > 1<<20 {
			t.Fatalf("the %s bomb should be small, is %d", enc, len(bomb))
		}
		if _, err := read(enc, bomb); status(err) != 413 {
			t.Errorf("%s bomb: %v", enc, err)
		}
		if got, err := read(enc, compressed(enc, make([]byte, MaxRaw))); err != nil || len(got) != MaxRaw {
			t.Errorf("%s at the limit: %d %v", enc, len(got), err)
		}
		if _, err := read(enc, []byte("plain text")); status(err) != 400 {
			t.Errorf("%s garbage: %v", enc, err)
		}
		if _, err := read(enc, make([]byte, MaxCompressed+1)); status(err) != 413 {
			t.Errorf("%s over the wire limit: %v", enc, err)
		}
	}
	if _, err := read("br", nil); status(err) != 415 {
		t.Errorf("br: %v", err)
	}
	if _, err := read("", make([]byte, MaxRaw+1)); status(err) != 413 {
		t.Errorf("raw over limit: %v", err)
	}
}

func status(err error) int {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

func str(s string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}}
}

func num(n int64) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: n}}
}

var (
	traceID, _ = hex.DecodeString("5b8efff798038103d269b633813fc60c")
	spanID, _  = hex.DecodeString("eee19b7ec3c1b174")
	resource   = &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{Key: "service.name", Value: str("shop")}, {Key: "host.name", Value: str("h1")}}}
)

func logsFixture() []byte {
	b, err := proto.Marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: resource, ScopeLogs: []*logspb.ScopeLogs{{
		Scope: &commonpb.InstrumentationScope{Name: "my.lib"},
		LogRecords: []*logspb.LogRecord{{
			TimeUnixNano: uint64(now.Add(-time.Minute).UnixNano()), SeverityNumber: 17, SeverityText: "Error", Body: str("payment failed"),
			Attributes: []*commonpb.KeyValue{{Key: "http.status", Value: num(502)}}, TraceId: traceID, SpanId: spanID,
		}},
	}}}}})
	if err != nil {
		panic(err)
	}
	return b
}

const logsJSON = `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}},{"key":"host.name","value":{"stringValue":"h1"}}]},
"scopeLogs":[{"scope":{"name":"my.lib"},"logRecords":[{"timeUnixNano":"1797767940000000000","severityNumber":17,"severityText":"Error","unknownField":1,
"body":{"stringValue":"payment failed"},"attributes":[{"key":"http.status","value":{"intValue":"502"}}],
"traceId":"5B8EFFF798038103D269B633813FC60C","spanId":"EEE19B7EC3C1B174"}]}]}]}`

func TestOTLPLogs(t *testing.T) {
	want := core.Event{Time: now.Add(-time.Minute), Level: "error", Service: "shop", Message: "payment failed", TraceID: hex.EncodeToString(traceID), SpanID: hex.EncodeToString(spanID),
		Attrs: map[string]any{"http.status": int64(502), "resource.host.name": "h1", "scope.name": "my.lib"}}
	for name, c := range map[string]struct {
		body     []byte
		protobuf bool
	}{"protobuf": {logsFixture(), true}, "json": {[]byte(logsJSON), false}} {
		res, err := OTLPLogs(c.body, c.protobuf, opt)
		if err != nil || len(res.Events) != 1 {
			t.Fatalf("%s: %+v %v", name, res, err)
		}
		got := res.Events[0]
		got.ID = ""
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\ngot  %+v\nwant %+v", name, got, want)
		}
	}
	res, err := OTLPLogs([]byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"observedTimeUnixNano":"1797767940000000000","body":{"kvlistValue":{"values":[{"key":"msg","value":{"stringValue":"structured"}},{"key":"n","value":{"doubleValue":"NaN"}}]}}},{"timeUnixNano":"1"}]}]}]}`), false, opt)
	if err != nil || len(res.Events) != 1 || len(res.Failures) != 1 || res.Failures[0].Index != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if e := res.Events[0]; e.Message != "structured" || !e.Time.Equal(now.Add(-time.Minute)) || !reflect.DeepEqual(e.Attrs["body"], map[string]any{"msg": "structured", "n": "NaN"}) {
		t.Errorf("structured body: %+v", e)
	}
	for _, protobuf := range []bool{true, false} {
		if _, err := OTLPLogs([]byte("\xff\xff nope"), protobuf, opt); status(err) != 400 {
			t.Errorf("garbage protobuf=%v: %v", protobuf, err)
		}
	}
}

func TestOTLPTraces(t *testing.T) {
	start := now.Add(-time.Minute)
	b, err := proto.Marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{Resource: resource, ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
		TraceId: traceID, SpanId: spanID, ParentSpanId: []byte{1, 2, 3, 4, 5, 6, 7, 8}, Name: "GET /cart", Kind: tracepb.Span_SPAN_KIND_SERVER,
		StartTimeUnixNano: uint64(start.UnixNano()), EndTimeUnixNano: uint64(start.Add(1500 * time.Microsecond).UnixNano()),
		Status: &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: "timeout"},
		Events: []*tracepb.Span_Event{{Name: "exception", TimeUnixNano: uint64(start.UnixNano()), Attributes: []*commonpb.KeyValue{{Key: "exception.type", Value: str("IOError")}}}},
	}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := OTLPTraces(b, true, opt)
	if err != nil || len(res.Events) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	e := res.Events[0]
	want := map[string]any{"kind": "span", "name": "GET /cart", "duration_ms": 1.5, "parent_span_id": "0102030405060708", "status": "error", "status_message": "timeout",
		"span_kind": "server", "resource.host.name": "h1",
		"events": []any{map[string]any{"name": "exception", "time": "2026-12-20T11:59:00Z", "attributes": map[string]any{"exception.type": "IOError"}}}}
	if !reflect.DeepEqual(e.Attrs, want) || e.Level != "error" || e.Service != "shop" || e.Message != "GET /cart" || !e.Time.Equal(start) || e.TraceID == "" || e.SpanID == "" {
		t.Errorf("got %+v", e)
	}
}

func TestOTLPResponses(t *testing.T) {
	w := httptest.NewRecorder()
	WriteOTLP(w, false, "rejectedLogRecords", []Failure{{3, "too old"}})
	if got := w.Body.String(); got != `{"partialSuccess":{"errorMessage":"record 3: too old","rejectedLogRecords":"1"}}` {
		t.Error(got)
	}
	w = httptest.NewRecorder()
	WriteOTLP(w, false, "rejectedLogRecords", nil)
	if w.Body.String() != "{}" {
		t.Error(w.Body.String())
	}
	w = httptest.NewRecorder()
	WriteOTLP(w, true, "", []Failure{{3, "too old"}})
	_, _, n := protowire.ConsumeTag(w.Body.Bytes())
	partial, _ := protowire.ConsumeBytes(w.Body.Bytes()[n:])
	_, _, n = protowire.ConsumeTag(partial)
	if count, _ := protowire.ConsumeVarint(partial[n:]); count != 1 || !strings.Contains(string(partial), "record 3: too old") || w.Header().Get("Content-Type") != "application/x-protobuf" {
		t.Errorf("%x", w.Body.Bytes())
	}
	w = httptest.NewRecorder()
	WriteOTLPError(w, false, core.Errorf(401, "unauthorized", "No token.", "Send one."))
	if w.Code != 401 || w.Body.String() != `{"code":16,"message":"No token. Send one."}` {
		t.Error(w.Code, w.Body.String())
	}
}

// TestLongNestedNames sends events that would be stored at many times their size, because every
// value carries its whole path.
func TestLongNestedNames(t *testing.T) {
	event := func(name string, values int) string {
		var b strings.Builder
		b.WriteString(`{"message":"m","` + name + `":{"` + name + `":{"v":0`)
		for i := range values {
			fmt.Fprintf(&b, `,"%x":1`, i)
		}
		return b.String() + "}}}"
	}
	res, err := JSON([]byte(event(strings.Repeat("n", 250), 5000)+"\n"+event("kubernetes_labels", 5000)), Options{Now: time.Now()})
	if err != nil || len(res.Events) != 1 || len(res.Failures) != 1 || res.Failures[0].Index != 0 {
		t.Fatal(len(res.Events), res.Failures, err)
	}
}
