package ingest

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"mime"
	"net/http"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/yvescomputer/lens/internal/core"
)

// IsProtobuf reports whether the request speaks OTLP protobuf. The response uses the same format.
func IsProtobuf(r *http.Request) bool {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return mt == "application/x-protobuf" || mt == "application/protobuf"
}

// OTLPLogs parses an ExportLogsServiceRequest. LogsData has the same wire format and needs no gRPC code.
func OTLPLogs(body []byte, protobuf bool, opt Options) (Result, error) {
	var req logspb.LogsData
	if err := decodeOTLP(body, protobuf, &req); err != nil {
		return Result{}, err
	}
	var res Result
	i := 0
	for _, rl := range req.ResourceLogs {
		service, resource := resourceAttrs(rl.Resource)
		for _, sl := range rl.ScopeLogs {
			for _, rec := range sl.LogRecords {
				if i == MaxEvents {
					return res, tooMany()
				}
				if rec != nil {
					e, err := logEvent(rec, opt)
					if err == nil {
						err = finish(&e, service, resource, sl.GetScope().GetName())
					}
					res.add(i, e, err)
				}
				i++
			}
		}
	}
	return res, nil
}

// OTLPTraces parses an ExportTraceServiceRequest. Every span becomes one event with kind "span".
func OTLPTraces(body []byte, protobuf bool, opt Options) (Result, error) {
	var req tracepb.TracesData
	if err := decodeOTLP(body, protobuf, &req); err != nil {
		return Result{}, err
	}
	var res Result
	i := 0
	for _, rs := range req.ResourceSpans {
		service, resource := resourceAttrs(rs.Resource)
		for _, ss := range rs.ScopeSpans {
			for _, span := range ss.Spans {
				if i == MaxEvents {
					return res, tooMany()
				}
				if span != nil {
					e, err := spanEvent(span, opt)
					if err == nil {
						err = finish(&e, service, resource, ss.GetScope().GetName())
					}
					res.add(i, e, err)
				}
				i++
			}
		}
	}
	return res, nil
}

func logEvent(rec *logspb.LogRecord, opt Options) (core.Event, error) {
	m := attrMap(rec.Attributes)
	// The record's own fields win over attributes with the same name.
	ns := rec.TimeUnixNano
	if ns == 0 {
		ns = rec.ObservedTimeUnixNano
	}
	if ns != 0 {
		m["_time"] = int64(min(ns, math.MaxInt64))
	}
	if n := int(rec.SeverityNumber); n >= 1 && n <= 24 {
		m["level"] = []string{"trace", "debug", "info", "warn", "error", "fatal"}[(n-1)/4]
	} else if rec.SeverityText != "" {
		m["level"] = rec.SeverityText
	}
	switch body := anyValue(rec.Body).(type) {
	case nil:
	case string:
		m["message"] = body
	case map[string]any:
		m["body"] = body
		for _, k := range messageKeys {
			if s, ok := body[k].(string); ok && m["message"] == nil {
				m["message"] = s
			}
		}
	default:
		m["message"] = asText(body)
	}
	if rec.EventName != "" {
		m["event_name"] = rec.EventName
	}
	setIDs(m, rec.TraceId, rec.SpanId)
	return normalise(m, opt)
}

