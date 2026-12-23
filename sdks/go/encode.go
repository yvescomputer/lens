package lens

import (
	"bytes"
	"crypto/rand"
	"encoding"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxString     = 65536
	cutString     = 65000
	maxDepth      = 10
	maxCauses     = 5
	maxEventBytes = 1_000_000
	maxValues     = 50_000 // so that a huge object graph cannot block the app
	timeFormat    = "2006-01-02T15:04:05.000000Z"
)

// event is an encoded event in two parts, so the console can print the fields alone.
type event struct {
	at             time.Time
	level, message string
	head, fields   []byte // comma-separated members without braces
}

func (e event) json() []byte {
	out := make([]byte, 0, len(e.head)+len(e.fields)+3)
	out = append(append(out, '{'), e.head...)
	if len(e.fields) > 0 {
		out = append(append(out, ','), e.fields...)
	}
	return append(out, '}')
}

func (e event) print() {
	line := e.at.Format("15:04:05.000") + " " + fmt.Sprintf("%-5s", strings.ToUpper(e.level)) + " " + e.message
	if len(e.fields) > 0 {
		line += " {" + string(e.fields) + "}"
	}
	fmt.Fprintln(os.Stderr, line)
}

func (c *core) encode(at time.Time, level, message string, fields Fields) event {
	at = at.UTC()
	ev := event{at: at, level: level, message: message}
	h := append(ev.head, `"_id":"`...)
	h = append(append(h, newID(at)...), `","_time":"`...)
	h = append(at.AppendFormat(h, timeFormat), `","level":"`...)
	h = append(append(h, level...), `","message":`...)
	ev.head = appendString(h, message)

	w := walk{encoder: &c.enc, open: map[ref]bool{}}
	for _, k := range sortedKeys(fields) {
		name := k
		switch k {
		case "_id", "_time", "level", "message":
			name = "field_" + k
		}
		ev.fields = w.member(ev.fields, name, reflect.ValueOf(fields[k]), 1)
	}
	if size := len(ev.head) + len(ev.fields) + 3; size > maxEventBytes {
		ev.fields = nil
		for _, k := range []string{"service", "env", "trace_id", "span_id"} {
			if s, ok := fields[k].(string); ok {
				ev.fields = w.member(ev.fields, k, reflect.ValueOf(s), 1)
			}
		}
		ev.fields = w.member(ev.fields, "lens_truncated", reflect.ValueOf(true), 1)
		ev.fields = w.member(ev.fields, "lens_bytes", reflect.ValueOf(size), 1)
	}
	return ev
}

// newID returns 32 hex characters: milliseconds since the epoch, then 80 random bits.
func newID(at time.Time) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(at.UnixMilli())<<16)
	_, _ = rand.Read(b[6:])
	return hex.EncodeToString(b[:])
}

type encoder struct{ redact *redactor }

// ref identifies a map, slice or pointer that is being written.
type ref struct {
	p   uintptr
	n   int
	typ reflect.Type
}

type walk struct {
	*encoder
	open   map[ref]bool
	values int // written inside of containers
}

var tooBig = reflect.ValueOf("[too big]")

// next counts a value of a container. When it reports false, tooBig takes the value's place and the container ends.
func (w *walk) next() bool {
	w.values++
	return w.values <= maxValues
}

// member appends "name":value, with a comma when buf is not empty and does not end in '{'.
// depth is the depth of the object that holds the member.
func (w *walk) member(buf []byte, name string, v reflect.Value, depth int) []byte {
	if len(buf) > 0 && buf[len(buf)-1] != '{' {
		buf = append(buf, ',')
	}
	buf = append(appendString(buf, name), ':')
	verdict := w.redact.check(name)
	if verdict == redact {
		return append(buf, redacted...)
	}
	start := len(buf)
	buf = w.value(buf, v, depth)
	if verdict == counter && !counterAllows(buf[start:]) {
		buf = append(buf[:start], redacted...)
	}
	return buf
}

