package lql

import (
	"strconv"
	"strings"
	"time"
)

type function struct {
	usage    string
	min, max int
	build    func(c *compiler, x call, args []val) val
}

func textFunc(usage string, n int, t Type, build func(a []string) string) function {
	return function{usage, n, n, func(c *compiler, x call, args []val) val {
		s := make([]string, len(args))
		for i, a := range args {
			s[i] = c.text(a)
		}
		return val{t: t, sql: build(s)}
	}}
}

// TextTooLong is the message DuckDB raises when a text function would build too large a value.
const TextTooLong = "lens_text_too_long"

const maxText = 256 << 10

// bounded checks the size of a text result before DuckDB builds it. Text lives outside
// DuckDB's memory limit, and a few steps of strcat(x, x) would otherwise use all memory.
func bounded(size, sql string) string {
	return "CASE WHEN " + size + " > " + strconv.Itoa(maxText) + " THEN error('" + TextTooLong + "') ELSE " + sql + " END"
}

func numFunc(name string) function { return numFuncSQL(name+"(x)", name+"(%)") }

// numFuncSQL computes in DOUBLE; a value outside the domain, such as log10(0), gives null.
func numFuncSQL(usage, sql string) function {
	return function{usage, 1, 1, func(c *compiler, x call, args []val) val {
		n := "CAST(" + c.number(args[0]) + " AS DOUBLE)"
		return val{t: Real, sql: "lens_finite(TRY(" + strings.ReplaceAll(sql, "%", n) + "))"}
	}}
}

func roundFunc(name string) function {
	return function{name + "(x)", 1, 1, func(c *compiler, x call, args []val) val {
		if args[0].t == Long {
			return args[0]
		}
		return val{t: Long, sql: "TRY_CAST(" + name + "(" + c.number(args[0]) + ") AS BIGINT)"}
	}}
}

func convertFunc(name string, t Type) function {
	return function{name + "(x)", 1, 1, func(c *compiler, x call, args []val) val {
		if t == Datetime {
			return val{t: t, sql: c.datetime(args[0], x.args[0].position())}
		}
		return c.convert(args[0], t)
	}}
}

func timePart(name, sql string, t Type) function {
	return function{name + "(time)", 1, 1, func(c *compiler, x call, args []val) val {
		return val{t: t, sql: strings.ReplaceAll(sql, "%", c.datetime(args[0], x.args[0].position()))}
	}}
}

func emptyTest(name string, negate bool) function {
	return function{name + "(x)", 1, 1, func(c *compiler, x call, args []val) val {
		s := "(coalesce(" + c.text(args[0]) + ", '') = '')"
		if negate {
			s = "NOT " + s
		}
		return val{t: Bool, sql: s}
	}}
}

var iffFunc = function{"iff(condition, then, else)", 3, 3, func(c *compiler, x call, args []val) val {
	return c.choose([]string{c.condOf(args[0], x.args[0].position())}, args[1:])
}}

var functions map[string]function

