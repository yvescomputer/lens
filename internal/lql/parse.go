package lql

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	maxDepth   = 60  // nesting of parentheses, calls and unary operators
	maxChain   = 200 // operators in one arithmetic chain
	maxOps     = 50
	maxColumns = 300
	maxList    = 2000
	maxTake    = 50000
)

type parser struct {
	toks  []token
	i     int
	depth int
	now   time.Time
}

func parse(src string, now time.Time) (*query, error) {
	toks, err := lex(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks, now: now}
	q := &query{}
	if err := p.source(q); err != nil {
		return nil, err
	}
	for !p.at(tEOF) {
		if !p.peek().is("|") {
			t := p.peek()
			return nil, errf(t.pos, "Separate operators with `|`.", "Expected `|` but found %s.", t.describe())
		}
		p.i++
		if len(q.ops) >= maxOps {
			return nil, errf(p.peek().pos, "Combine some of them.", "A query can have at most %d operators.", maxOps)
		}
		o, err := p.operator()
		if err != nil {
			return nil, err
		}
		q.ops = append(q.ops, o)
	}
	return q, nil
}

// parseFilter parses a bare boolean expression, as used by tail, patterns and compare.
func parseFilter(src string, now time.Time) (expr, error) {
	toks, err := lex(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks, now: now}
	if p.at(tEOF) {
		return nil, nil
	}
	if p.peek().word("where") {
		p.i++
	}
	x, err := p.expr()
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t.kind != tEOF {
		return nil, errf(t.pos, `A filter is one condition, such as level == "error" and http.status >= 500. Use the query endpoint for pipelines.`, "Unexpected %s after the condition.", t.describe())
	}
	return x, nil
}

func (p *parser) peek() token    { return p.toks[p.i] }
func (p *parser) at(k kind) bool { return p.toks[p.i].kind == k }
func (p *parser) after() token   { return p.toks[min(p.i+1, len(p.toks)-1)] }
func (p *parser) next() token {
	t := p.toks[p.i]
	if t.kind != tEOF {
		p.i++
	}
	return t
}

func (p *parser) accept(op string) bool {
	if p.peek().is(op) {
		p.i++
		return true
	}
	return false
}

func (p *parser) expect(op, hint string) error {
	if p.accept(op) {
		return nil
	}
	t := p.peek()
	return errf(t.pos, hint, "Expected `%s` but found %s.", op, t.describe())
}

func (p *parser) source(q *query) error {
	const hint = "Start with the dataset name: ['web'] | where level == \"error\"."
	t := p.next()
	q.sourcePos = t.pos
	switch {
	case t.is("["):
		s := p.next()
		if s.kind != tString {
			return errf(s.pos, hint, "Expected a quoted dataset name but found %s.", s.describe())
		}
		q.source = s.s
		return p.expect("]", hint)
	case t.kind == tIdent:
		// Bare names may contain dashes, which only makes sense here.
		q.source = t.s
		end := t.end
		for p.peek().pos == end && (p.peek().is("-") || p.peek().kind == tIdent || p.peek().kind == tLong) {
			q.source += p.peek().s
			end = p.next().end
		}
		return nil
	case t.kind == tEOF:
		return errAt(t.pos, "The query is empty.", hint)
	}
	return errf(t.pos, hint, "Expected a dataset name but found %s.", t.describe())
}

var operatorNames = []string{"where", "filter", "search", "extend", "project", "project-away", "project-keep", "project-rename",
	"summarize", "count", "distinct", "sort", "order", "top", "take", "limit", "parse"}

var operatorSynonyms = map[string]string{
	"select": "`project`", "group": "`summarize ... by ...`", "stats": "`summarize`", "head": "`take`", "tail": "`sort by _time asc | take 20`",
	"fields": "`project`", "eval": "`extend`", "having": "`where` after `summarize`", "uniq": "`distinct`", "grep": "`search \"text\"`",
	"drop": "`project-away`", "rename": "`project-rename new = old`", "contains": "`where message contains \"text\"`", "sum": "`summarize sum(field)`",
	"avg": "`summarize avg(field)`", "join": "two queries, because `join` is not supported", "union": "two queries, because `union` is not supported",
}