func spanEvent(s *tracepb.Span, opt Options) (core.Event, error) {
	m := attrMap(s.Attributes)
	m["kind"] = "span"
	m["name"] = s.Name
	m["message"] = s.Name
	if s.StartTimeUnixNano != 0 {
		m["_time"] = int64(min(s.StartTimeUnixNano, math.MaxInt64))
	}
	if s.EndTimeUnixNano >= s.StartTimeUnixNano {
		m["duration_ms"] = float64(s.EndTimeUnixNano-s.StartTimeUnixNano) / 1e6
	}
	if len(s.ParentSpanId) > 0 {
		m["parent_span_id"] = hex.EncodeToString(s.ParentSpanId)
	}
	if s.Kind != tracepb.Span_SPAN_KIND_UNSPECIFIED {
		m["span_kind"] = strings.ToLower(strings.TrimPrefix(s.Kind.String(), "SPAN_KIND_"))
	}
	m["level"] = "info"
	switch s.GetStatus().GetCode() {
	case tracepb.Status_STATUS_CODE_OK:
		m["status"] = "ok"
	case tracepb.Status_STATUS_CODE_ERROR:
		m["status"] = "error"
		m["level"] = "error"
	default:
		m["status"] = "unset"
	}
	if msg := s.GetStatus().GetMessage(); msg != "" {
		m["status_message"] = msg
	}
	if len(s.Events) > 0 {
		events := make([]any, len(s.Events))
		for i, ev := range s.Events {
			events[i] = map[string]any{
				"name":       ev.GetName(),
				"time":       time.Unix(0, int64(ev.GetTimeUnixNano())).UTC().Format(time.RFC3339Nano),
				"attributes": attrMap(ev.GetAttributes()),
			}
		}
		m["events"] = events
	}
	if len(s.Links) > 0 {
		links := make([]any, len(s.Links))
		for i, l := range s.Links {
			links[i] = map[string]any{"trace_id": hex.EncodeToString(l.GetTraceId()), "span_id": hex.EncodeToString(l.GetSpanId())}
		}
		m["links"] = links
	}
	setIDs(m, s.TraceId, s.SpanId)
	return normalise(m, opt)
}

// finish adds what a record inherits from its resource and scope, then checks the size.
func finish(e *core.Event, service string, resource map[string]any, scope string) error {
	if e.Attrs == nil {
		e.Attrs = make(map[string]any, len(resource)+1)
	}
	for k, v := range resource {
		e.Attrs[k] = v
	}
	if service != "" {
		e.Service = service
	}
	if scope != "" {
		e.Attrs["scope.name"] = cut(scope)
	}
	b, err := json.Marshal(e.Attrs)
	if err != nil {
		return fmt.Errorf("the attributes cannot be stored as JSON: %w", err)
	}
	if len(b) > MaxEvent {
		return errTooBig
	}
	return nil
}

func setIDs(m map[string]any, trace, span []byte) {
	if len(trace) > 0 {
		m["trace_id"] = hex.EncodeToString(trace)
	}
	if len(span) > 0 {
		m["span_id"] = hex.EncodeToString(span)
	}
}

func resourceAttrs(r *resourcepb.Resource) (service string, attrs map[string]any) {
	attrs = map[string]any{}
	for k, v := range attrMap(r.GetAttributes()) {
		if s, ok := v.(string); ok && k == "service.name" {
			service = cut(s)
			continue
		}
		attrs["resource."+k] = clean(v, 1)
	}
	return service, attrs
}

func attrMap(kvs []*commonpb.KeyValue) map[string]any {
	m := make(map[string]any, len(kvs)+8)
	for _, kv := range kvs {
		if v := anyValue(kv.GetValue()); v != nil {
			m[kv.GetKey()] = v
		}
	}
	return m
}

func anyValue(v *commonpb.AnyValue) any {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return x.StringValue
	case *commonpb.AnyValue_BoolValue:
		return x.BoolValue
	case *commonpb.AnyValue_IntValue:
		return x.IntValue
	case *commonpb.AnyValue_DoubleValue:
		if math.IsNaN(x.DoubleValue) || math.IsInf(x.DoubleValue, 0) {
			return fmt.Sprint(x.DoubleValue) // JSON has no NaN or infinity
		}
		return x.DoubleValue
	case *commonpb.AnyValue_BytesValue:
		return base64.StdEncoding.EncodeToString(x.BytesValue)
	case *commonpb.AnyValue_ArrayValue:
		list := make([]any, len(x.ArrayValue.GetValues()))
		for i, e := range x.ArrayValue.GetValues() {
			list[i] = anyValue(e)
		}
		return list
	case *commonpb.AnyValue_KvlistValue:
		return attrMap(x.KvlistValue.GetValues())
	}
	return nil
}

