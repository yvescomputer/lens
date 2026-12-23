package ingest

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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

// OTLPLogs parses an ExportLogsServiceRequest.
func OTLPLogs(body []byte, protobuf bool, opt Options) (Result, error) {
	return export(body, protobuf, opt, []part{{1, "resourceLogs", "resource_logs"}, {2, "scopeLogs", "scope_logs"}, {2, "logRecords", "log_records"}}, logEvent)
}

// OTLPTraces parses an ExportTraceServiceRequest. Every span becomes one event with kind "span".
func OTLPTraces(body []byte, protobuf bool, opt Options) (Result, error) {
	return export(body, protobuf, opt, []part{{1, "resourceSpans", "resource_spans"}, {2, "scopeSpans", "scope_spans"}, {2, "spans", "spans"}}, spanEvent)
}

// part is a field that holds messages, by its number and its two JSON names.
type part struct {
	number       protowire.Number
	name, legacy string
}

// export walks resources, scopes and records and decodes one record at a time. Decoding the whole
// request first would let a few kilobytes of compressed empty records take gigabytes of memory.
func export[M any, P interface {
	*M
	proto.Message
}](body []byte, protobuf bool, opt Options, path []part, event func(P, Options) (core.Event, error)) (Result, error) {
	each, read := eachJSON, readJSON
	if protobuf {
		each, read = eachProto, proto.Unmarshal
	}
	var res Result
	i := 0
	err := each(body, path[0], func(group []byte) error {
		var rp resourcepb.Resource
		large := false
		err := each(group, part{1, "resource", ""}, func(raw []byte) error {
			if large = len(raw) > MaxEvent; large {
				return nil
			}
			return read(raw, &rp)
		})
		if err != nil {
			return err
		}
		service, resource := resourceAttrs(&rp)
		return each(group, path[1], func(group []byte) error {
			var scope commonpb.InstrumentationScope
			large := large
			err := each(group, part{1, "scope", ""}, func(raw []byte) error {
				if len(raw) > MaxEvent {
					large = true
					return nil
				}
				return read(raw, &scope)
			})
			if err != nil {
				return err
			}
			return each(group, path[2], func(raw []byte) error {
				if i == MaxEvents {
					return tooMany()
				}
				i++
				if large || len(raw) > MaxEvent {
					return res.add(i-1, core.Event{}, errTooBig)
				}
				rec := P(new(M))
				if err := read(raw, rec); err != nil {
					return err
				}
				e, err := event(rec, opt)
				if err == nil {
					var n int
					n, err = finish(&e, service, resource, scope.GetName())
					if res.Size += n; res.Size > MaxRaw {
						return core.Errorf(413, "body_too_large", "The events are larger than 50 MB once each of them has the attributes of its resource.", "Send smaller batches, or fewer resource attributes.")
					}
				}
				return res.add(i-1, e, err)
			})
		})
	})
	var known *core.Error
	if err != nil && !errors.As(err, &known) {
		format := "JSON"
		if protobuf {
			format = "protobuf"
		}
		return Result{}, core.Errorf(400, "invalid_otlp", "The body is not valid OTLP "+format+": "+err.Error(), "Send an ExportLogsServiceRequest to /v1/logs or an ExportTraceServiceRequest to /v1/traces.")
	}
	return res, err
}

func eachProto(msg []byte, p part, do func([]byte) error) error {
	for len(msg) > 0 {
		num, typ, n := protowire.ConsumeTag(msg)
		if n < 0 {
			return protowire.ParseError(n)
		}
		msg = msg[n:]
		if n = protowire.ConsumeFieldValue(num, typ, msg); n < 0 {
			return protowire.ParseError(n)
		}
		if num == p.number && typ == protowire.BytesType {
			v, _ := protowire.ConsumeBytes(msg)
			if err := do(v); err != nil {
				return err
			}
		}
		msg = msg[n:]
	}
	return nil
}

// eachJSON calls do for the message or the list of messages in a field of an object.
func eachJSON(msg []byte, p part, do func([]byte) error) error {
	d := json.NewDecoder(bytes.NewReader(msg))
	if t, err := d.Token(); err != nil {
		return err
	} else if t != json.Delim('{') {
		return fmt.Errorf("expected an object with %s", p.name)
	}
	var raw json.RawMessage
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return err
		}
		if err := d.Decode(&raw); err != nil {
			return err
		}
		if key != p.name && key != p.legacy || string(raw) == "null" {
			continue
		}
		if raw[0] != '[' {
			// Never repeated, and exporters write it before the long list, which is not worth reading for nothing.
			return do(raw)
		}
		list := json.NewDecoder(bytes.NewReader(raw))
		_, _ = list.Token()
		var item json.RawMessage
		for list.More() {
			if err := list.Decode(&item); err != nil {
				return err
			}
			if err := do(item); err != nil {
				return err
			}
		}
	}
	_, err := d.Token()
	return err
}

func readJSON(raw []byte, msg proto.Message) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var tree any
	if err := d.Decode(&tree); err != nil {
		return err
	}
	hexToBase64(tree)
	b, err := json.Marshal(tree)
	if err != nil {
		return err
	}
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(b, msg)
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

// finish adds what a record inherits from its resource and scope, then checks and returns the size.
func finish(e *core.Event, service string, resource map[string]any, scope string) (int, error) {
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
		return 0, fmt.Errorf("the attributes cannot be stored as JSON: %w", err)
	}
	if len(b) > MaxEvent {
		return len(b), errTooBig
	}
	return len(b) + len(e.Service) + len(e.Message), nil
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