func init() { // assigned here because the builders refer back to the table
	functions = map[string]function{
		"now": {"now()", 0, 1, func(c *compiler, x call, args []val) val {
			t := c.opt.Now
			if len(args) == 1 {
				t = t.Add(time.Duration(c.timespan(args[0], x.args[0].position())) * time.Microsecond)
			}
			return val{t: Datetime, lit: &literal{t: Datetime, tm: t}}
		}},
		"ago": {"ago(1h)", 1, 1, func(c *compiler, x call, args []val) val {
			d := c.timespan(args[0], x.args[0].position())
			return val{t: Datetime, lit: &literal{t: Datetime, tm: c.opt.Now.Add(-time.Duration(d) * time.Microsecond)}}
		}},
		"datetime": {"datetime(2026-01-31T12:00:00Z)", 1, 1, func(c *compiler, x call, args []val) val {
			if l := args[0].lit; l != nil {
				if l.t == String {
					t, err := parseTime(l.s)
					if err != nil {
						fail(l.position(), "Example: datetime(2026-01-31T12:00:00Z)", "%s is not a date.", strconv.Quote(short(l.s)))
					}
					return val{t: Datetime, lit: &literal{t: Datetime, tm: t}}
				}
				if l.t == Datetime {
					return args[0]
				}
			}
			return val{t: Datetime, sql: c.datetime(args[0], x.args[0].position())}
		}},
		"bin": {"bin(_time, 5m)", 2, 2, func(c *compiler, x call, args []val) val {
			return c.bin(args[0], args[1], x)
		}},
		"bin_auto": {"bin_auto(_time)", 1, 1, func(c *compiler, x call, args []val) val {
			w := autoBucket(c.opt.End.Sub(c.opt.Start))
			return c.bin(args[0], val{t: Timespan, lit: &literal{t: Timespan, i: w.Microseconds()}}, x)
		}},
		"format_datetime": {"format_datetime(_time, \"yyyy-MM-dd HH:mm\")", 2, 2, func(c *compiler, x call, args []val) val {
			if args[1].lit == nil || args[1].t != String || args[1].lit.s == "" {
				fail(x.args[1].position(), `Example: format_datetime(_time, "yyyy-MM-dd HH:mm")`, "The format must be constant text.")
			}
			return val{t: String, sql: "strftime(" + c.datetime(args[0], x.args[0].position()) + ", " + c.param(strftimeFormat(args[1].lit.s)) + ")"}
		}},
		"startofday":   timePart("startofday", "date_trunc('day', %)", Datetime),
		"startofhour":  timePart("startofhour", "date_trunc('hour', %)", Datetime),
		"startofweek":  timePart("startofweek", "CAST(date_trunc('day', %) - to_days(CAST(dayofweek(%) AS INTEGER)) AS TIMESTAMP)", Datetime),
		"startofmonth": timePart("startofmonth", "CAST(date_trunc('month', %) AS TIMESTAMP)", Datetime),
		"hour":         timePart("hour", "hour(%)", Long),
		"dayofweek":    timePart("dayofweek", "dayofweek(%)", Long), // 0 = Sunday

		"tolower": textFunc("tolower(text)", 1, String, func(a []string) string { return "lower(" + a[0] + ")" }),
		"toupper": textFunc("toupper(text)", 1, String, func(a []string) string { return "upper(" + a[0] + ")" }),
		"strlen":  textFunc("strlen(text)", 1, Long, func(a []string) string { return "length(" + a[0] + ")" }),
		"trim": {`trim(text) or trim(regex, text)`, 1, 2, func(c *compiler, x call, args []val) val {
			if len(args) == 1 {
				return val{t: String, sql: "trim(" + c.text(args[0]) + ", e' \\t\\n\\r')"}
			}
			re := c.constantRegex(args[0], x.args[0].position(), "^(?:%)+|(?:%)+$")
			return val{t: String, sql: "regexp_replace(" + c.text(args[1]) + ", " + re + ", '', 'g')"}
		}},
		"substring": {"substring(text, start, length)", 2, 3, func(c *compiler, x call, args []val) val {
			start := c.convert(args[1], Long)
			s := "substring(" + c.text(args[0]) + ", greatest(" + c.value(start) + ", 0) + 1"
			if len(args) == 3 {
				s += ", greatest(" + c.value(c.convert(args[2], Long)) + ", 0)"
			}
			return val{t: String, sql: s + ")"}
		}},
		"strcat": {"strcat(a, b, ...)", 1, 64, func(c *compiler, x call, args []val) val {
			parts, sizes := make([]string, len(args)), make([]string, len(args))
			for i, a := range args {
				parts[i] = c.text(a)
				sizes[i] = "coalesce(strlen(" + parts[i] + "), 0)"
			}
			// Null counts as empty text.
			return val{t: String, sql: bounded(strings.Join(sizes, " + "), "concat("+strings.Join(parts, ", ")+")")}
		}},
		"split": {`split(text, ",")`, 2, 3, func(c *compiler, x call, args []val) val {
			s := c.text(args[0])
			// The JSON list needs up to four bytes for each one of the text.
			v := val{t: Dynamic, sql: bounded("strlen("+s+") * 4", "CAST(to_json(string_split("+s+", "+c.text(args[1])+")) AS VARCHAR)")}
			if len(args) == 3 {
				l := args[2].lit
				if l == nil || l.t != Long || l.i < 0 {
					fail(x.args[2].position(), `Example: split(path, "/", 1)`, "The position must be a whole number.")
				}
				return c.member(v, []step{{index: int(min(l.i, 1<<20)), isIndex: true}}, x.position())
			}
			return v
		}},
		"replace_string": textFunc("replace_string(text, old, new)", 3, String, func(a []string) string {
			// The text that is left without the old parts tells how many there are.
			count := "(strlen(" + a[0] + ") - strlen(replace(" + a[0] + ", " + a[1] + ", ''))) // greatest(strlen(" + a[1] + "), 1)"
			return bounded("strlen("+a[0]+") + "+count+" * strlen("+a[2]+")", "replace("+strings.Join(a, ", ")+")")
		}),
		"replace_regex": {`replace_regex(text, "\d+", "N")`, 3, 3, func(c *compiler, x call, args []val) val {
			s, by := c.text(args[0]), c.text(args[2])
			// Counting matches costs as much as replacing them, so assume one for every four bytes.
			// In the worst case, one at every byte, the result has four times the limit.
			size := "strlen(" + s + ") + (strlen(" + s + ") + 1) * strlen(" + by + ") // 4"
			return val{t: String, sql: bounded(size, "regexp_replace("+s+", "+c.constantRegex(args[1], x.args[1].position(), "%")+", "+by+", 'g')")}
		}},
		"extract": {`extract("user=(\w+)", 1, message)`, 3, 3, func(c *compiler, x call, args []val) val {
			g := args[1].lit
			if g == nil || g.t != Long || g.i < 0 || g.i > 9 {
				fail(x.args[1].position(), `Example: extract("user=(\w+)", 1, message)`, "The group must be a number from 0 to 9.")
			}
			re := c.constantRegex(args[0], x.args[0].position(), "%")
			if n := groupCount(args[0].lit.s); int(g.i) > n {
				fail(x.args[1].position(), "Add parentheses around the part you want, or use group 0 for the whole match.", "The regex has %d groups.", n)
			}
			return val{t: String, sql: "nullif(regexp_extract(" + c.text(args[2]) + ", " + re + ", " + strconv.Itoa(int(g.i)) + "), '')"}
		}},
		"url_host": textFunc("url_host(url)", 1, String, func(a []string) string {
			return `nullif(lower(regexp_extract(` + a[0] + `, '^(?:[a-zA-Z][a-zA-Z0-9+.-]*:)?//(?:[^/?#@]*@)?(\[[^\]]*\]|[^/?#:]*)', 1)), '')`
		}),
		"hash": {"hash(x) or hash(x, buckets)", 1, 2, func(c *compiler, x call, args []val) val {
			h := "CAST(hash(" + c.text(args[0]) + ") >> 1 AS BIGINT)"
			if len(args) == 2 {
				h = "(" + h + " % nullif(" + c.value(c.convert(args[1], Long)) + ", 0))"
			}
			return val{t: Long, sql: h}
		}},

		"coalesce": {"coalesce(a, b, ...)", 1, 64, func(c *compiler, x call, args []val) val {
			vs, t := c.unify(args)
			return val{t: t, sql: "coalesce(" + strings.Join(vs, ", ") + ")"}
		}},
		"iff": iffFunc, "iif": iffFunc,
		"case": {"case(condition, value, ..., default)", 3, 99, func(c *compiler, x call, args []val) val {
			if len(args)%2 == 0 {
				fail(x.position(), `Example: case(http.status >= 500, "server", http.status >= 400, "client", "ok")`, "case needs a default as its last argument.")
			}
			var conds []string
			var vals []val
			for i := 0; i+1 < len(args); i += 2 {
				conds, vals = append(conds, c.condOf(args[i], x.args[i].position())), append(vals, args[i+1])
			}
			return c.choose(conds, append(vals, args[len(args)-1]))
		}},
		"isnull":     {"isnull(x)", 1, 1, func(c *compiler, x call, args []val) val { return val{t: Bool, sql: c.isNull(args[0])} }},
		"isnotnull":  {"isnotnull(x)", 1, 1, func(c *compiler, x call, args []val) val { return val{t: Bool, sql: "NOT " + c.isNull(args[0])} }},
		"isempty":    emptyTest("isempty", false),
		"isnotempty": emptyTest("isnotempty", true),
		"not": {"not(condition)", 1, 1, func(c *compiler, x call, args []val) val {
			return val{t: Bool, sql: "NOT coalesce(" + c.condOf(args[0], x.args[0].position()) + ", false)"}
		}},

		"tostring": convertFunc("tostring", String), "toint": convertFunc("toint", Long), "tolong": convertFunc("tolong", Long),
		"toreal": convertFunc("toreal", Real), "todouble": convertFunc("todouble", Real), "tobool": convertFunc("tobool", Bool),
		"todatetime": convertFunc("todatetime", Datetime),
		"todynamic":  {"todynamic(text)", 1, 1, parseJSON}, "parse_json": {"parse_json(text)", 1, 1, parseJSON},

		"round": {"round(x, digits)", 1, 2, func(c *compiler, x call, args []val) val {
			digits := int64(0)
			if len(args) == 2 {
				l := args[1].lit
				if l == nil || l.t != Long || l.i < -15 || l.i > 15 {
					fail(x.args[1].position(), "Example: round(x, 2)", "digits must be a whole number from -15 to 15.")
				}
				digits = l.i
			}
			return val{t: Real, sql: "round(CAST(" + c.number(args[0]) + " AS DOUBLE), " + strconv.Itoa(int(digits)) + ")"}
		}},
		"abs": {"abs(x)", 1, 1, func(c *compiler, x call, args []val) val {
			if args[0].t == Timespan {
				return val{t: Timespan, sql: "abs(" + c.value(args[0]) + ")"}
			}
			return val{t: numberType(args[0]), sql: "abs(" + c.number(args[0]) + ")"}
		}},
		"floor": roundFunc("floor"), "ceiling": roundFunc("ceiling"),
		"log10": numFunc("log10"), "log2": numFunc("log2"), "log": numFuncSQL("log(x)", "ln(%)"), "exp": numFunc("exp"), "sqrt": numFunc("sqrt"),
		"pow": {"pow(x, y)", 2, 2, func(c *compiler, x call, args []val) val {
			return val{t: Real, sql: "lens_finite(TRY(pow(CAST(" + c.number(args[0]) + " AS DOUBLE), CAST(" + c.number(args[1]) + " AS DOUBLE))))"}
		}},
		"array_length": {"array_length(list)", 1, 1, func(c *compiler, x call, args []val) val {
			j := c.json(args[0])
			return val{t: Long, sql: "CASE WHEN json_type(" + j + ") = 'ARRAY' THEN CAST(json_array_length(" + j + ") AS BIGINT) END"}
		}},
	}
	for n := range functions {
		functionNames = append(functionNames, n)
	}
	for n := range aggregates {
		functionNames = append(functionNames, n)
	}
}

