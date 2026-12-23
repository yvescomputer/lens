package lql

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

// bail carries an error out of the recursive compiler.
type bail struct{ err *core.Error }

func fail(pos int, hint, format string, args ...any) {
	panic(bail{errf(pos, hint, format, args...)})
}

// val is a typed SQL expression. Attributes stay symbolic (attr) until their use shows
// which form is needed, and constants stay constants (lit) for folding and pruning.
type val struct {
	t    Type
	sql  string
	lit  *literal
	attr *attribute
	core string // set for an unchanged core column
	flat bool
	all  bool // the attrs column: every attribute of the event

	bucket time.Duration // width, when this is bin(_time, width)
}

type attribute struct{ name, sub string }

type column struct {
	name string
	v    val
}

// orderKey sorts by the SQL expression, nulls last.
type orderKey struct {
	sql  string
	desc bool
}

type compiler struct {
	opt  Options
	plan *Plan

	head, tail string
	params     []any
	accesses   map[Access]int
	next       int // next generated column number
	regexes    int
	unknown    []string // fields that do not exist and have been looked up

	cols    []column
	open    bool // attributes of the event are reachable
	rows    bool // one row per event, so a row locator is valid
	hidden  []string
	order   []orderKey
	ordered bool // order came from the query, not from a default
	limited int  // rows at most, 0 = unknown

	inAgg  bool          // compiling a summarize column outside of an aggregate's arguments
	bucket time.Duration // width of bin(_time) in the current summarize
}

// Compile turns a query into a plan.
func Compile(src string, opt Options) (*Plan, error) {
	q, err := parse(src, opt.Now)
	if err != nil {
		return nil, err
	}
	return build(q, opt)
}

// CompileFilter compiles a bare condition, which may be empty, followed by operators the
// caller wrote, such as "project message | take 10". Without operators the plan returns
// whole events.
func CompileFilter(filter, operators string, opt Options) (*Plan, error) {
	x, err := parseFilter(filter, opt.Now)
	if err != nil {
		return nil, err
	}
	q := &query{}
	if operators != "" {
		if q, err = parse("events | "+operators, opt.Now); err != nil {
			return nil, err
		}
	}
	if x != nil {
		q.ops = append([]op{opWhere{at(x.position()), x}}, q.ops...)
	}
	return build(q, opt)
}

func build(q *query, opt Options) (p *Plan, err error) {
	if opt.Schema == nil {
		opt.Schema = noSchema{}
	}
	if opt.Limit <= 0 {
		opt.Limit = 1000
	}
	c := &compiler{opt: opt, plan: &Plan{Dataset: q.source, Start: opt.Start, End: opt.End}, accesses: map[Access]int{}, open: true, rows: true}
	for _, cc := range CoreColumns {
		c.cols = append(c.cols, column{cc.Name, coreVal(cc)})
	}
	c.order = []orderKey{{"_time", true}, {"_id", true}}
	defer func() {
		if r := recover(); r != nil {
			b, ok := r.(bail)
			if !ok {
				panic(r)
			}
			p, err = nil, b.err
		}
	}()
	for _, o := range q.ops {
		c.op(o)
	}
	c.finish()
	return c.plan, nil
}

func coreVal(cc core.Column) val {
	return val{t: Type(cc.Type), sql: cc.Name, core: cc.Name}
}

func (c *compiler) wrap(head, tail string) {
	if len(c.head)+len(c.tail) > 1<<20 {
		fail(0, "Shorten the query.", "The query is too complex.")
	}
	c.head, c.tail = head+c.head, c.tail+tail
}

// where adds a filter layer.
func (c *compiler) where(cond string) { c.wrap("SELECT * FROM (", ") WHERE "+cond) }

func (c *compiler) newName() string {
	c.next++
	return "c" + strconv.Itoa(c.next)
}

func (c *compiler) param(v any) string {
	c.params = append(c.params, v)
	n := "$" + strconv.Itoa(len(c.params))
	switch v.(type) {
	case string:
		return n + "::VARCHAR"
	case int64:
		return n + "::BIGINT"
	case float64:
		return n + "::DOUBLE"
	case bool:
		return n + "::BOOLEAN"
	}
	panic("lql: unsupported parameter type")
}

// access registers an attribute and returns its source column.
func (c *compiler) access(name, sub string, k Kind) string {
	a := Access{Name: name, Sub: sub, Kind: k}
	i, ok := c.accesses[a]
	if !ok {
		i = len(c.plan.Accesses)
		c.accesses[a] = i
		stored := a
		if k == KindSearch {
			c.param(name)
			stored.Param = len(c.params)
		} else if sub != "" {
			c.param(sub)
			stored.Param = len(c.params)
		}
		c.plan.Accesses = append(c.plan.Accesses, stored)
	}
	return "f" + strconv.Itoa(i)
}

