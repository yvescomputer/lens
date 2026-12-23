package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yvescomputer/lens/internal/core"
)

// Options carry what normalisation needs to know about the dataset.
type Options struct {
	Now       time.Time
	Retention time.Duration // events older than this are rejected; 0 = keep all
}

type Failure struct {
	Index int    `json:"index"`
	Error string `json:"error"`
}

type Result struct {
	Events   []core.Event
	Failures []Failure
	Size     int // bytes of OTLP records with the attributes of their resource
	nested   int // objects and lists in Events
}

func (r *Result) add(i int, e core.Event, err error) error {
	if stored, sent := spread(e.Attrs, 0); err == nil && stored > 8*sent+4<<10 {
		err = errSpread
	}
	if err != nil {
		r.Failures = append(r.Failures, Failure{i, err.Error()})
		return nil
	}
	r.Events = append(r.Events, e)
	if r.nested += nested(e.Attrs); r.nested > MaxNested {
		return core.Errorf(413, "body_too_large", "The events have more than 2 million objects and lists in them.", "Split the batch.")
	}
	return nil
}

// nested counts objects and lists. Each takes up to 400 bytes of memory for 3 bytes of JSON.
func nested(v any) int {
	n := 0
	switch v := v.(type) {
	case map[string]any:
		n++
		for _, x := range v {
			n += nested(x)
		}
	case []any:
		n++
		for _, x := range v {
			n += nested(x)
		}
	}
	return n
}

// spread compares the size of attributes as they are stored, where every value has its whole
// path, with their size as sent. Long outer names could make one event 50 times larger.
func spread(m map[string]any, prefix int) (stored, sent int) {
	for k, v := range m {
		path := min(prefix+len(k)+1, 512) // the engine cuts longer paths
		sent += len(k)
		switch v := v.(type) {
		case map[string]any:
			a, b := spread(v, path)
			stored, sent = stored+a, sent+b
		case string:
			stored, sent = stored+path+len(v), sent+len(v)
		default:
			stored, sent = stored+path+4, sent+4
		}
	}
	return stored, sent
}

var (
	timeKeys    = []string{"_time", "timestamp", "time", "ts", "@timestamp"}
	levelKeys   = []string{"level", "severity", "severityText", "lvl", "log.level"}
	messageKeys = []string{"message", "msg", "body", "event"}
	serviceKeys = []string{"service", "service.name", "service_name"}
	traceKeys   = []string{"trace_id", "traceId", "trace.id"}
	spanKeys    = []string{"span_id", "spanId", "span.id"}
)

var levels = map[string]string{
	"trace": "trace", "verbose": "trace", "finest": "trace", "finer": "trace", "silly": "trace",
	"debug": "debug", "dbg": "debug", "fine": "debug",
	"info": "info", "information": "info", "informational": "info", "notice": "info",
	"warn": "warn", "warning": "warn",
	"error": "error", "err": "error", "severe": "error",
	"fatal": "fatal", "critical": "fatal", "crit": "fatal", "panic": "fatal", "emerg": "fatal", "emergency": "fatal", "alert": "fatal",
}

// normalise promotes known keys to core fields and leaves the rest in Attrs. m is consumed.
func normalise(m map[string]any, opt Options) (core.Event, error) {
	var e core.Event
	for k, v := range m {
		m[k] = clean(v, 1)
	}
	if !takeFirst(m, timeKeys, func(v any) bool {
		t, ok := parseTime(v)
		e.Time = t
		return ok
	}) || e.Time.After(opt.Now.Add(time.Hour)) {
		e.Time = opt.Now
	}
	if opt.Retention > 0 && e.Time.Before(opt.Now.Add(-opt.Retention)) {
		return e, fmt.Errorf("the event time %s is older than the dataset's retention of %d days", e.Time.Format(time.RFC3339), int(opt.Retention.Hours()/24))
	}
	takeFirst(m, levelKeys, func(v any) bool {
		e.Level = parseLevel(v)
		return e.Level != ""
	})
	takeFirst(m, messageKeys, func(v any) bool { return scalar(v, &e.Message) })
	if !takeFirst(m, serviceKeys, func(v any) bool { return scalar(v, &e.Service) }) {
		if s, ok := m["logger"].(string); ok {
			e.Service = s
		}
	}
	takeFirst(m, traceKeys, func(v any) bool { return scalar(v, &e.TraceID) })
	takeFirst(m, spanKeys, func(v any) bool { return scalar(v, &e.SpanID) })
	if id, ok := m["_id"].(string); ok && validID(id) {
		e.ID = id
		delete(m, "_id")
	} else {
		e.ID = core.NewIDAt("", e.Time)
	}
	if len(m) > 0 {
		e.Attrs = m
	}
	return e, nil
}