func (p *parser) operator() (op, error) {
	t := p.next()
	pos := at(t.pos)
	switch t.s {
	case "project-away", "project-keep":
		cols, err := p.refs()
		if err != nil {
			return nil, err
		}
		if t.s == "project-keep" {
			return opKeep{pos, cols}, nil
		}
		return opAway{pos, cols}, nil
	case "project-rename":
		cols, err := p.namedList("project-rename new = old", true)
		if err != nil {
			return nil, err
		}
		for _, c := range cols {
			if _, ok := c.x.(ref); !ok || c.names == nil {
				return nil, errAt(int(c.at), "project-rename needs new = old.", "Example: project-rename status = http.status")
			}
		}
		return opRename{pos, cols}, nil
	}
	if t.kind != tIdent {
		return nil, errf(t.pos, suggest("", "operator", operatorNames, nil), "Expected an operator after `|` but found %s.", t.describe())
	}
	switch t.s {
	case "where", "filter":
		x, err := p.expr()
		if err != nil {
			return nil, err
		}
		return opWhere{pos, x}, nil
	case "search":
		return p.search(pos)
	case "extend":
		cols, err := p.namedList("extend name = expression", false)
		return opExtend{pos, cols}, err
	case "project":
		cols, err := p.namedList("project field, name = expression", false)
		return opProject{pos, cols}, err
	case "distinct":
		cols, err := p.namedList("distinct field, field", false)
		return opDistinct{pos, cols}, err
	case "summarize":
		return p.summarize(pos)
	case "count":
		return opCount{pos}, nil
	case "sort", "order":
		if !p.peek().word("by") {
			return nil, errf(p.peek().pos, "Example: sort by _time desc", "Expected `by` but found %s.", p.peek().describe())
		}
		p.i++
		keys, err := p.sortKeys()
		return opSort{pos, keys}, err
	case "top":
		n, err := p.rowCount("top 10 by duration_ms desc")
		if err != nil {
			return nil, err
		}
		if !p.peek().word("by") {
			return nil, errf(p.peek().pos, "Example: top 10 by duration_ms desc", "Expected `by` but found %s.", p.peek().describe())
		}
		p.i++
		keys, err := p.sortKeys()
		return opTop{pos, n, keys}, err
	case "take", "limit":
		n, err := p.rowCount("take 20")
		return opTake{pos, n}, err
	case "parse":
		return p.parseOp(pos)
	}
	return nil, errf(t.pos, suggest(t.s, "operator", operatorNames, operatorSynonyms), "Unknown operator `%s`.", short(t.s))
}

func (p *parser) rowCount(example string) (int, error) {
	t := p.next()
	if t.kind != tLong {
		return 0, errf(t.pos, "Example: "+example, "Expected a whole number of rows but found %s.", t.describe())
	}
	if t.i > maxTake {
		return 0, errf(t.pos, "Take fewer rows, or summarize.", "A query returns at most %d rows.", maxTake)
	}
	return int(t.i), nil
}

func (p *parser) search(pos at) (op, error) {
	o := opSearch{at: pos, and: true}
	for {
		t := p.next()
		if t.kind != tString || t.s == "" {
			return nil, errf(t.pos, `Example: search "timeout"`, "Expected text in quotes but found %s.", t.describe())
		}
		o.needles = append(o.needles, t.s)
		if len(o.needles) > 20 {
			return nil, errAt(t.pos, "search takes at most 20 texts.", `Use where message matches regex "a|b".`)
		}
		and, or := p.peek().word("and"), p.peek().word("or")
		if !and && !or {
			return o, nil
		}
		if len(o.needles) > 1 && and != o.and {
			return nil, errAt(p.peek().pos, "search cannot mix and with or.", "Use two search operators.")
		}
		o.and = and
		p.i++
	}
}

func (p *parser) refs() ([]ref, error) {
	var out []ref
	for {
		x, err := p.expr()
		if err != nil {
			return nil, err
		}
		r, ok := x.(ref)
		if !ok {
			return nil, errAt(x.position(), "Expected a field name.", "List field names separated by commas.")
		}
		out = append(out, r)
		if !p.accept(",") {
			return out, nil
		}
		if len(out) >= maxColumns {
			return nil, tooManyColumns(p.peek().pos)
		}
	}
}

func tooManyColumns(pos int) error {
	return errf(pos, "Use fewer columns.", "An operator takes at most %d columns.", maxColumns)
}