func (c *compiler) find(name string) int {
	return slices.IndexFunc(c.cols, func(x column) bool { return x.name == name })
}

func (c *compiler) set(name string, v val) {
	if i := c.find(name); i >= 0 {
		c.cols[i].v = v
	} else {
		c.cols = append(c.cols, column{name, v})
	}
	if len(c.cols) > maxColumns {
		fail(0, "Use fewer columns.", "A query can have at most %d columns.", maxColumns)
	}
}

func (c *compiler) uniqueName(name string, taken []column) string {
	for i := 0; ; i++ {
		n := name
		if i > 0 {
			n += strconv.Itoa(i)
		}
		if !slices.ContainsFunc(taken, func(x column) bool { return x.name == n }) {
			return n
		}
	}
}

// materialize computes v as a new column, unless it is already a plain column or a constant.
func (c *compiler) materialize(vs []val) []val {
	var defs []string
	out := make([]val, len(vs))
	for i, v := range vs {
		if v.attr != nil || v.lit != nil || v.core != "" || v.all || isIdentifier(v.sql) {
			out[i] = v
			continue
		}
		n := c.newName()
		defs = append(defs, v.sql+" AS "+n)
		v.sql = n
		out[i] = v
	}
	if defs != nil {
		c.wrap("SELECT *, "+strings.Join(defs, ", ")+" FROM (", ")")
	}
	return out
}

func isIdentifier(s string) bool {
	for i := range len(s) {
		if !isIdentPart(s[i]) {
			return false
		}
	}
	return s != "" && isIdentStart(s[0]) && s[0] != '$'
}

func (c *compiler) op(o op) {
	switch o := o.(type) {
	case opWhere:
		c.narrow(o.x)
		c.where(c.cond(o.x))
	case opSearch:
		c.search(o)
	case opExtend:
		c.extend(o.cols)
	case opProject:
		c.project(o)
	case opAway:
		c.away(o.cols)
	case opKeep:
		c.keep(o.cols)
	case opRename:
		c.rename(o.cols)
	case opSummarize:
		c.summarize(o)
	case opCount:
		c.summarize(opSummarize{at: o.at, aggs: []named{{at: o.at, names: []string{"Count"}, x: call{at: o.at, name: "count"}}}})
	case opDistinct:
		c.summarize(opSummarize{at: o.at, by: o.cols})
	case opSort:
		c.sort(o.keys)
	case opTop:
		c.sort(o.keys)
		c.take(o.n)
	case opTake:
		c.take(o.n)
	case opParse:
		c.parse(o)
	default:
		panic(fmt.Sprintf("lql: unknown operator %T", o))
	}
}

func (c *compiler) search(o opSearch) {
	var conds []string
	for _, n := range o.needles {
		low := strings.ToLower(n)
		if c.open && c.rows {
			conds = append(conds, c.access(low, "", KindSearch))
			continue
		}
		var any []string
		p := c.param(low)
		for _, col := range c.cols {
			if !col.v.all {
				any = append(any, "contains(lower("+c.text(col.v)+"), "+p+")")
			}
		}
		conds = append(conds, "coalesce("+strings.Join(any, " OR ")+", false)")
	}
	glue := " OR "
	if o.and {
		glue = " AND "
	}
	c.where(strings.Join(conds, glue))
}

func (c *compiler) extend(cols []named) {
	var names []string
	var vals []val
	for _, n := range cols {
		vs, defaults := c.columns(n)
		for i, v := range vs {
			name := defaults[i]
			if i < len(n.names) {
				name = n.names[i]
			} else if len(n.names) == 0 {
				name = c.uniqueName(name, c.cols)
			}
			names, vals = append(names, name), append(vals, v)
		}
	}
	for i, v := range c.materialize(vals) {
		c.set(names[i], v)
	}
}

// columns evaluates one named expression outside summarize.
func (c *compiler) columns(n named) ([]val, []string) {
	if len(n.names) > 1 {
		fail(int(n.at), "Use name = expression.", "Several names need percentiles or arg_max in summarize.")
	}
	return []val{c.expr(n.x)}, []string{defaultName(n.x)}
}

// defaultName is the name of a column without an explicit one.
func defaultName(x expr) string {
	switch x := x.(type) {
	case ref:
		return x.name()
	case call:
		if (x.name == "bin" || x.name == "bin_auto" || strings.HasPrefix(x.name, "startof")) && len(x.args) > 0 {
			return defaultName(x.args[0])
		}
	}
	return "Column"
}