// value appends v as JSON. A panic in a user's method costs only that value.
func (w *walk) value(buf []byte, v reflect.Value, depth int) (out []byte) {
	start := len(buf)
	defer func() {
		if recover() != nil {
			out = append(buf[:start], `"[unserializable]"`...)
		}
	}()
	for v.IsValid() && v.Kind() == reflect.Interface {
		v = v.Elem()
	}
	if !v.IsValid() {
		return append(buf, "null"...)
	}
	if k := v.Kind(); (k == reflect.Pointer || k == reflect.Map) && v.IsNil() {
		return append(buf, "null"...)
	}
	if v.CanInterface() {
		if v.CanAddr() && v.Kind() != reflect.Pointer {
			// Like encoding/json: methods on the pointer count for fields of a struct behind a pointer.
			switch v.Addr().Interface().(type) {
			case json.Marshaler, encoding.TextMarshaler:
				v = v.Addr()
			}
		}
		if out, ok := w.known(buf, v, depth); ok {
			return out
		}
	}
	switch v.Kind() {
	case reflect.String:
		return appendString(buf, v.String())
	case reflect.Bool:
		return strconv.AppendBool(buf, v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.AppendInt(buf, v.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return strconv.AppendUint(buf, v.Uint(), 10)
	case reflect.Float32, reflect.Float64:
		return appendFloat(buf, v.Float(), v.Type().Bits())
	case reflect.Complex64, reflect.Complex128:
		return appendString(buf, fmt.Sprint(v.Complex()))
	case reflect.Pointer:
		return w.guarded(buf, ref{v.Pointer(), 0, v.Type()}, func() []byte { return w.value(buf, v.Elem(), depth) })
	case reflect.Map:
		return w.container(buf, ref{v.Pointer(), 0, v.Type()}, depth, func() []byte { return w.mapValue(buf, v, depth+1) })
	case reflect.Slice:
		if v.IsNil() {
			return append(buf, "null"...)
		}
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return fmt.Appendf(buf, `"[%d bytes]"`, v.Len())
		}
		return w.container(buf, ref{v.Pointer(), v.Len(), v.Type()}, depth, func() []byte { return w.list(buf, v, depth+1) })
	case reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return fmt.Appendf(buf, `"[%d bytes]"`, v.Len())
		}
		return w.container(buf, ref{}, depth, func() []byte { return w.list(buf, v, depth+1) })
	case reflect.Struct:
		return w.container(buf, ref{}, depth, func() []byte {
			return append(w.structMembers(append(buf, '{'), v, depth+1), '}')
		})
	}
	return append(buf, `"[unserializable]"`...) // func, chan, unsafe.Pointer
}

// known handles types whose meaning is not their fields.
func (w *walk) known(buf []byte, v reflect.Value, depth int) ([]byte, bool) {
	switch x := v.Interface().(type) {
	case time.Time:
		return append(x.UTC().AppendFormat(append(buf, '"'), time.RFC3339Nano), '"'), true
	case error:
		return w.container(buf, ref{}, depth, func() []byte { return w.errorValue(buf, x, depth+1, 0) }), true
	case slog.LogValuer:
		return w.slogValue(buf, slog.AnyValue(x), depth), true
	case slog.Value:
		return w.slogValue(buf, x, depth), true
	case *url.URL:
		return appendString(buf, x.Redacted()), true
	case url.URL:
		return appendString(buf, x.Redacted()), true
	case json.Number:
		if !json.Valid([]byte(x)) || hugeInteger(string(x)) {
			return appendString(buf, x.String()), true
		}
		return append(buf, x...), true
	case json.Marshaler:
		raw, err := x.MarshalJSON()
		if err != nil {
			panic(err)
		}
		// Decoded again, so that redaction and limits apply inside it.
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var plain any
		if err := d.Decode(&plain); err != nil {
			panic(err)
		}
		return w.value(buf, reflect.ValueOf(plain), depth), true
	case encoding.TextMarshaler:
		text, err := x.MarshalText()
		if err != nil {
			panic(err)
		}
		return appendString(buf, string(text)), true
	case fmt.Stringer:
		if t := v.Type(); t.Kind() == reflect.Struct && !hasExported(t) {
			return appendString(buf, x.String()), true
		}
	}
	return nil, false
}

// hugeInteger reports whether s is an integer that fits neither int64 nor uint64.
func hugeInteger(s string) bool {
	_, signed := strconv.ParseInt(s, 10, 64)
	_, unsigned := strconv.ParseUint(s, 10, 64)
	return !strings.ContainsAny(s, ".eE") && signed != nil && unsigned != nil
}

func (w *walk) slogValue(buf []byte, v slog.Value, depth int) []byte {
	v = v.Resolve()
	if v.Kind() == slog.KindGroup {
		return w.value(buf, reflect.ValueOf(attrsToFields(v.Group())), depth)
	}
	return w.value(buf, reflect.ValueOf(v.Any()), depth)
}

func (w *walk) container(buf []byte, r ref, depth int, write func() []byte) []byte {
	if depth >= maxDepth {
		return append(buf, `"[too deep]"`...)
	}
	return w.guarded(buf, r, write)
}

func (w *walk) guarded(buf []byte, r ref, write func() []byte) []byte {
	if r.typ == nil {
		return write()
	}
	if w.open[r] {
		return append(buf, `"[circular]"`...)
	}
	w.open[r] = true
	defer delete(w.open, r)
	return write()
}

func (w *walk) mapValue(buf []byte, v reflect.Value, depth int) []byte {
	keys := make([]string, 0, v.Len())
	values := make(map[string]reflect.Value, v.Len())
	for it := v.MapRange(); it.Next(); {
		k := mapKey(it.Key())
		keys = append(keys, k)
		values[k] = it.Value()
	}
	sort.Strings(keys)
	buf = append(buf, '{')
	for _, k := range keys {
		if !w.next() {
			buf = w.member(buf, k, tooBig, depth)
			break
		}
		buf = w.member(buf, k, values[k], depth)
	}
	return append(buf, '}')
}

