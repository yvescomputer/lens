package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

// TestAgainstNaive runs random queries over random events of mixed types and compares the
// answers with a plain evaluator that keeps the events in a slice. The same queries run while
// the events are in memory, in many segments, in both, merged, and read again after a restart.
// LENS_NAIVE_ROUNDS sets how many sets of events to try.
func TestAgainstNaive(t *testing.T) {
	rounds := 3
	if s := os.Getenv("LENS_NAIVE_ROUNDS"); s != "" {
		rounds, _ = strconv.Atoi(s)
	}
	first := uint64(1)
	if s := os.Getenv("LENS_NAIVE_SEED"); s != "" {
		first, _ = strconv.ParseUint(s, 10, 64)
	}
	for seed := first; seed < first+uint64(rounds); seed++ {
		naiveRound(t, seed)
		if t.Failed() {
			return
		}
	}
}

func naiveRound(t *testing.T, seed uint64) {
	g := &naiveGen{rand.New(rand.NewPCG(seed, 7))}
	events := make([]core.Event, 400)
	for i := range events {
		events[i] = g.event(i)
	}
	var cases []naiveCase
	for range 60 {
		cases = append(cases, g.query(events))
	}
	dir := t.TempDir()
	e := openTest(t, dir)
	check := func(state string, have []core.Event) {
		for _, c := range cases {
			res, err := e.Query(context.Background(), core.QueryRequest{Query: c.q, Start: c.start, End: c.end, Limit: 5000,
				Resolve: func(context.Context, string) (core.DatasetRef, error) { return web, nil }})
			if err != nil && strings.Contains(err.Error(), "This value is") {
				continue // comparing a field that has only numbers with other text is an error
			}
			if err != nil {
				t.Errorf("seed %d, %s\n%s\n%v", seed, state, c.q, err)
				continue
			}
			var in []core.Event
			for _, ev := range have {
				if !ev.Time.Before(c.start) && ev.Time.Before(c.end) {
					in = append(in, ev)
				}
			}
			if got, want := naiveRows(res.Rows), naiveRows(c.eval(in)); !slices.EqualFunc(got, want, sameRow) {
				t.Errorf("seed %d, %s\n%s\n%s to %s\ngot  %.600v\nwant %.600v", seed, state, c.q, c.start, c.end, got, want)
			}
		}
	}
	n := len(events)
	e.mustAppend(t, web, events[:n/2]...)
	check("in memory", events[:n/2])
	e.flushNow(t, web)
	check("in segments", events[:n/2])
	for i := n / 2; i < n; i += n / 8 {
		e.mustAppend(t, web, events[i:i+n/8]...)
		if i < n*3/4 {
			e.flushNow(t, web)
		}
	}
	check("in both", events)
	e.flushNow(t, web)
	for ok := true; ok; {
		var err error
		if ok, err = e.compact(context.Background(), e.datasets[web.ID], t0.AddDate(0, 0, 90)); err != nil {
			t.Fatal(err)
		}
	}
	check("merged", events)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = openTest(t, dir)
	check("after a restart", events)
}

type naiveCase struct {
	q          string
	start, end time.Time
	eval       func([]core.Event) [][]any
}

// naiveRows puts rows in one order, because most queries leave it open.
func naiveRows(rows [][]any) [][]string {
	out := make([][]string, len(rows))
	for i, r := range rows {
		for _, v := range r {
			if tm, ok := v.(time.Time); ok {
				v = tm.UTC().Format(time.RFC3339Nano)
			}
			if f, ok := v.(float64); ok {
				v = json.Number(strconv.FormatFloat(f, 'g', 9, 64)) // sums differ in the last digits
			}
			if n, ok := v.(int64); ok {
				v = json.Number(strconv.FormatFloat(float64(n), 'g', 9, 64))
			}
			b, _ := json.Marshal(v)
			out[i] = append(out[i], string(b))
		}
	}
	slices.SortFunc(out, slices.Compare)
	return out
}

func sameRow(a, b []string) bool {
	return slices.EqualFunc(a, b, func(x, y string) bool {
		if x == y {
			return true
		}
		f, err1 := strconv.ParseFloat(x, 64)
		g, err2 := strconv.ParseFloat(y, 64)
		return err1 == nil && err2 == nil && math.Abs(f-g) <= 1e-7*math.Max(math.Abs(f), math.Abs(g))+1e-9
	})
}

type naiveGen struct{ *rand.Rand }

func oneOf[T any](g *naiveGen, xs ...T) T { return xs[g.IntN(len(xs))] }