func decodeOTLP(body []byte, protobuf bool, msg proto.Message) error {
	if protobuf {
		if err := proto.Unmarshal(body, msg); err != nil {
			return core.Errorf(400, "invalid_otlp", "The body is not a valid OTLP protobuf message.", "Send an ExportLogsServiceRequest to /v1/logs or an ExportTraceServiceRequest to /v1/traces.")
		}
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var tree any
	err := d.Decode(&tree)
	if err == nil {
		hexToBase64(tree)
		body, err = json.Marshal(tree)
	}
	if err == nil {
		err = protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(body, msg)
	}
	if err != nil {
		return core.Errorf(400, "invalid_otlp", "The body is not valid OTLP JSON: "+err.Error(), "Send an ExportLogsServiceRequest to /v1/logs or an ExportTraceServiceRequest to /v1/traces.")
	}
	return nil
}

// hexToBase64 rewrites ids in place: OTLP JSON uses hex, while protojson expects base64 for bytes.
// Attribute names cannot collide because OTLP carries them as values of "key".
func hexToBase64(v any) {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			hexToBase64(e)
		}
	case map[string]any:
		for k, e := range x {
			s, isString := e.(string)
			if !isString {
				hexToBase64(e)
				continue
			}
			switch k {
			case "traceId", "spanId", "parentSpanId", "trace_id", "span_id", "parent_span_id":
				if b, err := hex.DecodeString(s); err == nil {
					x[k] = base64.StdEncoding.EncodeToString(b)
				}
			}
		}
	}
}

// WriteOTLP sends an Export*ServiceResponse. rejectedField is rejectedLogRecords or rejectedSpans.
func WriteOTLP(w http.ResponseWriter, protobuf bool, rejectedField string, failures []Failure) {
	msg := ""
	if len(failures) > 0 {
		msg = fmt.Sprintf("record %d: %s", failures[0].Index, failures[0].Error)
	}
	if !protobuf {
		out := map[string]any{}
		if len(failures) > 0 {
			out["partialSuccess"] = map[string]any{rejectedField: fmt.Sprint(len(failures)), "errorMessage": msg}
		}
		writeBody(w, 200, "application/json", mustJSON(out))
		return
	}
	var out []byte
	if len(failures) > 0 {
		var partial []byte
		partial = protowire.AppendTag(partial, 1, protowire.VarintType)
		partial = protowire.AppendVarint(partial, uint64(len(failures)))
		partial = protowire.AppendTag(partial, 2, protowire.BytesType)
		partial = protowire.AppendString(partial, msg)
		out = protowire.AppendTag(out, 1, protowire.BytesType)
		out = protowire.AppendBytes(out, partial)
	}
	writeBody(w, 200, "application/x-protobuf", out)
}

// WriteOTLPError sends a google.rpc.Status, which is what OTLP exporters read on failure.
func WriteOTLPError(w http.ResponseWriter, protobuf bool, e *core.Error) {
	msg := e.Message
	if e.Hint != "" {
		msg += " " + e.Hint
	}
	code := map[int]int{400: 3, 401: 16, 403: 7, 404: 5, 413: 8, 429: 8, 503: 14, 507: 14}[e.Status]
	if code == 0 {
		code = 13
	}
	if !protobuf {
		writeBody(w, e.Status, "application/json", mustJSON(map[string]any{"code": code, "message": msg}))
		return
	}
	var out []byte
	out = protowire.AppendTag(out, 1, protowire.VarintType)
	out = protowire.AppendVarint(out, uint64(code))
	out = protowire.AppendTag(out, 2, protowire.BytesType)
	out = protowire.AppendString(out, msg)
	writeBody(w, e.Status, "application/x-protobuf", out)
}

func writeBody(w http.ResponseWriter, status int, contentType string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