func (c *compiler) project(o opProject) {
	var names []string
	var vals []val
	taken := []column{}
	for _, n := range o.cols {
		vs, defaults := c.columns(n)
		name := defaults[0]
		if len(n.names) > 0 {
			name = n.names[0]
			if slices.Contains(names, name) {
				fail(int(n.at), "Give each column its own name.", "The column `%s` appears twice.", short(name))
			}
		} else {
			name = c.uniqueName(name, taken)
		}
		taken = append(taken, column{name: name})
		names, vals = append(names, name), append(vals, vs[0])
	}
	c.cols = nil
	for i, v := range c.materialize(vals) {
		c.cols = append(c.cols, column{names[i], v})
	}
	c.close()
}

// close ends direct access to the attributes of the event.
func (c *compiler) close() { c.open, c.hidden = false, nil }

func (c *compiler) away(cols []ref) {
	for _, r := range cols {
		name := r.name()
		if i := c.find(name); i >= 0 {
			c.cols = slices.Delete(slices.Clone(c.cols), i, i+1)
			continue
		}
		if !c.open {
			c.unknownColumn(r)
		}
		if name == "attrs" {
			c.close()
			continue
		}
		c.hidden = append(c.hidden, attrName(name))
	}
	if len(c.cols) == 0 && !c.open {
		fail(cols[0].position(), "Keep at least one column.", "project-away removed every column.")
	}
}

func (c *compiler) keep(cols []ref) {
	var out []column
	for _, r := range cols {
		out = append(out, column{r.name(), c.expr(r)})
	}
	c.cols = out
	c.close()
}

func (c *compiler) rename(cols []named) {
	for _, n := range cols {
		r := n.x.(ref)
		v := c.expr(r)
		if i := c.find(r.name()); i >= 0 {
			if j := c.find(n.names[0]); j >= 0 && j != i {
				fail(int(n.at), "Choose another name, or remove the other column first with project-away.", "There is already a column `%s`.", short(n.names[0]))
			}
			c.cols = slices.Clone(c.cols)
			c.cols[i].name = n.names[0]
			continue
		}
		c.hidden = append(c.hidden, attrName(r.name()))
		c.set(n.names[0], v)
	}
}

func (c *compiler) sort(keys []sortKey) {
	var out []orderKey
	for _, k := range keys {
		if s, ok := k.x.(star); ok {
			fail(s.position(), "Name a field.", "Cannot sort by `*`.")
		}
		v := c.expr(k.x)
		if v.lit != nil {
			fail(k.x.position(), "Name a field.", "Cannot sort by a constant.")
		}
		for _, s := range c.sortSQL(v) {
			out = append(out, orderKey{s, k.desc})
		}
	}
	// Computed keys become columns so that they can be named again by later operators.
	vals := make([]val, len(out))
	for i, k := range out {
		vals[i] = val{sql: k.sql}
	}
	for i, v := range c.materialize(vals) {
		out[i].sql = v.sql
	}
	c.order, c.ordered = out, true
}

// sortSQL returns the expressions that order v: numbers before text for mixed values.
func (c *compiler) sortSQL(v val) []string {
	if v.t == Dynamic {
		return []string{c.number(v), c.text(v)}
	}
	return []string{c.value(v)}
}

func (c *compiler) orderBy() string {
	if len(c.order) == 0 {
		return ""
	}
	parts := make([]string, len(c.order))
	for i, k := range c.order {
		parts[i] = k.sql + " ASC NULLS LAST"
		if k.desc {
			parts[i] = k.sql + " DESC NULLS LAST"
		}
	}
	return " ORDER BY " + strings.Join(parts, ", ")
}

func (c *compiler) take(n int) {
	c.wrap("SELECT * FROM (", ")"+c.orderBy()+" LIMIT "+strconv.Itoa(n))
}

var capturePatterns = map[Type]string{Long: `[-+]?\d+`, Real: `[-+]?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]?\d+)?`, Bool: `(?i:true|false)`}

func (c *compiler) parse(o opParse) {
	src := c.text(c.expr(o.x))
	var re strings.Builder
	re.WriteString("(?s)")
	if len(o.parts) > 0 && !o.parts[0].star {
		re.WriteString("^")
	}
	var captures []parsePart
	for i, p := range o.parts {
		last := i == len(o.parts)-1
		switch {
		case p.star && (i == 0 || last):
		case p.star:
			re.WriteString(".*?")
		case p.lit != "":
			re.WriteString(quoteRegex(p.lit))
		case capturePatterns[p.t] != "":
			captures = append(captures, p)
			re.WriteString("(" + capturePatterns[p.t] + ")")
		case last:
			captures = append(captures, p)
			re.WriteString("(.*)")
		case o.parts[i+1].star: // nothing marks the end, so the capture is one word
			captures = append(captures, p)
			re.WriteString(`(\S*)`)
		default:
			captures = append(captures, p)
			re.WriteString("(.*?)")
		}
	}
	if !o.parts[len(o.parts)-1].star {
		re.WriteString("$")
	}
	pat := c.regex(re.String())
	in, hit := c.newName(), c.newName()
	c.wrap("SELECT *, "+src+" AS "+in+" FROM (", ")")
	c.wrap("SELECT *, regexp_matches("+in+", "+pat+") AS "+hit+" FROM (", ")")
	var vals []val
	for i, p := range captures {
		s := val{t: String, sql: fmt.Sprintf("CASE WHEN %s THEN regexp_extract(%s, %s, %d) END", hit, in, pat, i+1)}
		vals = append(vals, c.convert(s, p.t))
	}
	for i, v := range c.materialize(vals) {
		c.set(captures[i].name, v)
	}
}

