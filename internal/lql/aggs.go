package lql

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

type aggregate struct {
	usage    string
	min, max int
	build    func(c *compiler, x call, args []val) []column
}

// one names a single result "<function>_<field>", as Kusto does.
func one(x call, v val) []column {
	name := x.name + "_"
	if len(x.args) > 0 {
		if r, ok := x.args[0].(ref); ok {
			name += r.name()
		}
	}
	return []column{{name, v}}
}

func numericAgg(name, sql string, keepLong bool) aggregate {
	return aggregate{name + "(duration_ms)", 1, 1, func(c *compiler, x call, args []val) []column {
		return one(x, c.reduce(args[0], sql, keepLong, "", x))
	}}
}

// reduce applies an aggregate over numbers. Durations stay durations.
func (c *compiler) reduce(v val, sql string, keepLong bool, filter string, x call) val {
	put := func(s string) string { return strings.ReplaceAll(sql, "%", s) + filter }
	switch {
	case v.t == Datetime:
		fail(x.position(), "Use min, max or arg_max for times.", "%s does not work on times.", x.name)
	case v.t == Timespan:
		return val{t: Timespan, sql: "CAST(" + put(c.value(v)) + " AS BIGINT)"}
	case keepLong && v.t == Long:
		return val{t: Long, sql: "TRY_CAST(" + put(c.value(v)) + " AS BIGINT)"}
	}
	return val{t: Real, sql: put("CAST(" + c.number(v) + " AS DOUBLE)")}
}

func filterFrom(cond string) string { return " FILTER (WHERE " + cond + ")" }

func extremeAgg(name string) aggregate {
	return aggregate{name + "(duration_ms)", 1, 1, func(c *compiler, x call, args []val) []column {
		v := args[0]
		if v.t != Dynamic {
			return one(x, val{t: v.t, sql: name + "(" + c.value(v) + ")"})
		}
		// Mixed values: numbers win over text.
		return one(x, val{t: Dynamic, sql: "coalesce(lens_real(" + name + "(" + c.number(v) + ")), CAST(to_json(" + name + "(" + c.text(v) + ")) AS VARCHAR))"})
	}}
}

func argAgg(name, value string) aggregate {
	return aggregate{name + "(_time, message)", 2, 30, func(c *compiler, x call, args []val) []column {
		out := []column{{defaultName(x.args[0]), extremeAgg(value).build(c, x, args)[0].v}}
		var taken []column
		for i, a := range x.args[1:] {
			if _, ok := a.(star); !ok {
				taken = append(taken, column{defaultName(a), args[i+1]})
				continue
			}
			for _, col := range c.cols {
				if col.name != out[0].name {
					taken = append(taken, col)
				}
			}
			if c.open && c.find("attrs") < 0 {
				taken = append(taken, column{"attrs", val{t: Dynamic, all: true, flat: true}})
			}
		}
		by := c.value(args[0])
		if args[0].t == Dynamic {
			by = c.number(args[0])
		}
		// Whole rows travel in a struct so that nulls in one field cannot mix two events.
		fields := make([]string, len(taken))
		for i, col := range taken {
			if col.v.t == null {
				col.v = val{t: Dynamic, sql: "NULL::VARCHAR"}
			}
			fields[i] = "v" + strconv.Itoa(i) + " := " + c.value(col.v)
		}
		row := name + "(struct_pack(" + strings.Join(fields, ", ") + "), " + by + ")"
		for i, col := range taken {
			t := col.v.t
			if t == null {
				t = Dynamic
			}
			out = append(out, column{col.name, val{t: t, sql: "(" + row + ").v" + strconv.Itoa(i), flat: col.v.flat}})
		}
		return out
	}}
}

const maxCollected = 1000

func (c *compiler) collected(x call, args []val, fallback int64) string {
	n := fallback
	if len(args) == 2 {
		l := args[1].lit
		if l == nil || l.t != Long || l.i < 1 || l.i > 10*maxCollected {
			fail(x.args[1].position(), "Use a whole number from 1 to 10000.", "The size limit is not valid.")
		}
		n = l.i
	}
	return strconv.FormatInt(n, 10)
}

// ListTooLong is the message DuckDB raises when an aggregate would build too large a list.
const ListTooLong = "lens_list_too_long"

const maxListText = 4 << 20

// jsonList joins the first n items. The size is checked first, because the joined text lives
// outside DuckDB's memory limit and then again in the answer.
func jsonList(list, n string) string {
	list = "list_slice(" + list + ", 1, " + n + ")"
	return "CASE WHEN list_sum(list_transform(" + list + ", lambda v: strlen(v))) > " + strconv.Itoa(maxListText) +
		" THEN error('" + ListTooLong + "') ELSE '[' || coalesce(array_to_string(" + list + ", ','), '') || ']' END"
}

func (c *compiler) percentile(v val, x call, i int) val {
	p := c.percent(x.args[i])
	return c.reduce(v, "quantile_cont(%, "+strconv.FormatFloat(p/100, 'f', -1, 64)+")", false, "", x)
}