func mapKey(k reflect.Value) string {
	if k.Kind() == reflect.String {
		return k.String()
	}
	if t, ok := k.Interface().(encoding.TextMarshaler); ok {
		if text, err := t.MarshalText(); err == nil {
			return string(text)
		}
	}
	return fmt.Sprint(k.Interface())
}

func (w *walk) list(buf []byte, v reflect.Value, depth int) []byte {
	buf = append(buf, '[')
	for i := 0; i < v.Len(); i++ {
		if i > 0 {
			buf = append(buf, ',')
		}
		if !w.next() {
			buf = w.value(buf, tooBig, depth)
			break
		}
		buf = w.value(buf, v.Index(i), depth)
	}
	return append(buf, ']')
}

func (w *walk) structMembers(buf []byte, v reflect.Value, depth int) []byte {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f, fv := t.Field(i), v.Field(i)
		tag, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if tag == "-" && opts == "" {
			continue
		}
		if f.Anonymous && tag == "" {
			if fv.Kind() == reflect.Pointer && fv.Type().Elem().Kind() == reflect.Struct && !fv.IsNil() {
				fv = fv.Elem()
			}
			if fv.Kind() == reflect.Struct {
				buf = w.structMembers(buf, fv, depth)
				continue
			}
		}
		if !f.IsExported() || (hasOption(opts, "omitempty") && isEmpty(fv)) || (hasOption(opts, "omitzero") && fv.IsZero()) {
			continue
		}
		if tag == "" {
			tag = f.Name
		}
		if !w.next() {
			return w.member(buf, tag, tooBig, depth)
		}
		buf = w.member(buf, tag, fv, depth)
	}
	return buf
}

func hasOption(opts, want string) bool {
	for _, o := range strings.Split(opts, ",") {
		if o == want {
			return true
		}
	}
	return false
}

func isEmpty(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Struct:
		return false
	}
	return v.IsZero()
}

func hasExported(t reflect.Type) bool {
	for i := 0; i < t.NumField(); i++ {
		if t.Field(i).IsExported() {
			return true
		}
	}
	return false
}

func (w *walk) errorValue(buf []byte, err error, depth, causes int) []byte {
	buf = append(buf, `{"type":`...)
	buf = append(appendString(buf, strings.TrimLeft(reflect.TypeOf(err).String(), "*")), `,"message":`...)
	buf = appendString(buf, err.Error())
	cause := errors.Unwrap(err)
	if many, ok := err.(interface{ Unwrap() []error }); ok && len(many.Unwrap()) > 0 {
		cause = many.Unwrap()[0]
	}
	if cause != nil && causes < maxCauses {
		buf = append(buf, `,"cause":`...)
		buf = w.container(buf, ref{}, depth, func() []byte { return w.errorValue(buf, cause, depth+1, causes+1) })
	}
	return append(buf, '}')
}

func appendFloat(buf []byte, f float64, bits int) []byte {
	switch {
	case math.IsNaN(f):
		return append(buf, `"NaN"`...)
	case math.IsInf(f, 1):
		return append(buf, `"Infinity"`...)
	case math.IsInf(f, -1):
		return append(buf, `"-Infinity"`...)
	}
	format := byte('f')
	if abs := math.Abs(f); abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	return strconv.AppendFloat(buf, f, format, -1, bits)
}

// appendString appends s as a JSON string, cut to the size limit. Invalid UTF-8 becomes U+FFFD.
func appendString(buf []byte, s string) []byte {
	if len(s) > maxString {
		end := cutString
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		s = s[:end] + fmt.Sprintf("... [cut, %d bytes]", len(s))
	}
	const hexDigits = "0123456789abcdef"
	buf = append(buf, '"')
	from := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c >= utf8.RuneSelf {
			r, size := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && size == 1 {
				buf = append(append(buf, s[from:i]...), "\ufffd"...)
				from = i + 1
			}
			i += size
			continue
		}
		if c >= ' ' && c != '"' && c != '\\' {
			i++
			continue
		}
		buf = append(buf, s[from:i]...)
		switch c {
		case '"', '\\':
			buf = append(buf, '\\', c)
		case '\n':
			buf = append(buf, '\\', 'n')
		case '\r':
			buf = append(buf, '\\', 'r')
		case '\t':
			buf = append(buf, '\\', 't')
		default:
			buf = append(buf, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&15])
		}
		i++
		from = i
	}
	return append(append(buf, s[from:]...), '"')
}

func sortedKeys(f Fields) []string {
	keys := make([]string, 0, len(f))
	for k := range f {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