// finish adds the output projection, order and limit.
func (c *compiler) finish() {
	p := c.plan
	out := c.cols
	if c.open && c.find("attrs") < 0 {
		out = append(slices.Clone(out), column{"attrs", val{t: Dynamic, all: true, flat: true}})
	}
	exprs := make([]string, len(out))
	for i, col := range out {
		cc := Column{Name: col.name, Type: col.v.t, Flat: col.v.flat}
		switch {
		case col.v.all && c.rows:
			p.Locator, cc.Attrs, cc.Hidden = true, true, c.hidden
			exprs[i] = "_loc"
		case col.v.t == null:
			cc.Type, exprs[i] = Dynamic, "NULL::VARCHAR"
		default:
			exprs[i] = c.value(col.v)
		}
		exprs[i] += " AS o" + strconv.Itoa(i)
		p.Columns = append(p.Columns, cc)
	}
	tail := ")"
	if !c.opt.Raw {
		tail += c.orderBy() + " LIMIT " + strconv.Itoa(c.opt.Limit+1)
	}
	c.wrap("SELECT "+strings.Join(exprs, ", ")+" FROM (", tail)
	if expandedSize(c.head)+expandedSize(c.tail) > maxPlanSQL {
		fail(0, "Shorten the query.", "The query is too complex.")
	}
	p.head, p.tail, p.Args = c.head, c.tail, c.params
}

// narrow shortens the time range from conditions on _time that hold for every result.
func (c *compiler) narrow(x expr) {
	if !c.open || !c.rows {
		return
	}
	i := c.find("_time")
	if i < 0 || c.cols[i].v.core != "_time" {
		return
	}
	isTime := func(x expr) bool { r, ok := x.(ref); return ok && r.name() == "_time" }
	constant := func(x expr) (time.Time, bool) {
		switch x.(type) {
		case ref, star:
			return time.Time{}, false
		}
		v := c.constant(x)
		if v == nil {
			return time.Time{}, false
		}
		if v.t == String {
			t, err := parseTime(v.s)
			return t, err == nil
		}
		return v.tm, v.t == Datetime
	}
	after := func(t time.Time) {
		if t.After(c.plan.Start) {
			c.plan.Start = t
		}
	}
	before := func(t time.Time) {
		if t.Before(c.plan.End) {
			c.plan.End = t
		}
	}
	switch x := x.(type) {
	case logic:
		if x.and {
			for _, y := range x.xs {
				c.narrow(y)
			}
		}
	case between:
		if lo, ok := constant(x.lo); ok && !x.negate && isTime(x.x) {
			after(lo)
			if hi, ok := constant(x.hi); ok {
				before(hi.Add(time.Microsecond))
			}
		}
	case binary:
		op, l, r := x.op, x.l, x.r
		if isTime(r) {
			l, r = r, l
			op = map[string]string{"<": ">", "<=": ">=", ">": "<", ">=": "<=", "==": "=="}[op]
		}
		if !isTime(l) {
			return
		}
		t, ok := constant(r)
		if !ok {
			return
		}
		switch op {
		case ">", ">=":
			after(t)
		case "<":
			before(t)
		case "<=":
			before(t.Add(time.Microsecond))
		case "==":
			after(t)
			before(t.Add(time.Microsecond))
		}
	}
}

// constant evaluates x when it contains no field, without touching the output.
func (c *compiler) constant(x expr) *literal {
	if !isConstant(x) {
		return nil
	}
	probe := &compiler{opt: c.opt, plan: &Plan{}, accesses: map[Access]int{}}
	return probe.expr(x).lit
}

func isConstant(x expr) bool {
	switch x := x.(type) {
	case literal:
		return true
	case unary:
		return isConstant(x.x)
	case binary:
		return isConstant(x.l) && isConstant(x.r)
	case call:
		return x.name == "now" || (x.name == "ago" || x.name == "datetime") && len(x.args) == 1 && isConstant(x.args[0])
	}
	return false
}

// unknownColumn fails, unless the attributes of an event are still there as a column.
func (c *compiler) unknownColumn(r ref) {
	names := make([]string, len(c.cols))
	for i, col := range c.cols {
		names[i] = col.name
	}
	fail(r.position(), suggest(r.name(), "column", names, nil), "Unknown column `%s`.", short(r.name()))
}