var functionNames []string

var functionSynonyms = map[string]string{
	"if": "iff(condition, then, else)", "ifnull": "coalesce(a, b)", "nvl": "coalesce(a, b)", "concat": "strcat(a, b)", "length": "strlen(text)", "len": "strlen(text)",
	"lower": "tolower(text)", "upper": "toupper(text)", "p95": "percentile(x, 95)", "p99": "percentile(x, 99)", "median": "percentile(x, 50)", "quantile": "percentile(x, 95)",
	"mean": "avg(x)", "count_distinct": "dcount(x)", "distinct_count": "dcount(x)", "uniq": "dcount(x)", "date_trunc": "bin(_time, 1h)", "bucket": "bin(_time, 5m)",
	"time_bucket": "bin(_time, 5m)", "replace": "replace_string(text, old, new)", "regex_extract": `extract("regex", 1, text)`, "ceil": "ceiling(x)",
	"any": "take_any(x)", "stddev": "stdev(x)", "contains": "the operator: message contains \"text\"", "like": "the operator: message contains \"text\"",
	"power": "pow(x, y)", "ln": "log(x)", "timestamp": "datetime(2026-01-31T12:00:00Z)", "date": "startofday(time)",
}

func parseJSON(c *compiler, x call, args []val) val {
	if args[0].t != String && args[0].t != Dynamic {
		return c.convert(args[0], Dynamic)
	}
	// Text that is not JSON gives null, as in Kusto.
	return val{t: Dynamic, sql: "CAST(TRY_CAST(" + c.text(args[0]) + " AS JSON) AS VARCHAR)"}
}