// namedList parses "a, b = expr, (c, d) = expr".
func (p *parser) namedList(example string, requireName bool) ([]named, error) {
	var out []named
	for {
		if t := p.peek(); t.kind == tEOF || t.is("|") || t.is(",") {
			return nil, errf(t.pos, "Example: "+example, "Expected a field or an expression but found %s.", t.describe())
		}
		n, err := p.named()
		if err != nil {
			return nil, err
		}
		if requireName && n.names == nil {
			return nil, errAt(int(n.at), "A name is missing.", "Example: "+example)
		}
		out = append(out, n)
		if !p.accept(",") {
			return out, nil
		}
		if len(out) >= maxColumns {
			return nil, tooManyColumns(p.peek().pos)
		}
	}
}

func (p *parser) named() (named, error) {
	n := named{at: at(p.peek().pos)}
	start := p.i
	if p.peek().is("(") {
		if names, ok := p.tupleNames(); ok {
			n.names = names
		} else {
			p.i = start
		}
	} else if p.at(tIdent) || p.peek().is("[") {
		// "name =" with name being a plain or dotted name, or ['any text'].
		if r, err := p.path(); err == nil && p.accept("=") {
			for _, s := range r.path {
				if s.isIndex {
					return n, errAt(int(r.at), "A column name cannot have an index.", "Example: first = items[0]")
				}
			}
			n.names = []string{r.name()}
		} else {
			p.i = start
		}
	}
	x, err := p.expr()
	if err != nil {
		return n, err
	}
	if p.peek().is("=") {
		return n, errAt(p.peek().pos, "Unexpected `=`.", "Use `name = expression` to name a column and `==` to compare.")
	}
	n.x = x
	return n, nil
}

func (p *parser) tupleNames() ([]string, bool) {
	p.i++
	var names []string
	for p.at(tIdent) {
		names = append(names, p.next().s)
		if p.accept(")") {
			return names, p.accept("=")
		}
		if !p.accept(",") {
			break
		}
	}
	return nil, false
}

func (p *parser) summarize(pos at) (op, error) {
	const example = "summarize count() by service"
	o := opSummarize{at: pos}
	var err error
	if !p.peek().word("by") {
		if o.aggs, err = p.namedList(example, false); err != nil {
			return nil, err
		}
	}
	if p.peek().word("by") {
		p.i++
		if o.by, err = p.namedList(example, false); err != nil {
			return nil, err
		}
	}
	return o, nil
}

func (p *parser) sortKeys() ([]sortKey, error) {
	var out []sortKey
	for {
		x, err := p.expr()
		if err != nil {
			return nil, err
		}
		k := sortKey{x: x, desc: true}
		if p.peek().word("asc") || p.peek().word("desc") {
			k.desc = p.next().word("desc")
		}
		if p.peek().word("nulls") { // accepted for Kusto compatibility; nulls always sort last
			p.i++
			if t := p.next(); !t.word("last") {
				return nil, errAt(t.pos, "Only `nulls last` is supported.", "Nulls always sort last. Remove `nulls first`.")
			}
		}
		out = append(out, k)
		if !p.accept(",") {
			return out, nil
		}
		if len(out) >= 20 {
			return nil, errAt(p.peek().pos, "Too many sort keys.", "Sort by at most 20 expressions.")
		}
	}
}

var parseTypes = map[string]Type{"string": String, "long": Long, "int": Long, "real": Real, "double": Real, "bool": Bool, "datetime": Datetime}

