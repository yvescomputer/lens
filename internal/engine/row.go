package engine

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yvescomputer/lens/internal/core"
)

// Attributes are stored flat: one JSON object whose keys are paths. Nesting is written as
// "." and a dot inside a key as "^1", so that http.status and {"http":{"status":..}} share
// a name in queries but every event comes back exactly as it was sent. Nulls and empty
// objects carry nothing a query could see and are dropped.

// Value types of an attribute, also used as column types in segments.
const (
	typeString = 's'
	typeInt    = 'i' // fits int64
	typeFloat  = 'd'
	typeBool   = 'b'
	typeJSON   = 'j' // lists
)

const (
	typeCodes    = "sidbj"
	maxPaths     = 1000 // attributes tracked per dataset part; more stay findable but unlisted
	maxExamples  = 5
	exactInt     = 1 << 53
	maxPathBytes = 512
)

// fieldStat counts the values of one attribute by type.
type fieldStat struct {
	Count    [5]int64 `json:"n"`
	Big      bool     `json:"big,omitempty"` // has integers a DOUBLE cannot hold
	Examples []string `json:"ex,omitempty"`

	key string // the path as a JSON string followed by a colon
}

func (f *fieldStat) total() (n int64) {
	for _, c := range f.Count {
		n += c
	}
	return n
}

func (f *fieldStat) has(t byte) bool { return f.Count[strings.IndexByte(typeCodes, t)] > 0 }

func (f *fieldStat) merge(o *fieldStat) {
	for i, n := range o.Count {
		f.Count[i] += n
	}
	f.Big = f.Big || o.Big
	for _, e := range o.Examples {
		f.example(e)
	}
}

func (f *fieldStat) example(e string) {
	if len(f.Examples) < maxExamples && !slices.Contains(f.Examples, e) {
		f.Examples = append(f.Examples, e)
	}
}

// stats describes a set of rows: the content of a segment or of one day in the hot buffer.
type stats struct {
	Fields   map[string]*fieldStat `json:"fields"`
	Overflow bool                  `json:"overflow,omitempty"` // more paths exist than Fields lists

	Size int64 `json:"size"` // bytes of the rows in memory

	rows, raw int64
	min, max  int64 // microseconds
}

func newStats() *stats {
	return &stats{Fields: map[string]*fieldStat{}, min: math.MaxInt64, max: math.MinInt64}
}

func (s *stats) merge(o *stats) {
	s.rows += o.rows
	s.raw += o.raw
	s.Size += o.Size
	s.min, s.max = min(s.min, o.min), max(s.max, o.max)
	s.Overflow = s.Overflow || o.Overflow
	for p, f := range o.Fields {
		have := s.Fields[p]
		if have == nil {
			if len(s.Fields) >= maxPaths {
				s.Overflow = true
				continue
			}
			have = &fieldStat{key: f.key}
			s.Fields[p] = have
		}
		have.merge(f)
	}
}

// row is an event as stored.
type row struct {
	time                                     int64 // microseconds
	id, level, service, message, trace, span string
	attrs                                    string
}

func (r *row) size() int64 {
	return int64(64 + len(r.id) + len(r.level) + len(r.service) + len(r.message) + len(r.trace) + len(r.span) + len(r.attrs))
}

const dayMicros = 24 * 3600 * 1_000_000

func dayOf(t int64) int64 {
	d := t / dayMicros
	if t%dayMicros < 0 {
		d--
	}
	return d
}

// encoder turns events into rows and gathers statistics per day.
type encoder struct {
	days map[int64]*stats
	day  *stats
	path []byte
	buf  []byte
	keys [][]string // scratch, one per nesting level
}

func newEncoder() *encoder { return &encoder{days: map[int64]*stats{}} }

func (e *encoder) at(t int64) {
	d := dayOf(t)
	if e.day = e.days[d]; e.day == nil {
		e.day = newStats()
		e.days[d] = e.day
	}
}

func (e *encoder) event(ev *core.Event) row {
	r := row{time: ev.Time.UnixMicro(), id: clean(ev.ID), level: clean(ev.Level), service: clean(ev.Service), message: clean(ev.Message), trace: clean(ev.TraceID), span: clean(ev.SpanID)}
	if r.id == "" {
		r.id = core.NewIDAt("", ev.Time)
	}
	e.at(r.time)
	e.buf = append(e.buf[:0], '{')
	e.path = e.path[:0]
	e.object(ev.Attrs, 0)
	r.attrs = string(append(e.buf, '}'))
	e.count(&r)
	return r
}

