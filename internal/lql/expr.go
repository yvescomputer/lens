package lql

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Macros are installed once in the database. They keep number text identical wherever a
// value is stored: JSON text writes 5 as 5, a DOUBLE column would give 5.0.
var Macros = []string{
	`CREATE MACRO lens_finite(x) AS CASE WHEN isfinite(x) THEN x END`,
	`CREATE MACRO lens_real(x) AS CASE WHEN NOT isfinite(x) THEN NULL WHEN x = trunc(x) AND abs(x) < 9007199254740992 THEN CAST(CAST(x AS BIGINT) AS VARCHAR) ELSE CAST(to_json(x) AS VARCHAR) END`,
	`CREATE MACRO lens_text(j) AS json_extract_string(j, '$')`,
	// DuckDB reads 1_000 as 1000, but text like that is a name.
	`CREATE MACRO lens_num(s) AS CASE WHEN isfinite(TRY_CAST(replace(s, '_', '?') AS DOUBLE)) THEN TRY_CAST(replace(s, '_', '?') AS DOUBLE) END`,
	`CREATE MACRO lens_bool(s) AS CASE lower(s) WHEN 'true' THEN true WHEN 'false' THEN false END`,
	`CREATE MACRO lens_time(s) AS CASE WHEN isfinite(TRY_CAST(s AS TIMESTAMPTZ)) THEN CAST(TRY_CAST(s AS TIMESTAMPTZ) AS TIMESTAMP) END`,
	`CREATE MACRO lens_iso(t) AS strftime(t, '%Y-%m-%dT%H:%M:%S.%fZ')`,
	`CREATE MACRO lens_level(l) AS CASE l WHEN 'trace' THEN 1 WHEN 'debug' THEN 2 WHEN 'info' THEN 3 WHEN 'warn' THEN 4 WHEN 'error' THEN 5 WHEN 'fatal' THEN 6 END`,
}

const (
	maxRegexes = 100
	maxExprSQL = 32 << 10  // of one expression, macros expanded
	maxPlanSQL = 128 << 10 // of the whole query; every part of an expression takes some 30 KB of memory per thread
)

// copies says how often DuckDB repeats an argument when it expands a macro. Nested macros
// multiply, so a short query could otherwise become an endless one.
var copies = map[string]int{
	"lens_finite": 2, "lens_real": 5, "lens_num": 2, "lens_bool": 2, "lens_time": 2, "lens_level": 6, "nullif": 2, "array_to_string": 2,
}

// expandedSize estimates the length of SQL after macro expansion.
func expandedSize(sql string) (size int) {
	const enough = 1 << 40
	stack := []int{1}
	word := 0 // start of the current name
	for i := 0; i < len(sql); i++ {
		times := stack[len(stack)-1]
		size += times
		switch c := sql[i]; {
		case isWord(c):
			continue
		case c == '\'':
			for i++; i < len(sql) && sql[i] != '\''; i++ {
				size += times
			}
		case c == '(':
			stack = append(stack, min(times*max(copies[sql[word:i]], 1), enough))
		case c == ')' && len(stack) > 1:
			stack = stack[:len(stack)-1]
		}
		if word = i + 1; size > enough {
			return size
		}
	}
	return size
}