func (c *compiler) percent(x expr) float64 {
	l, ok := x.(literal)
	if !ok || l.t != Long && l.t != Real || litFloat(&l) < 0 || litFloat(&l) > 100 {
		fail(x.position(), "Example: percentile(duration_ms, 95)", "The percentile must be a number from 0 to 100.")
	}
	return litFloat(&l)
}

var aggregates map[string]aggregate

func init() {
	filtered := func(name, sql string, keepLong bool) aggregate {
		return aggregate{name + "(duration_ms, level == \"error\")", 2, 2, func(c *compiler, x call, args []val) []column {
			return one(x, c.reduce(args[0], sql, keepLong, filterFrom(c.condOf(args[1], x.args[1].position())), x))
		}}
	}
	aggregates = map[string]aggregate{
		"count": {"count()", 0, 0, func(c *compiler, x call, args []val) []column {
			return one(x, val{t: Long, sql: "count(*)"})
		}},
		"countif": {`countif(level == "error")`, 1, 1, func(c *compiler, x call, args []val) []column {
			return []column{{"countif_", val{t: Long, sql: "count(*)" + filterFrom(c.condOf(args[0], x.args[0].position()))}}}
		}},
		"sum": numericAgg("sum", "sum(%)", true), "avg": numericAgg("avg", "avg(%)", false), "stdev": numericAgg("stdev", "stddev_samp(%)", false),
		"sumif": filtered("sumif", "sum(%)", true), "avgif": filtered("avgif", "avg(%)", false),
		"min": extremeAgg("min"), "max": extremeAgg("max"),
		"dcount": {"dcount(user_id)", 1, 1, func(c *compiler, x call, args []val) []column {
			return one(x, val{t: Long, sql: "count(DISTINCT hash(" + c.value(args[0]) + "))" + filterFrom(c.value(args[0])+" IS NOT NULL")})
		}},
		"dcountif": {`dcountif(user_id, level == "error")`, 2, 2, func(c *compiler, x call, args []val) []column {
			cond := c.value(args[0]) + " IS NOT NULL AND " + c.condOf(args[1], x.args[1].position())
			return one(x, val{t: Long, sql: "count(DISTINCT hash(" + c.value(args[0]) + "))" + filterFrom(cond)})
		}},
		"percentile": {"percentile(duration_ms, 95)", 2, 2, func(c *compiler, x call, args []val) []column {
			out := one(x, c.percentile(args[0], x, 1))
			out[0].name += "_" + percentName(c.percent(x.args[1]))
			return out
		}},
		"percentiles": {"percentiles(duration_ms, 50, 95, 99)", 2, 20, func(c *compiler, x call, args []val) []column {
			var out []column
			for i := 1; i < len(x.args); i++ {
				col := one(call{name: "percentile", args: x.args}, c.percentile(args[0], x, i))[0]
				col.name += "_" + percentName(c.percent(x.args[i]))
				out = append(out, col)
			}
			return out
		}},
		"make_set": {"make_set(service)", 1, 2, func(c *compiler, x call, args []val) []column {
			j := c.json(args[0])
			list := "list_sort(list(DISTINCT " + j + ")" + filterFrom(j+" IS NOT NULL") + ")"
			return []column{{"set_" + strings.TrimPrefix(one(x, val{})[0].name, "make_set_"), val{t: Dynamic, sql: jsonList(list, c.collected(x, args, maxCollected))}}}
		}},
		"make_list": {"make_list(message)", 1, 2, func(c *compiler, x call, args []val) []column {
			j := c.json(args[0])
			order := ""
			if c.ordered {
				order = c.orderBy()
			} else if c.rows {
				order = " ORDER BY _time"
			}
			list := "list(" + j + order + ")" + filterFrom(j+" IS NOT NULL")
			return []column{{"list_" + strings.TrimPrefix(one(x, val{})[0].name, "make_list_"), val{t: Dynamic, sql: jsonList(list, c.collected(x, args, maxCollected))}}}
		}},
		"arg_max": argAgg("arg_max", "max"), "arg_min": argAgg("arg_min", "min"),
		"take_any": {"take_any(message)", 1, 1, func(c *compiler, x call, args []val) []column {
			return []column{{defaultName(x.args[0]), val{t: args[0].t, sql: "any_value(" + c.value(args[0]) + ")", flat: args[0].flat}}}
		}},
		"topk": {"topk(path, 5)", 1, 2, func(c *compiler, x call, args []val) []column {
			j := c.json(args[0])
			entries := "map_entries(histogram(" + j + ")" + filterFrom(j+" IS NOT NULL") + ")"
			ranked := "list_reverse_sort(list_transform(" + entries + ", lambda e: struct_pack(n := e.value, v := e.key)))"
			top := "list_transform(list_slice(" + ranked + ", 1, " + c.collected(x, args, 10) + "), lambda e: '{\"value\":' || e.v || ',\"count\":' || e.n || '}')"
			return one(x, val{t: Dynamic, sql: jsonList(top, strconv.Itoa(10*maxCollected))})
		}},
		"rate": {"rate() by bin(_time, 1m)", 0, 1, func(c *compiler, x call, args []val) []column {
			d := c.bucket
			if d == 0 {
				d = c.plan.End.Sub(c.plan.Start)
			}
			secs := strconv.FormatFloat(max(d, time.Millisecond).Seconds(), 'f', -1, 64)
			if len(args) == 0 {
				return one(x, val{t: Real, sql: "(count(*) / " + secs + "::DOUBLE)"})
			}
			return one(x, val{t: Real, sql: "(sum(CAST(" + c.number(args[0]) + " AS DOUBLE)) / " + secs + "::DOUBLE)"})
		}},
	}
}