func (p *parser) parseOp(pos at) (op, error) {
	const hint = `Example: parse message with * "user=" user:string " took " ms:long *`
	x, err := p.add()
	if err != nil {
		return nil, err
	}
	if !p.peek().word("with") {
		return nil, errf(p.peek().pos, hint, "Expected `with` but found %s.", p.peek().describe())
	}
	p.i++
	o := opParse{at: pos, x: x}
	captures := 0
	for {
		t := p.peek()
		if t.kind == tEOF || t.is("|") {
			break
		}
		p.i++
		part := parsePart{at: at(t.pos)}
		prev := parsePart{lit: "-"}
		if n := len(o.parts); n > 0 {
			prev = o.parts[n-1]
		}
		switch {
		case t.is("*"):
			part.star = true
		case t.kind == tString && t.s != "":
			part.lit = t.s
		case t.kind == tIdent:
			part.name, part.t = t.s, String
			captures++
			if p.accept(":") {
				ty := p.next()
				typ, ok := parseTypes[ty.s]
				if ty.kind != tIdent || !ok {
					return nil, errf(ty.pos, "Types: string, long, real, bool, datetime.", "Unknown type %s.", ty.describe())
				}
				part.t = typ
			}
		default:
			return nil, errf(t.pos, hint, "Expected `*`, text in quotes or a name but found %s.", t.describe())
		}
		if part.lit == "" && prev.lit == "" && !(part.star && prev.name != "") {
			return nil, errAt(t.pos, "Two captures in a row are ambiguous.", "Put the text between them in quotes. "+hint)
		}
		o.parts = append(o.parts, part)
		if len(o.parts) > 60 {
			return nil, errAt(t.pos, "The parse pattern is too long.", "Use at most 60 parts.")
		}
	}
	if captures == 0 {
		return nil, errAt(p.peek().pos, "The parse pattern captures nothing.", hint)
	}
	return o, nil
}

func (p *parser) enter() error {
	if p.depth++; p.depth > maxDepth {
		return errAt(p.peek().pos, "The expression is nested too deeply.", "Split it with extend.")
	}
	return nil
}

func (p *parser) expr() (expr, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer func() { p.depth-- }()
	return p.chain("or", func() (expr, error) { return p.chain("and", p.notExpr) })
}

func (p *parser) chain(word string, sub func() (expr, error)) (expr, error) {
	x, err := sub()
	if err != nil {
		return nil, err
	}
	xs := []expr{x}
	pos := p.peek().pos
	for p.peek().word(word) {
		p.i++
		y, err := sub()
		if err != nil {
			return nil, err
		}
		xs = append(xs, y)
	}
	if len(xs) == 1 {
		return x, nil
	}
	return logic{at(pos), word == "and", xs}, nil
}

func (p *parser) notExpr() (expr, error) {
	if t := p.peek(); t.word("not") && !p.after().is("(") {
		p.i++
		if err := p.enter(); err != nil {
			return nil, err
		}
		defer func() { p.depth-- }()
		x, err := p.notExpr()
		return not{at(t.pos), x}, err
	}
	return p.comparison()
}

// textOps are the string predicates. Each also exists with a leading "!".
var textOps = []string{"has", "has_cs", "contains", "contains_cs", "startswith", "startswith_cs", "endswith", "endswith_cs"}

var comparisonSynonyms = map[string]string{
	"like": "`contains`, `startswith` or `matches regex`", "ilike": "`contains`", "is": "isnull(field) or isnotnull(field)", "starts_with": "`startswith`",
	"ends_with": "`endswith`", "includes": "`contains`", "match": "`matches regex`", "regex": "`matches regex`", "eq": "`==`", "ne": "`!=`",
}

func (p *parser) comparison() (expr, error) {
	l, err := p.add()
	if err != nil {
		return nil, err
	}
	t := p.peek()
	pos := at(t.pos)
	name := t.s
	switch {
	case t.kind == tOp:
		switch name {
		case "==", "!=", "=~", "!~", "<", "<=", ">", ">=":
			p.i++
			r, err := p.add()
			return binary{pos, name, l, r}, err
		case "=":
			return nil, errAt(t.pos, "`=` does not compare.", "Use `==` for exact text, or `=~` to ignore case.")
		case "<>":
			return nil, errAt(t.pos, "`<>` is not an operator.", "Use `!=`.")
		case "&&", "||":
			return nil, errf(t.pos, "Use `and` and `or`.", "`%s` is not an operator.", name)
		case "!in", "in~", "!in~":
			return p.in(l, strings.HasPrefix(name, "!"), strings.HasSuffix(name, "~"))
		case "!between":
			return p.between(l, true)
		}
		if strings.HasPrefix(name, "!") && len(name) > 1 {
			if slices.Contains(textOps, name[1:]) {
				p.i++
				r, err := p.add()
				return binary{pos, name, l, r}, err
			}
			return nil, errf(t.pos, suggest(name, "operator", negatedOps(), nil), "Unknown operator `%s`.", short(name))
		}
	case t.kind == tIdent:
		switch {
		case name == "in":
			return p.in(l, false, false)
		case name == "between":
			return p.between(l, false)
		case name == "matches":
			p.i++
			if !p.peek().word("regex") {
				return nil, errf(p.peek().pos, `Example: message matches regex "time.?out"`, "Expected `regex` after `matches` but found %s.", p.peek().describe())
			}
			p.i++
			r, err := p.add()
			return binary{pos, "matches regex", l, r}, err
		case name == "has_any" || name == "has_all":
			p.i++
			list, err := p.list()
			return hasList{pos, name == "has_all", l, list}, err
		case slices.Contains(textOps, name):
			p.i++
			r, err := p.add()
			return binary{pos, name, l, r}, err
		case !isClauseWord(t):
			known := append([]string{"in", "between", "matches regex", "has_any", "has_all", "and", "or"}, textOps...)
			return nil, errf(t.pos, suggest(name, "operator", known, comparisonSynonyms), "Expected an operator but found `%s`.", short(name))
		}
	}
	return l, nil
}

