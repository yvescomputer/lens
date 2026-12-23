package lql

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

var update = flag.Bool("update", false, "rewrite testdata/golden.txt")

var testNow = time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)

type fakeSchema map[string]FieldInfo

func (s fakeSchema) Field(name string) (FieldInfo, bool) { f, ok := s[name]; return f, ok }
func (s fakeSchema) Names() []string {
	var out []string
	for n := range s {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

var testSchema = fakeSchema{
	"http.status": {Type: Long}, "http.path": {Type: String}, "http": {Type: Dynamic, Object: true}, "duration_ms": {Type: Real},
	"ok": {Type: Bool}, "user_id": {Type: String}, "tags": {Type: Dynamic}, "mixed": {Type: Dynamic}, "a": {Type: Long}, "b": {Type: String},
}

func testCompile(q string) (*Plan, error) {
	return Compile(q, Options{Now: testNow, Start: testNow.Add(-time.Hour), End: testNow, Schema: testSchema, Limit: 100})
}

// testSource is a table with the columns a plan asks for.
func testSource(p *Plan) string {
	var b strings.Builder
	b.WriteString("SELECT _time, _id, level, service, message, trace_id, span_id")
	if p.Locator {
		b.WriteString(", 7::BIGINT AS _loc")
	}
	if p.Attrs {
		b.WriteString(`, '{"a":1,"http.path":"/x"}' AS attrs`)
	}
	for i, a := range p.Accesses {
		value := map[Kind]string{KindText: "'12'", KindNumber: "12.5::DOUBLE", KindInt: "12::BIGINT", KindBool: "true", KindJSON: `'{"a":[1,"x",null]}'`}[a.Kind]
		if a.Param > 0 {
			value = "$" + strconv.Itoa(a.Param) + "::VARCHAR IS NOT NULL"
			if a.Kind != KindSearch {
				value = "CASE WHEN " + value + " THEN " + map[Kind]string{KindText: "'12'", KindNumber: "12.5::DOUBLE", KindInt: "12::BIGINT", KindBool: "true", KindJSON: "'[1]'"}[a.Kind] + " END"
			}
		}
		fmt.Fprintf(&b, ", %s AS f%d", value, i)
	}
	return b.String() + ` FROM (VALUES
		(TIMESTAMP '2026-01-02 03:04:05', 'a', 'error', 'web', 'GET /x 500 in 12ms', 't1', 's1'),
		(TIMESTAMP '2026-01-02 03:05:05', 'b', NULL, NULL, NULL, NULL, NULL)) AS e(_time, _id, level, service, message, trace_id, span_id)`
}

func openTestDB(tb testing.TB) *sql.DB {
	tb.Helper()
	db, err := sql.Open("duckdb", "")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { db.Close() })
	for _, s := range append([]string{"SET GLOBAL TimeZone = 'UTC'", "SET GLOBAL memory_limit = '1GB'", "SET GLOBAL threads = 2"}, Macros...) {
		if _, err := db.Exec(s); err != nil {
			tb.Fatal(err)
		}
	}
	return db
}

var param = regexp.MustCompile(`\$(\d+)`)

// checkPlan runs a plan and verifies what the compiler promises about its SQL.
func checkPlan(tb testing.TB, db *sql.DB, query string, p *Plan) {
	tb.Helper()
	stmt, args := p.SQL(testSource(p))
	seen := map[string]bool{}
	for _, m := range param.FindAllStringSubmatch(stmt, -1) {
		seen[m[1]] = true
	}
	if len(seen) != len(args) {
		tb.Errorf("%q: %d parameters in the SQL, %d bound\n%s", query, len(seen), len(args), stmt)
	}
	// Apart from the source, every parameter the compiler allocated is used.
	inPlan := map[string]bool{}
	for _, m := range param.FindAllStringSubmatch(p.head+p.tail, -1) {
		inPlan[m[1]] = true
	}
	for _, a := range p.Accesses {
		inPlan[strconv.Itoa(a.Param)] = true
	}
	for i := range p.Args {
		if !inPlan[strconv.Itoa(i+1)] {
			tb.Errorf("%q: parameter %d (%v) is bound but never used", query, i+1, p.Args[i])
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rows, err := db.QueryContext(ctx, stmt, args...)
	if err == nil {
		cols, _ := rows.Columns()
		if len(cols) != len(p.Columns) {
			tb.Errorf("%q: %d columns, %d announced", query, len(cols), len(p.Columns))
		}
		for rows.Next() {
		}
		err = rows.Err()
		rows.Close()
	}
	if err != nil {
		for _, ok := range []string{"Out of Range Error", "Conversion Error", "Out of Memory", "INTERRUPT", "pattern too large", TextTooLong} {
			if strings.Contains(err.Error(), ok) {
				return // the engine explains these to the user
			}
		}
		tb.Errorf("%q: %v\n%s\n%v", query, err, stmt, args)
	}
}

// TestGolden shows the SQL of typical queries, so that a change in the compiler is visible
// in review. Every query also runs.
func TestGolden(t *testing.T) {
	const path = "testdata/golden.txt"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	db := openTestDB(t)
	var out strings.Builder
	n := 0
	for block := range strings.SplitSeq(string(raw), "\n\n") {
		q := strings.TrimSpace(strings.TrimPrefix(strings.SplitN(strings.TrimSpace(block), "\n", 2)[0], "> "))
		if q == "" {
			continue
		}
		n++
		p, err := testCompile(q)
		if err != nil {
			t.Errorf("%s: %v", q, err)
			continue
		}
		var got strings.Builder
		fmt.Fprintf(&got, "> %s\n", q)
		stmt, args := p.SQL("source")
		got.WriteString(stmt + "\n")
		for i, a := range args {
			fmt.Fprintf(&got, "$%d = %#v\n", i+1, a)
		}
		for i, a := range p.Accesses {
			fmt.Fprintf(&got, "f%d = %s%s as %s\n", i, a.Name, a.Sub, [...]string{"text", "number", "int", "bool", "json", "search"}[a.Kind])
		}
		if !p.Start.Equal(testNow.Add(-time.Hour)) || !p.End.Equal(testNow) {
			fmt.Fprintf(&got, "range %s to %s\n", p.Start.Format(time.RFC3339Nano), p.End.Format(time.RFC3339Nano))
		}
		for _, w := range p.Warnings {
			got.WriteString("warning: " + w + "\n")
		}
		out.WriteString(got.String() + "\n")
		if !*update && strings.TrimSpace(got.String()) != strings.TrimSpace(block) {
			t.Errorf("changed (run go test ./internal/lql -update and review the diff)\ngot\n%s\nwant\n%s", got.String(), block)
		}
		checkPlan(t, db, q, p)
	}
	if n < 20 {
		t.Errorf("only %d queries", n)
	}
	if *update {
		if err := os.WriteFile(path, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestErrors(t *testing.T) {
	for _, c := range []struct {
		q       string
		at      string // the text the position points to
		message string
		hint    string
	}{
		{"", "", "", ""},
		{"['web'] | wher level == 1", "wher", "wher", "`where`"},
		{"['web'] | where levle == \"x\" | sort by _time | summarise count()", "summarise", "summarise", "`summarize`"},
		{"['web'] | where leng(message) > 3", "leng", "leng", ""},
		{"['web'] | extend x = lenght(message)", "lenght", "lenght", ""},
		{"['web'] | summarize cuont()", "cuont", "cuont", "`count`"},
		{"['web'] | where message contains", "", "", ""},
		{"['web'] | where message matches regex \"(\"", "\"(\"", "regex", ""},
		{"['web'] | where message matches regex \"(?=x)\"", "\"(?=x)\"", "regex", ""},
		{`['web'] | where message matches regex "\\pm|\\p{Lu}"`, `"\\pm`, "class", ""},
		{"['web'] | where message == \"open", "\"open", "", ""},
		{"['web'] | where a = 1", "=", "", "=="},
		{"['web'] | take -1", "-", "", ""},
		{"['web'] | take 999999999", "999999999", "", ""},
		{"['web'] | join other on x", "join", "join", ""},
		{"['web'] | where (a == 1", "", "", ""},
		{"['web'] | where a == 1)", ")", "", ""},
		{"['web'] | summarize count() by service | where http.status == 1", "http.status", "", "service"},
		{"['web'] | summarize count(), n = avg(count())", "count()", "", ""},
		{"['web'] | where count() > 1", "count", "", "summarize"},
		{"['web'] | where bin(_time, 0s) > now()", "0s", "", ""},
		{"['web'] | summarize percentile(duration_ms, 200)", "200", "", ""},
		{"['web'] | extend x = tolower()", "tolower", "", ""},
		{"['web'] ; drop table x", ";", "", ""},
		{"['web'] | where level == \"x\" \x00", "\x00", "", ""},
	} {
		err := Check(c.q)
		var ce *core.Error
		if !errors.As(err, &ce) {
			t.Errorf("%q: no error (%v)", c.q, err)
			continue
		}
		if ce.Status != 400 || ce.Code != "invalid_query" || ce.Message == "" || ce.Docs == "" || ce.Position == nil || *ce.Position < 0 || *ce.Position > len(c.q) {
			t.Errorf("%q: incomplete error %+v", c.q, ce)
			continue
		}
		pos := *ce.Position
		if c.at != "" && !strings.HasPrefix(c.q[pos:], c.at) {
			t.Errorf("%q: %s\nposition %d is at %q, want %q", c.q, ce.Message, pos, c.q[pos:], c.at)
		}
		if !strings.Contains(ce.Message, c.message) || !strings.Contains(ce.Hint, c.hint) {
			t.Errorf("%q: %s | %s", c.q, ce.Message, ce.Hint)
		}
		if strings.ContainsAny(ce.Message+ce.Hint, "\u2014\x00") {
			t.Errorf("%q: odd characters in %q %q", c.q, ce.Message, ce.Hint)
		}
	}
}

func TestDidYouMean(t *testing.T) {
	for q, want := range map[string]string{
		"['web'] | where http.staus == 500":   "`http.status`",
		"['web'] | where status == 500":       "`http.status`",
		"['web'] | where userid == \"x\"":     "`user_id`",
		"['web'] | where duration > 5":        "`duration_ms`",
		"['web'] | where servcie == \"web\"":  "`service`",
		"['web'] | where completely_new == 1": "completely_new",
	} {
		p, err := testCompile(q)
		if err != nil {
			t.Errorf("%s: %v", q, err)
			continue
		}
		if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], want) {
			t.Errorf("%s: %q", q, p.Warnings)
		}
	}
}

func TestSourceHelpers(t *testing.T) {
	for q, want := range map[string]string{"['my-app']": "my-app", "web | count": "web", `["x"] | take 1`: "x", "  // note\n web": "web"} {
		if got, err := DatasetOf(q); err != nil || got != want {
			t.Errorf("%s: %q %v", q, got, err)
		}
	}
	for q, want := range map[string]bool{"web": false, "web | count": true, "web | summarize x = avg(a) by b | where x > 1": true, "web | distinct a": false, "web | where a == 1 | take 3": false} {
		if got, err := HasAggregation(q); err != nil || got != want {
			t.Errorf("%s: %v %v", q, got, err)
		}
	}
	for _, q := range []string{"", "|", "web | |", "['a' | count"} {
		if _, err := DatasetOf(q); err == nil {
			t.Errorf("%q has a dataset", q)
		}
	}
}

// TestHostile checks that oversized input is refused quickly with an ordinary error.
func TestHostile(t *testing.T) {
	r := strings.Repeat
	db := openTestDB(t)
	for name, q := range map[string]string{
		"parentheses":     "web | where " + r("(", 10000) + "a" + r(")", 10000),
		"open only":       "web | where " + r("(", 30000),
		"brackets":        "web | extend x = a" + r("[0]", 9000),
		"calls":           "web | extend x = " + r("tolower(", 3000) + "a" + r(")", 3000),
		"not":             "web | where " + r("not ", 7000) + "a",
		"minus":           "web | extend x = " + r("-", 20000) + "a",
		"or chain":        "web | where a == 1" + r(" or a == 1", 3000),
		"plus chain":      "web | extend x = a" + r(" + a", 7000),
		"operators":       "web" + r(" | where a == 1", 2000),
		"columns":         "web | extend " + r("a=1,", 6000) + "b=1",
		"list":            "web | where a in (" + r("1,", 15000) + "1)",
		"doubling":        "web | extend x = message" + r(" | extend x = strcat(x, x)", 40),
		"doubling exprs":  "web | extend x = a" + r(" | extend x = x * x + x", 40),
		"long":            "web | where message == \"" + r("x", 1<<20) + "\"",
		"dots":            "web | where a" + r(".a", 15000) + " == 1",
		"nested iff":      "web | extend x = " + r("iff(a > 1, 1, ", 1500) + "2" + r(")", 1500),
		"big regex":       "web | where message matches regex \"" + r("(a{1,1000}", 6) + r("){1,1000}", 6) + "\"",
		"regex size":      "web | where message matches regex \"(((a{100}){100}){100}){100}\"",
		"big number":      "web | take " + r("9", 1000),
		"exponent":        "web | where a == 1e999999",
		"duration":        "web | where _time > ago(" + r("9", 30) + "d)",
		"invalid utf8":    "web | where message == \"\xff\xfe\"",
		"nul":             "web | where message == \"a\x00b\"",
		"quote injection": `web | where message == "'; DROP TABLE x; --" or ['a\'"; $1 --'] == '$2' | extend ['x" , y'] = 1`,
		"case":            "web | extend x = case(" + r("a == 1, 1, ", 4000) + "2)",
		"parse":           "web | parse message with " + r(`"a" b `, 5000),
	} {
		began := time.Now()
		p, err := testCompile(q)
		if d := time.Since(began); d > 500*time.Millisecond {
			t.Errorf("%s took %v", name, d)
		}
		var ce *core.Error
		if err != nil && !errors.As(err, &ce) {
			t.Errorf("%s: %v", name, err)
		}
		if err == nil {
			t.Logf("%s compiles", name)
			checkPlan(t, db, name, p)
		} else if len(ce.Message)+len(ce.Hint) > 2000 {
			t.Errorf("%s: an error of %d bytes", name, len(ce.Message)+len(ce.Hint))
		}
	}
}

// TestInjection makes sure that user text only ever appears in parameters.
func TestInjection(t *testing.T) {
	name := `['zz\'"$1;--']`
	str := `"zz'\"$1;--"`
	for _, q := range []string{
		"web | where " + name + " == " + str, "web | extend " + name + " = " + str + " | sort by " + name, "web | search " + str,
		"web | summarize " + name + " = count() by " + name + ", x = " + str, "web | project " + name + ", x = replace_string(message, " + str + ", " + str + ")",
		"web | parse message with " + str + " x " + str + " y", "web | where message has_any (" + str + ") or message matches regex " + str,
		"web | extend x = " + name + "[" + str + "][0]", "web | project-rename " + name + " = message", "web | where a in (" + str + ")", "web | extend x = split(message, " + str + ")",
		"web | extend x = format_datetime(_time, " + str + ")", "web | project-away " + name,
	} {
		p, err := testCompile(q)
		if err != nil {
			t.Logf("%s: %v", q, err)
			continue
		}
		if strings.Contains(p.head+p.tail, "zz") {
			t.Errorf("%s: text of the query in the SQL\n%s", q, p.head+p.tail)
		}
	}
}

// FuzzCompile feeds arbitrary text to the parser and compiler and runs what compiles.
func FuzzCompile(f *testing.F) {
	raw, err := os.ReadFile("testdata/golden.txt")
	if err != nil {
		f.Fatal(err)
	}
	for line := range strings.Lines(string(raw)) {
		if q, ok := strings.CutPrefix(line, "> "); ok {
			f.Add(strings.TrimSpace(q))
		}
	}
	db := openTestDB(f)
	f.Fuzz(func(t *testing.T, q string) {
		p, err := testCompile(q)
		if err != nil {
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Position == nil || *ce.Position < 0 || *ce.Position > len(q) {
				t.Fatalf("%q: bad error %#v", q, err)
			}
			return
		}
		checkPlan(t, db, q, p)
	})
}