func (c *compiler) call(x call) val {
	f, ok := functions[x.name]
	if !ok {
		if a, agg := aggregates[x.name]; agg && c.inAgg {
			cols := c.aggregateCall(x)
			if len(cols) != 1 {
				fail(x.position(), "Use it as a column of its own.", "`%s` gives several columns. Usage: %s", x.name, a.usage)
			}
			return cols[0].v
		} else if agg {
			fail(x.position(), "Example: summarize "+a.usage+" by service", "`%s` is an aggregate and only works in summarize.", x.name)
		}
		fail(x.position(), suggest(x.name, "function", functionNames, functionSynonyms), "Unknown function `%s`.", short(x.name))
	}
	checkArgs(x, f.usage, f.min, f.max)
	args := make([]val, len(x.args))
	for i, a := range x.args {
		if s, ok := a.(star); ok {
			fail(s.position(), "Usage: "+f.usage, "`*` does not work in %s.", x.name)
		}
		args[i] = c.expr(a)
	}
	return f.build(c, x, args)
}

func checkArgs(x call, usage string, lo, hi int) {
	if n := len(x.args); n < lo || n > hi {
		want := strconv.Itoa(lo)
		if hi > lo {
			want += " to " + strconv.Itoa(hi)
		}
		fail(x.position(), "Usage: "+usage, "%s takes %s arguments, not %d.", x.name, want, n)
	}
}

func (c *compiler) timespan(v val, pos int) int64 {
	if v.lit == nil || v.t != Timespan {
		fail(pos, "Write a duration such as 15m, 1h or 7d.", "Expected a constant duration.")
	}
	return v.lit.i
}