func negatedOps() []string {
	out := []string{"!in", "!in~", "!between"}
	for _, o := range textOps {
		out = append(out, "!"+o)
	}
	return out
}

func isClauseWord(t token) bool {
	return slices.ContainsFunc([]string{"and", "or", "by", "asc", "desc", "with", "nulls"}, t.word)
}

func (p *parser) list() ([]expr, error) {
	const hint = `Example: level in ("error", "fatal")`
	if err := p.expect("(", hint); err != nil {
		return nil, err
	}
	var out []expr
	for {
		x, err := p.expr()
		if err != nil {
			return nil, err
		}
		if out = append(out, x); len(out) > maxList {
			return nil, errf(x.position(), "Use matches regex, or split the query.", "A list can have at most %d values.", maxList)
		}
		if !p.accept(",") {
			return out, p.expect(")", hint)
		}
	}
}

func (p *parser) in(l expr, negate, fold bool) (expr, error) {
	pos := at(p.next().pos)
	list, err := p.list()
	return inList{pos, negate, fold, l, list}, err
}

func (p *parser) between(l expr, negate bool) (expr, error) {
	const hint = "Example: http.status between (500 .. 599)"
	pos := at(p.next().pos)
	if err := p.expect("(", hint); err != nil {
		return nil, err
	}
	lo, err := p.add()
	if err != nil {
		return nil, err
	}
	if err := p.expect("..", hint); err != nil {
		return nil, err
	}
	hi, err := p.add()
	if err != nil {
		return nil, err
	}
	return between{pos, negate, l, lo, hi}, p.expect(")", hint)
}

func (p *parser) leftAssoc(ops string, sub func() (expr, error)) (expr, error) {
	x, err := sub()
	for n := 0; err == nil; n++ {
		t := p.peek()
		if t.kind != tOp || len(t.s) != 1 || !strings.Contains(ops, t.s) {
			return x, nil
		}
		if n >= maxChain {
			return nil, errAt(t.pos, "The expression is too long.", "Split it with extend.")
		}
		p.i++
		var y expr
		if y, err = sub(); err == nil {
			x = binary{at(t.pos), t.s, x, y}
		}
	}
	return nil, err
}

func (p *parser) add() (expr, error) { return p.leftAssoc("+-", p.mul) }
func (p *parser) mul() (expr, error) { return p.leftAssoc("*/%", p.unary) }

func (p *parser) unary() (expr, error) {
	t := p.peek()
	if t.is("-") || t.is("+") {
		p.i++
		if err := p.enter(); err != nil {
			return nil, err
		}
		defer func() { p.depth-- }()
		x, err := p.unary()
		if err != nil || t.is("+") {
			return x, err
		}
		if l, ok := x.(literal); ok && (l.t == Long || l.t == Real || l.t == Timespan) {
			l.at, l.i, l.f = at(t.pos), -l.i, -l.f
			return l, nil
		}
		return unary{at(t.pos), x}, nil
	}
	return p.primary()
}