func isWord(c byte) bool {
	return c == '_' || isDigit(c) || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func (c *compiler) expr(x expr) val {
	v := c.eval(x)
	// Conversions repeat their operand, so deep nesting would grow the SQL exponentially.
	if _, chain := x.(logic); !chain && expandedSize(v.sql) > maxExprSQL {
		fail(x.position(), "Split it into several extend steps.", "The expression is too complex.")
	}
	// Comparisons and conditions end up as operands of anything.
	if v.t == Bool && strings.ContainsRune(v.sql, ' ') {
		v.sql = "(" + v.sql + ")"
	}
	return v
}

func (c *compiler) eval(x expr) val {
	switch x := x.(type) {
	case literal:
		return val{t: x.t, lit: &x}
	case ref:
		return c.ref(x)
	case member:
		return c.member(c.expr(x.base), x.path, x.position())
	case star:
		fail(x.position(), "Name a field.", "`*` is not a value here.")
	case unary:
		return c.negate(x)
	case not:
		return val{t: Bool, sql: "NOT coalesce(" + c.cond(x.x) + ", false)"}
	case logic:
		parts := make([]string, len(x.xs))
		for i, y := range x.xs {
			parts[i] = c.cond(y)
		}
		if x.and {
			return val{t: Bool, sql: strings.Join(parts, " AND ")}
		}
		return val{t: Bool, sql: strings.Join(parts, " OR ")}
	case binary:
		return c.binary(x)
	case inList:
		return c.in(x)
	case hasList:
		return c.hasList(x)
	case between:
		v := c.expr(x.x)
		s := "(" + c.compare(">=", v, c.expr(x.lo), int(x.at)) + ") AND (" + c.compare("<=", v, c.expr(x.hi), int(x.at)) + ")"
		if x.negate {
			s = "NOT coalesce(" + s + ", false)"
		}
		return val{t: Bool, sql: s}
	case call:
		return c.call(x)
	}
	panic("lql: unknown expression")
}

// cond compiles x as a condition.
func (c *compiler) cond(x expr) string { return c.condOf(c.expr(x), x.position()) }

func (c *compiler) condOf(v val, pos int) string {
	if v.t != Bool && v.t != Dynamic && v.t != null {
		fail(pos, "Compare it with something, for example field == \"value\" or field > 100.", "Expected a condition but this is a %s.", v.t)
	}
	return c.boolean(v)
}

// attrName is the stored name of an attribute; "attrs.x" is accepted for "x".
func attrName(name string) string { return strings.TrimPrefix(name, "attrs.") }

func (c *compiler) ref(r ref) val {
	if c.inAgg {
		fail(r.position(), "Put it inside an aggregate such as max("+short(r.name())+"), or after `by`.", "The field `%s` is not aggregated.", short(r.name()))
	}
	keys := 0
	for keys < len(r.path) && !r.path[keys].isIndex {
		keys++
	}
	for n := keys; n > 0; n-- {
		i := c.find(joinKeys(r.path[:n]))
		if i < 0 {
			continue
		}
		v := c.cols[i].v
		if n == len(r.path) {
			return v
		}
		if v.t == Dynamic && !v.all {
			return c.member(v, r.path[n:], r.position())
		}
	}
	name := joinKeys(r.path[:keys])
	if !c.open {
		// After arg_max(_time, *) the attributes are a column of their own.
		if i := c.find("attrs"); i >= 0 && c.cols[i].v.flat && !c.cols[i].v.all {
			return c.member(c.cols[i].v, r.path, r.position())
		}
		c.unknownColumn(r)
	}
	info, known := c.opt.Schema.Field(name)
	if !known {
		if name == "attrs" && keys == len(r.path) {
			return val{t: Dynamic, all: true, flat: true}
		}
		name = attrName(name)
		if info, known = c.opt.Schema.Field(name); !known {
			c.warnUnknown(name)
			info.Type = Dynamic
		}
	}
	v := val{t: info.Type, attr: &attribute{name: name, sub: pointer(r.path[keys:])}, flat: info.Object}
	if v.attr.sub != "" {
		v.t, v.flat = Dynamic, false
	}
	return v
}

func joinKeys(path []step) string {
	keys := make([]string, len(path))
	for i, s := range path {
		keys[i] = s.key
	}
	return strings.Join(keys, ".")
}

// pointer writes path steps as a JSON pointer.
func pointer(path []step) string {
	var b strings.Builder
	for _, s := range path {
		b.WriteByte('/')
		if s.isIndex {
			b.WriteString(strconv.Itoa(s.index))
		} else {
			b.WriteString(EscapePointer(s.key))
		}
	}
	return b.String()
}

func EscapePointer(key string) string {
	return strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

func (c *compiler) warnUnknown(name string) {
	names := slices.Clone(c.opt.Schema.Names())
	if len(names) == 0 || len(c.unknown) >= 5 || slices.Contains(c.unknown, name) {
		return // a few are enough, and comparing with every name takes milliseconds
	}
	c.unknown = append(c.unknown, name)
	for _, core := range CoreColumns {
		names = append(names, core.Name)
	}
	w := "No event in this dataset has the field `" + short(name) + "`, so it is null everywhere."
	if s := closest(name, names); s != "" {
		w += " Did you mean `" + s + "`?"
	}
	c.plan.Warnings = append(c.plan.Warnings, w)
}

func (c *compiler) member(v val, path []step, pos int) val {
	if v.t == null {
		return v
	}
	if v.t != Dynamic {
		fail(pos, "Only lists and objects have parts.", "A %s has no parts.", v.t)
	}
	at := func(ptr string) string {
		return "CAST(json_extract(" + c.json(v) + ", " + c.param(ptr) + ") AS VARCHAR)"
	}
	if !v.flat {
		return val{t: Dynamic, sql: at(pointer(path))}
	}
	keys := 0
	for keys < len(path) && !path[keys].isIndex {
		keys++
	}
	var found []string
	for _, p := range StoredPaths(joinKeys(path[:keys])) {
		found = append(found, at("/"+EscapePointer(p)+pointer(path[keys:])))
	}
	return val{t: Dynamic, sql: "coalesce(" + strings.Join(found, ", ") + ", NULL)"}
}

// StoredPaths lists the keys a dotted name can have in the flat JSON object the engine
// stores attributes in: "." for nesting, "^1" for a dot inside a key, "^0" for "^".
func StoredPaths(name string) []string {
	nested := strings.ReplaceAll(name, "^", "^0")
	if !strings.Contains(name, ".") {
		return []string{nested}
	}
	return []string{nested, strings.ReplaceAll(nested, ".", "^1")}
}

func (c *compiler) literalSQL(l *literal) string {
	switch l.t {
	case String:
		return c.param(l.s)
	case Long, Timespan:
		return c.param(l.i)
	case Real:
		return c.param(l.f)
	case Bool:
		return c.param(l.b)
	case Datetime:
		return "make_timestamp(" + c.param(l.tm.UnixMicro()) + ")"
	}
	return "NULL"
}

// value is the SQL of v in the representation of its type.
func (c *compiler) value(v val) string {
	switch {
	case v.lit != nil:
		return c.literalSQL(v.lit)
	case v.all:
		c.plan.Attrs = true
		return "attrs"
	case v.attr != nil:
		k := map[Type]Kind{String: KindText, Long: KindInt, Real: KindNumber, Bool: KindBool, Dynamic: KindJSON}[v.t]
		return c.access(v.attr.name, v.attr.sub, k)
	}
	return v.sql
}

// text is v as a VARCHAR, with strings unquoted.
func (c *compiler) text(v val) string {
	if v.lit != nil && v.t == String {
		return c.param(v.lit.s)
	}
	if v.attr != nil {
		return c.access(v.attr.name, v.attr.sub, KindText)
	}
	s := c.value(v)
	switch v.t {
	case String:
		return s
	case Long, Bool:
		return "CAST(" + s + " AS VARCHAR)"
	case Real:
		return "lens_real(" + s + ")"
	case Datetime:
		return "lens_iso(" + s + ")"
	case Timespan:
		return "CAST(to_microseconds(" + s + ") AS VARCHAR)"
	case Dynamic:
		return "lens_text(" + s + ")"
	}
	return "NULL::VARCHAR"
}

// number is v as a BIGINT for Long values and a DOUBLE otherwise.
func (c *compiler) number(v val) string {
	if v.attr != nil {
		if v.t == Long {
			return c.access(v.attr.name, v.attr.sub, KindInt)
		}
		return c.access(v.attr.name, v.attr.sub, KindNumber)
	}
	switch v.t {
	case Long, Real:
		return c.value(v)
	case Bool:
		return "CAST(" + c.value(v) + " AS BIGINT)"
	case String, Dynamic:
		return "lens_num(" + c.text(v) + ")"
	case Timespan:
		return "(" + c.value(v) + " / 1000.0)"
	case Datetime:
		return "(epoch_us(" + c.value(v) + ") / 1000.0)"
	}
	return "NULL::DOUBLE"
}

func numberType(v val) Type {
	if v.t == Long || v.t == Bool {
		return Long
	}
	return Real
}

func (c *compiler) boolean(v val) string {
	switch {
	case v.attr != nil:
		return c.access(v.attr.name, v.attr.sub, KindBool)
	case v.t == Bool:
		return c.value(v)
	case v.t == Long || v.t == Real:
		return "(" + c.value(v) + " != 0)"
	case v.t == String || v.t == Dynamic:
		return "lens_bool(" + c.text(v) + ")"
	}
	return "NULL::BOOLEAN"
}

// json is v as JSON text.
func (c *compiler) json(v val) string {
	switch v.t {
	case Dynamic:
		return c.value(v)
	case Long, Bool, Real:
		return c.text(v)
	case null:
		return "NULL::VARCHAR"
	}
	return "CAST(to_json(" + c.text(v) + ") AS VARCHAR)"
}

func (c *compiler) datetime(v val, pos int) string {
	switch v.t {
	case Datetime:
		return c.value(v)
	case String, Dynamic:
		if v.lit != nil {
			t, err := parseTime(v.lit.s)
			if err != nil {
				fail(pos, "Write datetime(2026-01-31T12:00:00Z) or ago(1h).", "%s is not a date.", strconv.Quote(short(v.lit.s)))
			}
			return c.literalSQL(&literal{t: Datetime, tm: t})
		}
		return "lens_time(" + c.text(v) + ")"
	case null:
		return "NULL::TIMESTAMP"
	}
	fail(pos, "Use a time such as ago(1h) or datetime(2026-01-31).", "Expected a time but this is a %s.", v.t)
	return ""
}

// convert changes the type of v; values that do not fit become null.
func (c *compiler) convert(v val, t Type) val {
	switch t {
	case String:
		return val{t: t, sql: c.text(v)}
	case Long:
		if v.t == Long {
			return v
		}
		return val{t: t, sql: "TRY_CAST(trunc(" + c.number(v) + ") AS BIGINT)"}
	case Real:
		if v.t == Real {
			return v
		}
		return val{t: t, sql: "CAST(" + c.number(v) + " AS DOUBLE)"}
	case Bool:
		return val{t: t, sql: c.boolean(v)}
	case Datetime:
		return val{t: t, sql: c.datetime(v, 0)}
	}
	return val{t: Dynamic, sql: c.json(v), flat: v.flat}
}

func (c *compiler) negate(x unary) val {
	v := c.expr(x.x)
	switch v.t {
	case Timespan:
		if v.lit != nil {
			l := *v.lit
			l.i = -l.i
			return val{t: Timespan, lit: &l}
		}
		return val{t: Timespan, sql: "(-" + c.value(v) + ")"}
	case Datetime, Bool:
		fail(x.position(), "", "Cannot negate a %s.", v.t)
	}
	return val{t: numberType(v), sql: "(-" + c.number(v) + ")"}
}

func (c *compiler) binary(x binary) val {
	l, r := c.expr(x.l), c.expr(x.r)
	pos := x.position()
	switch x.op {
	case "+", "-", "*", "/", "%":
		return c.arithmetic(x.op, l, r, pos)
	case "==", "!=", "<", "<=", ">", ">=":
		return val{t: Bool, sql: c.compare(x.op, l, r, pos)}
	case "=~", "!~":
		s := "lower(" + c.text(l) + ") = lower(" + c.text(r) + ")"
		if x.op == "!~" {
			s = "NOT coalesce(" + s + ", false)"
		}
		return val{t: Bool, sql: s}
	}
	name, negated := strings.CutPrefix(x.op, "!")
	s := c.textMatch(name, l, r, x.r.position())
	if negated {
		s = "NOT coalesce(" + s + ", false)"
	}
	return val{t: Bool, sql: s}
}

func (c *compiler) textMatch(op string, l, r val, pos int) string {
	if r.t == null {
		fail(pos, `Example: message contains "timeout"`, "`%s` needs text.", op)
	}
	s := c.text(l)
	switch op {
	case "contains", "startswith", "endswith", "contains_cs", "startswith_cs", "endswith_cs":
		base, exact := strings.CutSuffix(op, "_cs")
		fn := map[string]string{"contains": "contains", "startswith": "starts_with", "endswith": "ends_with"}[base]
		if exact {
			return fn + "(" + s + ", " + c.text(r) + ")"
		}
		return fn + "(lower(" + s + "), lower(" + c.text(r) + "))"
	}
	if r.lit == nil {
		fail(pos, "Write the text in quotes, or use contains.", "`%s` needs constant text.", op)
	}
	text := r.lit.s
	if r.t != String {
		text = constantText(r.lit)
	}
	if op == "matches regex" {
		checkRegex(text, pos)
		return "regexp_matches(" + s + ", " + c.regex(text) + ")"
	}
	if text == "" {
		return "(" + s + " IS NOT NULL)"
	}
	pat := wordRegex(quoteRegex(text), wordEdges(text))
	if op == "has_cs" {
		return "(contains(" + s + ", " + c.param(text) + ") AND regexp_matches(" + s + ", " + c.regex(pat) + "))"
	}
	// The substring test is much cheaper and rules out most rows.
	return "(contains(lower(" + s + "), lower(" + c.param(text) + ")) AND regexp_matches(" + s + ", " + c.regex("(?i)"+pat) + "))"
}

// wordEdges tells on which sides of text a word must end: where it starts or ends with a
// letter or digit.
func wordEdges(text string) [2]bool {
	first, _ := utf8.DecodeRuneInString(text)
	last, _ := utf8.DecodeLastRuneInString(text)
	return [2]bool{isWordRune(first), isWordRune(last)}
}

func wordRegex(pat string, edges [2]bool) string {
	const edge = `[^\pL\pN]`
	if edges[0] {
		pat = "(?:^|" + edge + ")" + pat
	}
	if edges[1] {
		pat += "(?:$|" + edge + ")"
	}
	return pat
}

// regex is a parameter that DuckDB compiles as a regular expression. Every one takes up to a
// few megabytes per thread, outside DuckDB's memory limit.
func (c *compiler) regex(pat string) string {
	if c.regexes++; c.regexes > maxRegexes {
		fail(0, "Join patterns with |, as in matches regex \"a|b\", or put words into one has_any.", "A query can have at most %d regular expressions and has conditions.", maxRegexes)
	}
	return c.param(pat)
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

func constantText(l *literal) string {
	switch l.t {
	case Long:
		return strconv.FormatInt(l.i, 10)
	case Real:
		return strconv.FormatFloat(l.f, 'f', -1, 64)
	case Bool:
		return strconv.FormatBool(l.b)
	case Datetime:
		return l.tm.Format(time.RFC3339Nano)
	}
	return l.s
}

func (c *compiler) hasList(x hasList) val {
	l := c.expr(x.x)
	var parts []string
	many := map[[2]bool][]string{} // words of a long has_any, tested together
	for _, y := range x.list {
		r := c.expr(y)
		if !x.all && len(x.list) > 8 && r.lit != nil && r.t == String && r.lit.s != "" {
			many[wordEdges(r.lit.s)] = append(many[wordEdges(r.lit.s)], quoteRegex(r.lit.s))
			continue
		}
		parts = append(parts, c.textMatch("has", l, r, y.position()))
	}
	for _, edges := range [][2]bool{{true, true}, {true, false}, {false, true}, {false, false}} {
		if words := many[edges]; words != nil {
			parts = append(parts, "regexp_matches("+c.text(l)+", "+c.regex("(?i)"+wordRegex("(?:"+strings.Join(words, "|")+")", edges))+")")
		}
	}
	glue := " OR "
	if x.all {
		glue = " AND "
	}
	return val{t: Bool, sql: "(" + strings.Join(parts, glue) + ")"}
}

func (c *compiler) in(x inList) val {
	v := c.expr(x.x)
	var texts, nums, parts []string
	for _, y := range x.list {
		r := c.expr(y)
		textual := v.t == String || v.t == Dynamic
		switch {
		case r.lit != nil && r.t == String && textual:
			s := c.param(c.normalizeLevel(v, r.lit.s))
			if x.fold {
				s = "lower(" + s + ")"
			}
			texts = append(texts, s)
		case r.lit != nil && (r.t == Long && !tooLong(r.lit) || r.t == Real) && (textual || v.t == Long || v.t == Real):
			nums = append(nums, c.param(r.lit.f))
		default:
			parts = append(parts, c.compare("==", v, r, y.position()))
		}
	}
	if texts != nil {
		s := c.text(v)
		if x.fold {
			s = "lower(" + s + ")"
		}
		parts = append(parts, s+" IN ("+strings.Join(texts, ", ")+")")
	}
	if nums != nil {
		parts = append(parts, c.number(v)+" IN ("+strings.Join(nums, ", ")+")")
	}
	s := "(" + strings.Join(parts, " OR ") + ")"
	if x.negate {
		s = "NOT coalesce(" + s + ", false)"
	}
	return val{t: Bool, sql: s}
}

// tooLong reports an integer that a DOUBLE cannot hold exactly.
func tooLong(l *literal) bool { return l.t == Long && (l.i > 1<<53 || l.i < -1<<53) }

var levelNames = map[string]string{"warning": "warn", "critical": "fatal", "panic": "fatal", "emerg": "fatal", "alert": "fatal", "err": "error", "notice": "info", "information": "info"}

// normalizeLevel maps "ERROR" or "warning" to the stored level name.
func (c *compiler) normalizeLevel(v val, s string) string {
	if v.core != "level" {
		return s
	}
	low := strings.ToLower(s)
	if n, ok := levelNames[low]; ok {
		return n
	}
	return low
}

func (c *compiler) compare(op string, l, r val, pos int) string {
	if l.t == null || r.t == null {
		v := l
		if l.t == null {
			v = r
		}
		switch {
		case v.t == null:
			return strconv.FormatBool(op == "==")
		case op == "==":
			return c.isNull(v)
		case op == "!=":
			return "NOT " + c.isNull(v)
		}
		fail(pos, "Use isnull(field) or isnotnull(field).", "Cannot order by null.")
	}
	sql := func(a, b string) string {
		switch op {
		case "==":
			return a + " = " + b
		case "!=": // a missing value is different from every value
			return a + " IS DISTINCT FROM " + b
		}
		return a + " " + op + " " + b
	}
	if l.lit != nil && r.lit == nil { // so that the rules below only look at a constant on the right
		flipped, ok := map[string]string{"<": ">", "<=": ">=", ">": "<", ">=": "<="}[op]
		if !ok {
			flipped = op
		}
		return c.compare(flipped, r, l, pos)
	}
	is := func(t Type) bool { return l.t == t || r.t == t }
	switch {
	case is(Datetime):
		return sql(c.datetime(l, pos), c.datetime(r, pos))
	case is(Timespan):
		if l.t != r.t {
			fail(pos, "A plain number has no unit. Compare it with a number, for example duration_ms > 1500.", "Cannot compare a %s with a %s.", l.t, r.t)
		}
		return sql(c.value(l), c.value(r))
	case is(Bool):
		if v := r.lit; v != nil {
			text := constantText(v)
			if v.t != Bool && !slices.Contains([]string{"0", "1", "true", "false"}, strings.ToLower(text)) {
				fail(pos, "Compare it with true or false.", "This value is true or false, but %s is not.", strconv.Quote(short(text)))
			}
		}
		return sql(c.boolean(l), c.boolean(r))
	case is(Long) || is(Real):
		for _, v := range []val{l, r} {
			if v.lit != nil && v.t == String {
				f, err := strconv.ParseFloat(strings.TrimSpace(v.lit.s), 64)
				if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
					fail(pos, "Compare it with a number.", "This value is a number, but %s is not.", strconv.Quote(short(v.lit.s)))
				}
				return c.compare(op, l, val{t: Real, lit: &literal{t: Real, f: f}}, pos)
			}
		}
		if r.lit != nil && tooLong(r.lit) && l.t != Long && l.t != Real && (op == "==" || op == "!=") {
			return sql(c.text(l), c.param(constantText(r.lit)))
		}
		if l.t == Long && r.lit != nil && r.t == Real || l.t == Real && r.lit != nil {
			return sql("CAST("+c.number(l)+" AS DOUBLE)", c.param(litFloat(r.lit)))
		}
		if l.t != Long && r.lit != nil {
			return sql(c.number(l), c.param(litFloat(r.lit)))
		}
		return sql(c.number(l), c.number(r))
	}
	if op == "==" || op == "!=" {
		rs := ""
		if r.lit != nil {
			rs = c.param(c.normalizeLevel(l, r.lit.s))
		} else {
			rs = c.text(r)
		}
		return sql(c.text(l), rs)
	}
	if l.core == "level" && r.lit != nil {
		name := c.normalizeLevel(l, r.lit.s)
		if !slices.Contains([]string{"trace", "debug", "info", "warn", "error", "fatal"}, name) {
			fail(pos, "Levels: trace, debug, info, warn, error, fatal.", "Unknown level %s.", strconv.Quote(short(r.lit.s)))
		}
		return sql("lens_level("+c.text(l)+")", "lens_level("+c.param(name)+")")
	}
	a, b := c.text(l), c.text(r)
	if l.t == Dynamic && r.t == Dynamic {
		x, y := c.number(l), c.number(r)
		return "CASE WHEN " + x + " IS NOT NULL AND " + y + " IS NOT NULL THEN " + sql(x, y) + " ELSE " + sql(a, b) + " END"
	}
	return sql(a, b)
}

func litFloat(l *literal) float64 {
	if l.t == Long {
		return float64(l.i)
	}
	return l.f
}

func (c *compiler) isNull(v val) string { return "(" + c.value(v) + " IS NULL)" }

func (c *compiler) arithmetic(op string, l, r val, pos int) val {
	for _, v := range []val{l, r} {
		if v.lit != nil && v.t == String {
			hint := "Use a number."
			if op == "+" {
				hint = "Use strcat(a, b) to join text."
			}
			fail(pos, hint, "`%s` works on numbers and times, not on text.", op)
		}
	}
	bad := func() {
		fail(pos, "Examples: _time - 5m, now() - _time, 2 * 30s.", "`%s` does not work between a %s and a %s.", op, l.t, r.t)
	}
	if l.t == Datetime || r.t == Datetime {
		switch {
		case op == "-" && l.t == Datetime && r.t == Datetime:
			if l.lit != nil && r.lit != nil {
				return val{t: Timespan, lit: &literal{t: Timespan, i: l.lit.tm.Sub(r.lit.tm).Microseconds()}}
			}
			return val{t: Timespan, sql: "(epoch_us(" + c.value(l) + ") - epoch_us(" + c.value(r) + "))"}
		case op == "+" && l.t == Timespan:
			l, r = r, l
		case op != "+" && op != "-" || l.t != Datetime || r.t != Timespan:
			bad()
		}
		if l.lit != nil && r.lit != nil {
			d := time.Duration(r.lit.i) * time.Microsecond
			if op == "-" {
				d = -d
			}
			t := l.lit.tm.Add(d)
			if t.Year() < 1600 || t.Year() > 2400 {
				fail(pos, "Use a smaller duration.", "The time is out of range.")
			}
			return val{t: Datetime, lit: &literal{t: Datetime, tm: t}}
		}
		return val{t: Datetime, sql: "(" + c.value(l) + " " + op + " to_microseconds(" + c.value(r) + "))"}
	}
	if l.t == Timespan || r.t == Timespan {
		switch {
		case l.t == r.t && (op == "+" || op == "-"):
			return val{t: Timespan, sql: "(" + c.value(l) + " " + op + " " + c.value(r) + ")"}
		case l.t == r.t && op == "/":
			return val{t: Real, sql: "(" + c.value(l) + " / nullif(CAST(" + c.value(r) + " AS DOUBLE), 0))"}
		case r.t == Timespan && op == "*":
			l, r = r, l
			fallthrough
		case l.t == Timespan && (op == "*" || op == "/") && r.t != Timespan:
			by := "CAST(" + c.number(r) + " AS DOUBLE)"
			if op == "/" {
				by = "nullif(" + by + ", 0)"
			}
			return val{t: Timespan, sql: "TRY_CAST(" + c.value(l) + " " + op + " " + by + " AS BIGINT)"}
		}
		bad()
	}
	a, b := c.number(l), c.number(r)
	t := Real
	if numberType(l) == Long && numberType(r) == Long {
		t = Long
	}
	switch op {
	case "/": // always exact, so that a result does not depend on how a field was sent
		return finite("(" + a + " / nullif(CAST(" + b + " AS DOUBLE), 0))")
	case "%":
		return val{t: t, sql: "(" + a + " % nullif(" + b + ", 0))"}
	}
	if op == "*" && t == Real {
		return finite("(" + a + " * " + b + ")")
	}
	return val{t: t, sql: "(" + a + " " + op + " " + b + ")"}
}

// finite is a calculation whose infinite results count as null, because JSON has no infinity.
func finite(sql string) val { return val{t: Real, sql: "lens_finite(" + sql + ")"} }