// stored recounts a row read back from the log.
func (e *encoder) stored(r *row) {
	e.at(r.time)
	var flat map[string]any
	d := json.NewDecoder(strings.NewReader(r.attrs))
	d.UseNumber()
	if d.Decode(&flat) == nil {
		e.buf = append(e.buf[:0], '{')
		for p, v := range flat {
			e.path = append(e.path[:0], p...)
			e.leaf(v)
		}
	}
	e.count(r)
}

func (e *encoder) count(r *row) {
	s := e.day
	s.rows++
	s.Size += r.size()
	s.min, s.max = min(s.min, r.time), max(s.max, r.time)
}

func (e *encoder) object(m map[string]any, depth int) {
	if depth == len(e.keys) {
		e.keys = append(e.keys, nil)
	}
	keys := e.keys[depth][:0]
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	e.keys[depth] = keys
	base := len(e.path)
	for _, k := range keys {
		e.path = e.path[:base]
		if depth > 0 {
			e.path = append(e.path, '.')
		}
		e.path = appendKey(e.path, k)
		if len(e.path) > maxPathBytes {
			e.path = append(trimRune(e.path[:maxPathBytes]), "..."...)
		}
		switch v := m[k].(type) {
		case nil:
		case map[string]any:
			e.object(v, depth+1)
		default:
			e.leaf(v)
		}
	}
	e.path = e.path[:base]
}

func trimRune(b []byte) []byte {
	for len(b) > 0 && !utf8.Valid(b[max(0, len(b)-4):]) && !utf8.RuneStart(b[len(b)-1]) {
		b = b[:len(b)-1]
	}
	if len(b) > 0 && b[len(b)-1] >= utf8.RuneSelf {
		b = b[:len(b)-1]
	}
	return b
}

// appendKey escapes "." and "^" in a key.
func appendKey(b []byte, k string) []byte {
	if strings.IndexByte(k, 0) >= 0 || !utf8.ValidString(k) {
		k = clean(k)
	}
	for i := range len(k) {
		switch k[i] {
		case '.':
			b = append(b, "^1"...)
		case '^':
			b = append(b, "^0"...)
		default:
			b = append(b, k[i])
		}
	}
	return b
}

// leaf writes the current path and value and counts them.
func (e *encoder) leaf(v any) {
	mark := len(e.buf)
	if mark > 1 {
		e.buf = append(e.buf, ',')
	}
	f := e.day.Fields[string(e.path)]
	if f == nil {
		p := string(e.path)
		f = &fieldStat{key: string(appendString(nil, p)) + ":"}
		if len(e.day.Fields) < maxPaths {
			e.day.Fields[p] = f
		} else {
			e.day.Overflow = true
		}
	}
	e.buf = append(e.buf, f.key...)
	start := len(e.buf)
	var t byte
	if e.buf, t = appendValue(e.buf, v); t == 0 {
		e.buf = e.buf[:mark]
		if f.total() == 0 {
			delete(e.day.Fields, string(e.path))
		}
		return
	}
	f.Count[strings.IndexByte(typeCodes, t)]++
	switch v := v.(type) {
	case string:
		if len(f.Examples) < maxExamples && v != "" {
			f.example(clean(shorten(v, 80)))
		}
	default:
		if t == typeInt && len(e.buf)-start > 15 {
			if n, err := strconv.ParseInt(string(e.buf[start:]), 10, 64); err == nil && (n > exactInt || n < -exactInt) {
				f.Big = true
			}
		}
		if len(f.Examples) < maxExamples {
			f.example(shorten(string(e.buf[start:]), 80))
		}
	}
}

func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}

// clean removes what the database cannot store as text.
func clean(s string) string {
	if strings.IndexByte(s, 0) < 0 && utf8.ValidString(s) {
		return s
	}
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD")
}

// appendValue writes v as JSON and returns its type, or 0 for null.
func appendValue(b []byte, v any) ([]byte, byte) {
	switch v := v.(type) {
	case nil:
		return b, 0
	case string:
		return appendString(b, v), typeString
	case bool:
		return strconv.AppendBool(b, v), typeBool
	case int64:
		return strconv.AppendInt(b, v, 10), typeInt
	case int:
		return strconv.AppendInt(b, int64(v), 10), typeInt
	case float64:
		return appendFloat(b, v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return strconv.AppendInt(b, n, 10), typeInt
		}
		f, err := v.Float64()
		if err != nil {
			return appendString(b, v.String()), typeString
		}
		return appendFloat(b, f)
	case []any:
		b = append(b, '[')
		for i, x := range v {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendNested(b, x)
		}
		return append(b, ']'), typeJSON
	case map[string]any:
		return appendNested(b, v), typeJSON
	case time.Time:
		return appendString(b, v.UTC().Format(time.RFC3339Nano)), typeString
	}
	// Other Go types reach the engine only through library use.
	raw, err := json.Marshal(v)
	if err != nil {
		return b, 0
	}
	var x any
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	if d.Decode(&x) != nil {
		return b, 0
	}
	return appendValue(b, x)
}