// takeFirst offers the value of each key in order and removes the first one that use accepts.
// A dotted key matches both {"a.b":1} and {"a":{"b":1}}.
func takeFirst(m map[string]any, keys []string, use func(any) bool) bool {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil && use(v) {
			delete(m, k)
			return true
		}
		outer, inner, dotted := strings.Cut(k, ".")
		if !dotted {
			continue
		}
		if sub, ok := m[outer].(map[string]any); ok && sub[inner] != nil && use(sub[inner]) {
			delete(sub, inner)
			if len(sub) == 0 {
				delete(m, outer)
			}
			return true
		}
	}
	return false
}

func scalar(v any, dst *string) bool {
	switch x := v.(type) {
	case string:
		*dst = x
		return x != ""
	case bool, int64, float64:
		*dst = fmt.Sprint(x)
		return true
	}
	return false
}

func validID(s string) bool {
	if len(s) < 8 || len(s) > 64 {
		return false
	}
	for _, c := range []byte(s) {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func parseLevel(v any) string {
	switch x := v.(type) {
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		if l := levels[s]; l != "" {
			return l
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return parseLevel(n)
		}
	case float64:
		return parseLevel(int64(x))
	case int64: // pino and bunyan
		if x >= 10 && x < 70 {
			return []string{"trace", "debug", "info", "warn", "error", "fatal"}[x/10-1]
		}
	}
	return ""
}

func parseTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case string:
		x = strings.TrimSpace(x)
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999"} {
			if t, err := time.Parse(layout, x); err == nil && t.Year() >= 1970 && t.Year() < 2262 {
				return t.UTC(), true
			}
		}
		if n, err := strconv.ParseInt(x, 10, 64); err == nil {
			return epoch(n)
		}
		if f, err := strconv.ParseFloat(x, 64); err == nil {
			return parseTime(f)
		}
	case int64:
		return epoch(x)
	case float64:
		if x == math.Trunc(x) && x < math.MaxInt64 {
			return epoch(int64(x))
		}
		if x > 0 && x < 1e11 { // seconds with a fraction
			sec, frac := math.Modf(x)
			return time.Unix(int64(sec), int64(math.Round(frac*1e6))*1e3).UTC(), true
		}
		if x > 0 && x < 1e14 { // milliseconds with a fraction, as performance.now() gives
			return time.UnixMicro(int64(x * 1e3)).UTC(), true
		}
	}
	return time.Time{}, false
}

func epoch(n int64) (time.Time, bool) {
	switch {
	case n <= 0:
		return time.Time{}, false
	case n < 1e11:
		return time.Unix(n, 0).UTC(), true
	case n < 1e14:
		return time.UnixMilli(n).UTC(), true
	case n < 1e17:
		return time.UnixMicro(n).UTC(), true
	default:
		return time.Unix(0, n).UTC(), true
	}
}

// clean converts JSON numbers to int64 or float64, cuts long strings and flattens what is nested too deeply.
func clean(v any, depth int) any {
	switch x := v.(type) {
	case string:
		return cut(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	case map[string]any:
		if depth >= MaxDepth {
			return asText(x)
		}
		for k, e := range x {
			x[k] = clean(e, depth+1)
		}
	case []any:
		if depth >= MaxDepth {
			return asText(x)
		}
		for i, e := range x {
			x[i] = clean(e, depth+1)
		}
	}
	return v
}

func asText(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return ""
	}
	return cut(strings.TrimSpace(b.String()))
}

func cut(s string) string {
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "\uFFFD")
	}
	if len(s) <= MaxString {
		return s
	}
	n := MaxString
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + fmt.Sprintf(" [cut, %d bytes in total]", len(s))
}

var (
	errNotObject = errors.New("not a JSON object")
	errTooBig    = errors.New("the event is larger than 1 MB")
	errSpread    = errors.New("the event has too many values under long nested names; shorten the outer names or nest less")
)

func decodeEvent(raw []byte, opt Options) (core.Event, error) {
	if len(raw) > MaxEvent {
		return core.Event{}, errTooBig
	}
	if len(raw) == 0 || raw[0] != '{' {
		return core.Event{}, errNotObject
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var m map[string]any
	if err := d.Decode(&m); err != nil {
		return core.Event{}, fmt.Errorf("invalid JSON: %w", err)
	}
	return normalise(m, opt)
}