func (c *compiler) constantRegex(v val, pos int, shape string) string {
	if v.lit == nil || v.t != String {
		fail(pos, "Write the regex in quotes.", "Expected a constant regex.")
	}
	checkRegex(v.lit.s, pos)
	return c.param(strings.ReplaceAll(shape, "%", v.lit.s))
}

// unify converts values to one common type.
func (c *compiler) unify(vs []val) ([]string, Type) {
	t := null
	for _, v := range vs {
		switch {
		case v.t == null || v.t == t:
		case t == null:
			t = v.t
		case t == Long && v.t == Real || t == Real && v.t == Long:
			t = Real
		default:
			t = Dynamic
		}
	}
	out := make([]string, len(vs))
	for i, v := range vs {
		switch {
		case v.t == null:
			out[i] = "NULL"
		case t == Dynamic:
			out[i] = c.json(v)
		case t == Real:
			out[i] = "CAST(" + c.number(v) + " AS DOUBLE)"
		default:
			out[i] = c.value(v)
		}
	}
	return out, t
}

func (c *compiler) choose(conds []string, vals []val) val {
	vs, t := c.unify(vals)
	var b strings.Builder
	b.WriteString("CASE")
	for i, cond := range conds {
		b.WriteString(" WHEN " + cond + " THEN " + vs[i])
	}
	b.WriteString(" ELSE " + vs[len(vs)-1] + " END")
	return val{t: t, sql: b.String()}
}

func (c *compiler) bin(v, w val, x call) val {
	pos := x.args[0].position()
	if w.lit != nil && w.t == Timespan {
		if w.lit.i <= 0 {
			fail(x.args[1].position(), "Example: bin(_time, 5m)", "The width must be greater than 0.")
		}
		if v.t == Timespan {
			p := c.param(w.lit.i)
			return val{t: Timespan, sql: "(" + c.value(v) + " // " + p + " * " + p + ")"}
		}
		out := val{t: Datetime}
		if v.core == "_time" {
			out.bucket = time.Duration(w.lit.i) * time.Microsecond
		}
		p := c.param(w.lit.i)
		out.sql = "make_timestamp(CAST(floor(epoch_us(" + c.datetime(v, pos) + ") / " + p + ") AS BIGINT) * " + p + ")"
		return out
	}
	if v.t == Datetime || w.t == Timespan {
		fail(x.position(), "Example: bin(_time, 5m)", "A time needs a constant duration as its width.")
	}
	if w.lit == nil || w.t != Long && w.t != Real || litFloat(w.lit) <= 0 {
		fail(x.position(), "Example: bin(duration_ms, 100)", "The width must be a constant number greater than 0.")
	}
	n := c.number(v)
	p := c.param(litFloat(w.lit))
	s := "floor(" + n + " / " + p + ") * " + p
	if v.t == Long && w.t == Long {
		return val{t: Long, sql: "CAST(" + s + " AS BIGINT)"}
	}
	return val{t: Real, sql: "(" + s + ")"}
}

var autoWidths = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 15 * time.Second, 30 * time.Second,
	time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute,
	time.Hour, 2 * time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour, 48 * time.Hour, 7 * 24 * time.Hour}

// autoBucket picks a round width that cuts the range into at most 60 buckets.
func autoBucket(r time.Duration) time.Duration {
	for _, w := range autoWidths {
		if r <= 60*w {
			return w
		}
	}
	return 30 * 24 * time.Hour
}

var formatTokens = []struct{ from, to string }{
	{"yyyy", "%Y"}, {"yy", "%y"}, {"MMMM", "%B"}, {"MMM", "%b"}, {"MM", "%m"}, {"M", "%-m"}, {"dddd", "%A"}, {"ddd", "%a"}, {"dd", "%d"}, {"d", "%-d"},
	{"HH", "%H"}, {"H", "%-H"}, {"hh", "%I"}, {"h", "%-I"}, {"mm", "%M"}, {"m", "%-M"}, {"ss", "%S"}, {"s", "%-S"}, {"ffffff", "%f"}, {"fff", "%g"}, {"tt", "%p"},
}

// strftimeFormat translates a .NET style format, as used by Kusto.
func strftimeFormat(f string) string {
	var b strings.Builder
next:
	for f != "" {
		for _, t := range formatTokens {
			if strings.HasPrefix(f, t.from) {
				b.WriteString(t.to)
				f = f[len(t.from):]
				continue next
			}
		}
		if f[0] == '%' {
			b.WriteByte('%')
		}
		b.WriteByte(f[0])
		f = f[1:]
	}
	return b.String()
}