func (g *naiveGen) number() any {
	return oneOf[any](g, g.IntN(10), g.IntN(1000)-500, float64(g.IntN(100))/4, 0, -1.5, 1e-7, 2.5e12, int64(9007199254740993), int64(math.MaxInt64))
}

func (g *naiveGen) text() string {
	return oneOf(g, "", "a", "A", "ab", "a.b", "a b", "Zürich", "ZÜRICH", "日本", "it's", `q"u\o`, "%_", "null", "true", "5", "05", "2.5", "1e2", "NaN", "inf", "-3", " 7 ", "x5y", "line\nbreak", "tab\t", "0x10", "1_000", strings.Repeat("long", 30))
}

func (g *naiveGen) any() any {
	switch g.IntN(9) {
	case 0, 1, 2:
		return g.number()
	case 3, 4, 5:
		return g.text()
	case 6:
		return g.IntN(2) == 0
	case 7:
		return []any{g.number(), g.text()}
	}
	return nil
}

// fields that queries use. num holds numbers only, str text only, mix everything.
var naiveFields = []string{"num", "str", "mix", "rare", "o.num", "o.deep.mix", "['odd key'].str", "['a.b~/^$*'].mix", "day2"}

func (g *naiveGen) event(i int) core.Event {
	ev := core.Event{ID: fmt.Sprintf("ev_%06d", i), Level: oneOf(g, "", "info", "warn", "error", "fatal", "debug"), Service: oneOf(g, "", "web", "api", "Web")}
	ev.Message = g.text() + " " + g.text()
	day := time.Duration(g.IntN(4)) * 24 * time.Hour
	ev.Time = t0.Add(day + time.Duration(g.IntN(86400))*time.Second + time.Duration(g.IntN(3)*g.IntN(1e6))*time.Microsecond)
	if g.IntN(10) == 0 {
		ev.Time = ev.Time.Truncate(24 * time.Hour)
	}
	if g.IntN(20) == 0 {
		ev.Time = ev.Time.Add(-time.Microsecond)
	}
	a := map[string]any{}
	put := func(m map[string]any, k string, v any) {
		if g.IntN(4) > 0 {
			m[k] = v
		}
	}
	put(a, "num", g.number())
	put(a, "str", g.text())
	put(a, "mix", g.any())
	if g.IntN(150) == 0 {
		a["rare"] = g.any()
	}
	if ev.Time.Day() == 2 {
		put(a, "day2", g.any())
	}
	o, deep := map[string]any{}, map[string]any{}
	put(o, "num", g.number())
	put(deep, "mix", g.any())
	switch g.IntN(3) {
	case 0: // the same path written in other ways
		for k, v := range deep {
			a["o.deep."+k] = v
		}
	case 1:
		for k, v := range deep {
			o["deep."+k] = v
		}
	default:
		put(o, "deep", deep)
	}
	put(a, "o", o)
	put(a, "odd key", map[string]any{"str": g.text()})
	put(a, "a.b~/^$*", map[string]any{"mix": g.any()})
	ev.Attrs = a
	return ev
}

// value finds a field the way a reader would: down the path, where names may contain dots.
func naiveValue(ev *core.Event, field string) any {
	null := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	switch field {
	case "_id":
		return ev.ID
	case "level":
		return null(ev.Level)
	case "service":
		return null(ev.Service)
	case "message":
		return null(ev.Message)
	}
	field = strings.NewReplacer("['", "", "']", "").Replace(field)
	var find func(m map[string]any, path string) any
	find = func(m map[string]any, path string) any {
		if v, ok := m[path]; ok {
			return v
		}
		for i := range path {
			if path[i] == '.' {
				if sub, ok := m[path[:i]].(map[string]any); ok {
					if v := find(sub, path[i+1:]); v != nil {
						return v
					}
				}
			}
		}
		return nil
	}
	return find(ev.Attrs, field)
}