func percentName(p float64) string {
	return strings.ReplaceAll(strconv.FormatFloat(p, 'f', -1, 64), ".", "_")
}

// aggregateCall compiles an aggregate. Its arguments see the rows before grouping.
func (c *compiler) aggregateCall(x call) []column {
	a := aggregates[x.name]
	if x.name == "count" && len(x.args) == 1 {
		if _, ok := x.args[0].(star); !ok {
			fail(x.position(), "Use countif(isnotnull(field)) to count events that have a field.", "count takes no arguments.")
		}
		x.args = nil
	}
	checkArgs(x, a.usage, a.min, a.max)
	c.inAgg = false
	args := make([]val, len(x.args))
	for i, y := range x.args {
		if s, ok := y.(star); ok {
			if i == 0 || x.name != "arg_max" && x.name != "arg_min" {
				fail(s.position(), "Usage: "+a.usage, "`*` does not work here.")
			}
			continue
		}
		args[i] = c.expr(y)
	}
	out := a.build(c, x, args)
	c.inAgg = true
	return out
}

func (c *compiler) summarize(o opSummarize) {
	var by []val
	var names []string
	var out []column
	for _, n := range o.by {
		if len(n.names) > 1 {
			fail(int(n.at), "Example: by service, minute = bin(_time, 1m)", "A group has one name.")
		}
		v := c.expr(n.x)
		if v.t == null {
			v = val{t: Dynamic, sql: "NULL::VARCHAR"}
		}
		name := defaultName(n.x)
		if len(n.names) > 0 {
			name = n.names[0]
		}
		name = c.uniqueName(name, out)
		out = append(out, column{name: name})
		by, names = append(by, v), append(names, name)
	}
	c.bucket = 0
	for _, v := range by {
		if v.bucket > 0 && c.bucket == 0 {
			c.bucket = v.bucket
		}
	}
	by = c.materialize(by)
	var sel, groups []string
	out = out[:0]
	for i, v := range by {
		n := c.newName()
		sel = append(sel, c.value(v)+" AS "+n)
		groups = append(groups, strconv.Itoa(i+1))
		out = append(out, column{names[i], val{t: v.t, sql: n, flat: v.flat, bucket: v.bucket}})
	}
	for _, n := range o.aggs {
		cols := c.aggregated(n)
		if len(n.names) > len(cols) {
			fail(int(n.at), "Give one name per result.", "There are %d names for %d results.", len(n.names), len(cols))
		}
		for i, col := range cols {
			if i < len(n.names) {
				col.name = n.names[i]
				if slices.ContainsFunc(out, func(x column) bool { return x.name == col.name }) {
					fail(int(n.at), "Give each column its own name.", "The column `%s` appears twice.", short(col.name))
				}
			}
			id := c.newName()
			sel = append(sel, col.v.sql+" AS "+id)
			out = append(out, column{c.uniqueName(col.name, out), val{t: col.v.t, sql: id, flat: col.v.flat}})
		}
	}
	if len(out) > maxColumns {
		fail(int(o.at), "Use fewer columns.", "A query can have at most %d columns.", maxColumns)
	}
	tail := ")"
	if len(groups) > 0 {
		tail += " GROUP BY " + strings.Join(groups, ", ")
	}
	c.wrap("SELECT "+strings.Join(sel, ", ")+" FROM (", tail)
	c.cols, c.rows, c.ordered = out, false, false
	c.close()

	// Default order: time ascending when grouped by time, else the first result, largest first.
	c.order = nil
	for _, col := range out[:len(by)] {
		if col.v.t == Datetime {
			c.order = append(c.order, orderKey{col.v.sql, false})
		}
	}
	if len(c.order) == 0 && len(out) > len(by) {
		if t := out[len(by)].v.t; t == Long || t == Real || t == Timespan {
			c.order = append(c.order, orderKey{out[len(by)].v.sql, true})
		}
	}
	for _, col := range out[:len(by)] {
		if col.v.t != Datetime {
			c.order = append(c.order, orderKey{col.v.sql, false})
		}
	}
}

// aggregated compiles one summarize column: an aggregate, or an expression over aggregates.
func (c *compiler) aggregated(n named) []column {
	c.inAgg = true
	defer func() { c.inAgg = false }()
	if x, ok := n.x.(call); ok {
		if _, ok := aggregates[x.name]; ok {
			return c.aggregateCall(x)
		}
	}
	v := c.expr(n.x)
	if v.lit != nil || v.t == null {
		fail(n.x.position(), "Example: summarize count(), avg(duration_ms) by service", "Expected an aggregate but this is a constant.")
	}
	return []column{{defaultName(n.x), v}}
}