func (p *parser) primary() (expr, error) {
	t := p.peek()
	pos := at(t.pos)
	switch t.kind {
	case tString:
		p.i++
		return literal{at: pos, t: String, s: t.s}, nil
	case tLong:
		p.i++
		return literal{at: pos, t: Long, i: t.i, f: t.f}, nil
	case tReal:
		p.i++
		return literal{at: pos, t: Real, f: t.f}, nil
	case tDuration:
		p.i++
		return literal{at: pos, t: Timespan, i: t.i}, nil
	case tIdent:
		switch t.s {
		case "true", "false":
			p.i++
			return literal{at: pos, t: Bool, b: t.s == "true"}, nil
		case "null":
			p.i++
			return literal{at: pos, t: null}, nil
		}
		if p.after().is("(") {
			return p.call()
		}
		if isClauseWord(t) {
			break
		}
		return p.path()
	case tOp:
		if t.s == "(" {
			p.i++
			x, err := p.expr()
			if err != nil {
				return nil, err
			}
			return x, p.expect(")", "Close the parenthesis.")
		}
		if t.s == "[" {
			return p.path()
		}
		if t.s == "!" {
			return nil, errAt(t.pos, "`!` is not an operator.", "Use not(...), `!=`, or a negated operator such as `!contains`.")
		}
	}
	return nil, errf(t.pos, "", "Expected a value, a field or a function but found %s.", t.describe())
}

func (p *parser) call() (expr, error) {
	name := p.next()
	open := p.next()
	c := call{at: at(name.pos), name: name.s}
	if p.at(tRaw) {
		raw := p.next()
		tm, err := parseTime(raw.s)
		if err != nil {
			return nil, errf(raw.pos, "Example: datetime(2026-01-31T12:00:00Z)", "`%s` is not a date.", short(raw.s))
		}
		c.args = []expr{literal{at: at(raw.pos), t: Datetime, tm: tm}}
		return c, p.expect(")", "Close datetime(...).")
	}
	if !p.accept(")") {
		for {
			if t := p.peek(); t.is("*") {
				p.i++
				c.args = append(c.args, star{at(t.pos)})
			} else {
				x, err := p.expr()
				if err != nil {
					return nil, err
				}
				c.args = append(c.args, x)
			}
			if len(c.args) > 100 {
				return nil, errf(open.pos, "Use fewer.", "%s has too many arguments.", short(name.s))
			}
			if !p.accept(",") {
				break
			}
		}
		if err := p.expect(")", fmt.Sprintf("Close the arguments of %s(...).", short(name.s))); err != nil {
			return nil, err
		}
	}
	if path, err := p.steps(nil); err != nil {
		return nil, err
	} else if len(path) > 0 {
		return member{c.at, c, path}, nil
	}
	return c, nil
}

func (p *parser) path() (ref, error) {
	t := p.peek()
	r := ref{at: at(t.pos)}
	if t.kind == tIdent {
		p.i++
		r.path = []step{{key: t.s}}
	} else if s := p.after(); s.kind != tString {
		return r, errf(s.pos, "Write names with special characters as ['name'].", "Expected a quoted name after `[` but found %s.", s.describe())
	}
	path, err := p.steps(r.path)
	r.path = path
	return r, err
}

func (p *parser) steps(path []step) ([]step, error) {
	for {
		if len(path) > 32 {
			return nil, errAt(p.peek().pos, "The field path is too long.", "Use at most 32 parts.")
		}
		switch {
		case p.peek().is("."):
			p.i++
			t := p.next()
			if t.kind != tIdent {
				return nil, errf(t.pos, "Write names with special characters as ['name'].", "Expected a field name after `.` but found %s.", t.describe())
			}
			path = append(path, step{key: t.s})
		case p.peek().is("["):
			p.i++
			t := p.next()
			switch {
			case t.kind == tString:
				path = append(path, step{key: t.s})
			case t.kind == tLong && t.i < 1<<20:
				path = append(path, step{index: int(t.i), isIndex: true})
			default:
				return nil, errf(t.pos, "Use ['name'] for a key and [0] for a position.", "Expected a quoted name or a position but found %s.", t.describe())
			}
			if err := p.expect("]", "Close the bracket."); err != nil {
				return nil, err
			}
		default:
			return path, nil
		}
	}
}

var timeLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02T15:04Z07:00", "2006-01-02"}

func parseTime(s string) (time.Time, error) {
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			if t.Year() < 1700 || t.Year() > 2250 { // the range every later conversion to nanoseconds supports
				break
			}
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("not a date")
}
