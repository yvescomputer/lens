package lql

import (
	"strings"
	"testing"
	"time"
)

// TestNestedFunctions guards against SQL that grows with the nesting depth: every function
// wraps itself many times and must still run at once.
func TestNestedFunctions(t *testing.T) {
	db := openTestDB(t)
	for _, f := range []string{
		"pow(%, 2)", "sqrt(%)", "exp(%)", "log10(%)", "round(%, 2)", "round(%)", "abs(%)", "floor(%)", "toint(%)", "tolong(%)", "toreal(%)", "tobool(%)", "todatetime(%)", "tostring(%)",
		"todynamic(%)", "parse_json(%)", "tolower(%)", "trim(\"x\", %)", "strcat(%, %)", "iff(ok, %, 1)", "coalesce(%, 1)", "case(ok, %, 2)", "substring(%, 0, 5)", "split(%, \",\")", "array_length(%)",
		"replace_string(%, \"a\", \"b\")", "extract(\"(a)\", 1, %)", "url_host(%)", "hash(%)", "-(%)", "(% * %)", "(% + a)", "(% / a)", "(% % a)", "(% == 1)", "(% > a)", "(not (%))", "(% contains \"a\")", "(% has \"a\")",
		"(% in (0, 1))", "(% between (0 .. 1))", "isnull(%)", "isempty(%)", "bin(%, 5)", "strlen(%)", "(% + message)", "(% == message)", "(% == mixed)", "(% > mixed)", "(% and mixed)",
	} {
		ran := 0
		for _, seed := range []string{"a", "mixed", "message", "duration_ms"} {
			for _, depth := range []int{3, 12, 40} {
				x := seed
				for range depth {
					if x = strings.ReplaceAll(f, "%", x); len(x) > 8000 {
						break
					}
				}
				if f == "(% % a)" {
					x = strings.Repeat("(", depth) + seed + strings.Repeat(" % a)", depth)
				}
				p, err := testCompile("web | extend x = " + x)
				if err != nil {
					continue
				}
				ran++
				began := time.Now()
				checkPlan(t, db, f, p)
				if d := time.Since(began); d > time.Second {
					t.Errorf("%s nested %d times takes %v", f, depth, d)
					break
				}
			}
		}
		if ran == 0 {
			t.Errorf("%s never compiled", f)
		}
	}
}