func appendFloat(b []byte, f float64) ([]byte, byte) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return b, 0
	}
	if f == math.Trunc(f) && math.Abs(f) < exactInt {
		return strconv.AppendInt(b, int64(f), 10), typeInt
	}
	// An exponent or a point keeps it a float when it is read back.
	n := len(b)
	b = strconv.AppendFloat(b, f, 'g', -1, 64)
	if !strings.ContainsAny(string(b[n:]), ".e") {
		b = append(b, ".0"...)
	}
	return b, typeFloat
}

// appendNested writes a value inside a list, where nulls and objects keep their shape.
func appendNested(b []byte, v any) []byte {
	switch v := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		b = append(b, '{')
		for i, k := range keys {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(appendString(b, k), ':')
			b = appendNested(b, v[k])
		}
		return append(b, '}')
	default:
		out, t := appendValue(b, v)
		if t == 0 {
			return append(b, "null"...)
		}
		return out
	}
}

func appendString(b []byte, s string) []byte {
	const hex = "0123456789abcdef"
	s = clean(s)
	b = append(b, '"')
	start := 0
	for i := range len(s) {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		b = append(b, s[start:i]...)
		start = i + 1
		switch c {
		case '"', '\\':
			b = append(b, '\\', c)
		case '\n':
			b = append(b, `\n`...)
		case '\t':
			b = append(b, `\t`...)
		case '\r':
			b = append(b, `\r`...)
		default:
			b = append(b, `\u00`...)
			b = append(b, hex[c>>4], hex[c&15])
		}
	}
	return append(append(b, s[start:]...), '"')
}

// splitPath returns the keys of a stored path.
func splitPath(p string) []string {
	keys := strings.Split(p, ".")
	for i, k := range keys {
		if strings.IndexByte(k, '^') >= 0 {
			keys[i] = strings.ReplaceAll(strings.ReplaceAll(k, "^1", "."), "^0", "^")
		}
	}
	return keys
}

// queryName is the name a query uses for a stored path: its keys joined with dots.
func queryName(p string) string { return strings.Join(splitPath(p), ".") }

// displayName writes a stored path so that it can be pasted into a query.
func displayName(p string) string {
	var b strings.Builder
	for i, k := range splitPath(p) {
		if !plainName(k) {
			b.WriteString("['" + strings.ReplaceAll(strings.ReplaceAll(k, `\`, `\\`), "'", `\'`) + "']")
			continue
		}
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(k)
	}
	return b.String()
}

// plainName reports whether k, possibly dotted, needs no quotes in a query.
func plainName(k string) bool {
	for part := range strings.SplitSeq(k, ".") {
		if part == "" || part[0] >= '0' && part[0] <= '9' {
			return false
		}
		for i := range len(part) {
			c := part[i]
			if c != '_' && (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
				return false
			}
		}
	}
	return true
}

// nest rebuilds the attributes from their flat form. hidden names are left out.
func nest(flat map[string]any, hidden []string) map[string]any {
	out := map[string]any{}
	for p, v := range flat {
		keys := splitPath(p)
		if len(hidden) > 0 {
			name := strings.Join(keys, ".")
			if slices.ContainsFunc(hidden, func(h string) bool { return name == h || strings.HasPrefix(name, h+".") }) {
				continue
			}
		}
		m := out
		for _, k := range keys[:len(keys)-1] {
			next, ok := m[k].(map[string]any)
			if !ok {
				next = map[string]any{}
				m[k] = next
			}
			m = next
		}
		m[keys[len(keys)-1]] = numbers(v)
	}
	return out
}

// numbers replaces json.Number by int64 or float64.
func numbers(v any) any {
	switch v := v.(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n
		}
		f, err := v.Float64()
		if err != nil {
			return v.String()
		}
		if f == math.Trunc(f) && math.Abs(f) < exactInt {
			return int64(f)
		}
		return f
	case []any:
		for i := range v {
			v[i] = numbers(v[i])
		}
	case map[string]any:
		for k := range v {
			v[k] = numbers(v[k])
		}
	}
	return v
}

func decodeJSON(s string) (any, error) {
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var v any
	err := d.Decode(&v)
	return v, err
}