func naiveText(v any) (string, bool) {
	switch v := v.(type) {
	case nil:
		return "", false
	case string:
		return v, true
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSpace(b.String()), true
}

func naiveNumber(v any) (float64, bool) {
	switch v := v.(type) {
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case float64:
		return v, true
	case string:
		if !regexp.MustCompile(`^\s*[-+]?\d+(\.\d+)?([eE][-+]?\d+)?\s*$`).MatchString(v) {
			return 0, false
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f, err == nil
	}
	return 0, false
}

type naiveCond struct {
	q  string
	ok func(*core.Event) bool
}

func quoteLQL(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`).Replace(s) + `"`
}

func (g *naiveGen) cond(depth int) naiveCond {
	if depth > 0 && g.IntN(2) == 0 {
		a, b := g.cond(depth-1), g.cond(depth-1)
		switch g.IntN(3) {
		case 0:
			return naiveCond{"(" + a.q + " and " + b.q + ")", func(ev *core.Event) bool { return a.ok(ev) && b.ok(ev) }}
		case 1:
			return naiveCond{"(" + a.q + " or " + b.q + ")", func(ev *core.Event) bool { return a.ok(ev) || b.ok(ev) }}
		}
		return naiveCond{"not(" + a.q + ")", func(ev *core.Event) bool { return !a.ok(ev) }}
	}
	f := oneOf(g, append(naiveFields, "message", "service", "num", "mix", "str")...)
	text := func(ev *core.Event) (string, bool) { return naiveText(naiveValue(ev, f)) }
	number := func(ev *core.Event) (float64, bool) { return naiveNumber(naiveValue(ev, f)) }
	is := func(ev *core.Event, lit string) bool {
		if n, ok := number(ev); ok && strings.HasSuffix(f, "num") { // only numbers, so text is read as one
			l, ok := naiveNumber(lit)
			return ok && l == n
		}
		s, ok := text(ev)
		return ok && s == lit
	}
	switch g.IntN(8) {
	case 0, 1: // numbers
		lit := oneOf(g, 0, 5, 2.5, -3, 100, 500, 7, float64(g.IntN(25))/4)
		q := strconv.FormatFloat(lit, 'f', -1, 64)
		op := oneOf(g, "==", "!=", "<", "<=", ">", ">=")
		return naiveCond{f + " " + op + " " + q, func(ev *core.Event) bool {
			n, ok := number(ev)
			switch op {
			case "==":
				return ok && n == lit
			case "!=":
				return !ok || n != lit
			case "<":
				return ok && n < lit
			case "<=":
				return ok && n <= lit
			case ">":
				return ok && n > lit
			}
			return ok && n >= lit
		}}
	case 2:
		lo, hi := float64(g.IntN(20)-5), float64(g.IntN(300))
		return naiveCond{fmt.Sprintf("%s between (%v .. %v)", f, lo, hi), func(ev *core.Event) bool {
			n, ok := number(ev)
			return ok && n >= lo && n <= hi
		}}
	case 3: // text
		lit := g.text()
		op := oneOf(g, "==", "!=", "=~", "!~")
		return naiveCond{f + " " + op + " " + quoteLQL(lit), func(ev *core.Event) bool {
			same := is(ev, lit)
			if strings.Contains(op, "~") {
				s, ok := text(ev)
				same = ok && strings.ToLower(s) == strings.ToLower(lit)
			}
			return same != strings.HasPrefix(op, "!")
		}}
	case 4:
		lit := oneOf(g, "a", "B", "ü", "5", ".", "%", "_", "'", `\`, "true", "long", "本", " ", "1e", "x5")
		op := oneOf(g, "contains", "startswith", "endswith", "has")
		cs, not := g.IntN(2) == 0, g.IntN(3) == 0
		name := op
		if cs {
			name += "_cs"
		}
		if not {
			name = "!" + name
		}
		return naiveCond{f + " " + name + " " + quoteLQL(lit), func(ev *core.Event) bool {
			s, ok := text(ev)
			l := lit
			if !cs {
				s, l = strings.ToLower(s), strings.ToLower(l)
			}
			found := false
			switch op {
			case "contains":
				found = strings.Contains(s, l)
			case "startswith":
				found = strings.HasPrefix(s, l)
			case "endswith":
				found = strings.HasSuffix(s, l)
			case "has":
				edge := `[^\pL\pN]`
				first, last := []rune(l)[0], []rune(l)[len([]rune(l))-1]
				pat := regexp.QuoteMeta(l)
				word := regexp.MustCompile(`[\pL\pN]`)
				if word.MatchString(string(first)) {
					pat = "(?:^|" + edge + ")" + pat
				}
				if word.MatchString(string(last)) {
					pat += "(?:$|" + edge + ")"
				}
				found = regexp.MustCompile(pat).MatchString(s)
			}
			return (ok && found) != not
		}}
	case 5:
		a, b := g.text(), float64(g.IntN(8))
		not := g.IntN(3) == 0
		op := "in"
		if not {
			op = "!in"
		}
		return naiveCond{fmt.Sprintf("%s %s (%s, %v)", f, op, quoteLQL(a), b), func(ev *core.Event) bool {
			n, ok := number(ev)
			return (is(ev, a) || ok && n == b) != not
		}}
	case 6:
		if g.IntN(2) == 0 {
			return naiveCond{"isnull(" + f + ")", func(ev *core.Event) bool { return naiveValue(ev, f) == nil }}
		}
		return naiveCond{"isnotempty(" + f + ")", func(ev *core.Event) bool { s, ok := text(ev); return ok && s != "" }}
	}
	ranks := []string{"trace", "debug", "info", "warn", "error", "fatal"}
	r := 1 + g.IntN(5)
	return naiveCond{fmt.Sprintf("level >= %q", ranks[r]), func(ev *core.Event) bool { return slices.Index(ranks, ev.Level) >= r }}
}

type naiveAgg struct {
	q    string
	eval func([]core.Event) any
}

func (g *naiveGen) agg() naiveAgg {
	f := oneOf(g, naiveFields...)
	numbers := func(evs []core.Event) (out []float64) {
		for i := range evs {
			if n, ok := naiveNumber(naiveValue(&evs[i], f)); ok {
				out = append(out, n)
			}
		}
		slices.Sort(out)
		return out
	}
	sum := func(ns []float64) (s float64) {
		for _, n := range ns {
			s += n
		}
		return s
	}
	or := func(ok bool, v float64) any {
		if !ok {
			return nil
		}
		return v
	}
	c := g.cond(1)
	only := func(evs []core.Event) (out []core.Event) {
		for i := range evs {
			if c.ok(&evs[i]) {
				out = append(out, evs[i])
			}
		}
		return out
	}
	switch g.IntN(10) {
	case 0:
		return naiveAgg{"count()", func(evs []core.Event) any { return int64(len(evs)) }}
	case 1:
		return naiveAgg{"countif(" + c.q + ")", func(evs []core.Event) any { return int64(len(only(evs))) }}
	case 2:
		return naiveAgg{"sum(" + f + ")", func(evs []core.Event) any { ns := numbers(evs); return or(len(ns) > 0, sum(ns)) }}
	case 3:
		return naiveAgg{"avg(" + f + ")", func(evs []core.Event) any {
			ns := numbers(evs)
			return or(len(ns) > 0, sum(ns)/float64(len(ns)))
		}}
	case 4:
		return naiveAgg{"sumif(" + f + ", " + c.q + ")", func(evs []core.Event) any { ns := numbers(only(evs)); return or(len(ns) > 0, sum(ns)) }}
	case 5:
		return naiveAgg{"dcount(" + f + ")", func(evs []core.Event) any {
			set := map[string]bool{}
			for i := range evs {
				if v := naiveValue(&evs[i], f); v != nil {
					b, _ := json.Marshal(v)
					set[string(b)] = true
				}
			}
			return int64(len(set))
		}}
	case 6, 7:
		p := oneOf(g, 0, 1, 50, 90, 95, 99.9, 100.0)
		return naiveAgg{fmt.Sprintf("percentile(%s, %v)", f, p), func(evs []core.Event) any {
			ns := numbers(evs)
			if len(ns) == 0 {
				return nil
			}
			at := p / 100 * float64(len(ns)-1)
			lo := int(at)
			hi := min(lo+1, len(ns)-1)
			return ns[lo] + (ns[hi]-ns[lo])*(at-float64(lo))
		}}
	case 8:
		name := oneOf(g, "min", "max")
		field := oneOf(g, "num", "o.num")
		f = field
		return naiveAgg{name + "(" + field + ")", func(evs []core.Event) any {
			ns := numbers(evs)
			if len(ns) == 0 {
				return nil
			}
			if name == "min" {
				return ns[0]
			}
			return ns[len(ns)-1]
		}}
	}
	name := oneOf(g, "min", "max")
	f = oneOf(g, "str", "['odd key'].str", "service")
	return naiveAgg{name + "(" + f + ")", func(evs []core.Event) any {
		var all []string
		for i := range evs {
			if s, ok := naiveText(naiveValue(&evs[i], f)); ok {
				all = append(all, s)
			}
		}
		if len(all) == 0 {
			return nil
		}
		if name == "min" {
			return slices.Min(all)
		}
		return slices.Max(all)
	}}
}

type naiveKey struct {
	q    string
	eval func(*core.Event) any
}

func (g *naiveGen) key() naiveKey {
	switch g.IntN(4) {
	case 0:
		step := oneOf(g, time.Minute*7, time.Hour, 5*time.Hour, 24*time.Hour, 500*time.Millisecond)
		return naiveKey{"bin(_time, " + strconv.FormatInt(step.Milliseconds(), 10) + "ms)", func(ev *core.Event) any {
			at := ev.Time.UnixMicro()
			return time.UnixMicro(at - at%step.Microseconds()).UTC()
		}}
	case 1:
		step := oneOf(g, 5, 2.5, 100)
		return naiveKey{fmt.Sprintf("bin(num, %v)", step), func(ev *core.Event) any {
			n, ok := naiveNumber(naiveValue(ev, "num"))
			if !ok {
				return nil
			}
			return math.Floor(n/step) * step
		}}
	}
	f := oneOf(g, append(naiveFields, "service", "level")...)
	return naiveKey{f, func(ev *core.Event) any { return naiveValue(ev, f) }}
}

func (g *naiveGen) query(events []core.Event) naiveCase {
	c := g.cond(2)
	out := naiveCase{start: t0.AddDate(0, 0, -30), end: t0.AddDate(0, 0, 30)}
	if g.IntN(2) == 0 { // edges are the exact times of events
		a, b := events[g.IntN(len(events))].Time, events[g.IntN(len(events))].Time
		if b.Before(a) {
			a, b = b, a
		}
		if a.Before(b) {
			out.start, out.end = a, b
		}
	}
	where := func(evs []core.Event) (out []core.Event) {
		for i := range evs {
			if c.ok(&evs[i]) {
				out = append(out, evs[i])
			}
		}
		return out
	}
	q := "web | where " + c.q
	switch g.IntN(4) {
	case 0: // whole values
		f := oneOf(g, naiveFields...)
		out.q = q + " | project _id, _time, " + "x = " + f + ", t = tostring(" + f + "), n = toreal(" + f + ")"
		out.eval = func(evs []core.Event) (rows [][]any) {
			for _, ev := range where(evs) {
				v := naiveValue(&ev, f)
				var text, num any
				if s, ok := naiveText(v); ok {
					text = s
				}
				if n, ok := naiveNumber(v); ok {
					num = n
				}
				rows = append(rows, []any{ev.ID, ev.Time, v, text, num})
			}
			return rows
		}
	case 1: // the first rows of an order
		f := oneOf(g, "num", "str", "_time")
		dir := oneOf(g, "asc", "desc")
		n := 1 + g.IntN(30)
		out.q = fmt.Sprintf("%s | sort by %s %s, _id asc | take %d | project _id", q, f, dir, n)
		out.eval = func(evs []core.Event) (rows [][]any) {
			evs = where(evs)
			slices.SortFunc(evs, func(a, b core.Event) int {
				sign := 1
				if dir == "desc" {
					sign = -1
				}
				if f == "_time" {
					if c := a.Time.Compare(b.Time); c != 0 {
						return c * sign
					}
					return strings.Compare(a.ID, b.ID)
				}
				x, y := naiveValue(&a, f), naiveValue(&b, f)
				switch {
				case x == nil && y == nil:
					return strings.Compare(a.ID, b.ID)
				case x == nil:
					return 1
				case y == nil:
					return -1
				}
				var c int
				if f == "num" {
					p, _ := naiveNumber(x)
					q, _ := naiveNumber(y)
					c = int(max(min(p-q, 1), -1))
					if p != q && c == 0 {
						c = int(math.Copysign(1, p-q))
					}
				} else {
					c = strings.Compare(x.(string), y.(string))
				}
				if c == 0 {
					return strings.Compare(a.ID, b.ID)
				}
				return c * sign
			})
			for _, ev := range evs[:min(n, len(evs))] {
				rows = append(rows, []any{ev.ID})
			}
			return rows
		}
	default:
		var aggs []naiveAgg
		var keys []naiveKey
		for range 1 + g.IntN(3) {
			aggs = append(aggs, g.agg())
		}
		for range g.IntN(3) {
			keys = append(keys, g.key())
		}
		q += " | summarize "
		for i, a := range aggs {
			if i > 0 {
				q += ", "
			}
			q += fmt.Sprintf("a%d = %s", i, a.q)
		}
		for i, k := range keys {
			q += oneOf(g, ", ")
			if i == 0 {
				q = strings.TrimSuffix(q, ", ") + " by "
			}
			q += fmt.Sprintf("k%d = %s", i, k.q)
		}
		out.q = q
		out.eval = func(evs []core.Event) (rows [][]any) {
			groups := map[string][]core.Event{}
			heads := map[string][]any{}
			if len(keys) == 0 {
				groups[""] = nil
			}
			for _, ev := range where(evs) {
				var head []any
				for _, k := range keys {
					head = append(head, k.eval(&ev))
				}
				b, _ := json.Marshal(head)
				id := string(b)
				if len(keys) == 0 {
					id = ""
				}
				groups[id], heads[id] = append(groups[id], ev), head
			}
			for id, evs := range groups {
				row := slices.Clone(heads[id])
				for _, a := range aggs {
					row = append(row, a.eval(evs))
				}
				rows = append(rows, row)
			}
			return rows
		}
	}
	return out
}
