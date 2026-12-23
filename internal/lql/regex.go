package lql

import (
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode"
)

// classes finds \pL and \p{Greek}, stepping over other escapes such as \\.
var classes = regexp.MustCompile(`\\(?:[pP](?:\{\^?([^}]*)\}|([^{]))|(?s:.))`)

func quoteRegex(s string) string { return regexp.QuoteMeta(s) }

// checkRegex rejects a bad pattern before DuckDB sees it. Both sides are RE2, so matching
// time is linear whatever the pattern.
func checkRegex(pat string, pos int) {
	if len(pat) > 2000 {
		fail(pos, "Shorten it.", "The regex is longer than 2000 characters.")
	}
	_, err := regexp.Compile(pat)
	if err == nil {
		// Go also accepts long and lower-case class names, DuckDB's RE2 does not.
		for _, m := range classes.FindAllStringSubmatch(pat, -1) {
			if name := m[1] + m[2]; name != "" && unicode.Categories[name] == nil && unicode.Scripts[name] == nil && name != "Any" {
				fail(pos, `Examples: \pL for letters, \p{Lu} for capitals, \p{Greek}.`, "The regex has an unknown character class: %s.", short(m[0]))
			}
		}
		return
	}
	msg := err.Error()
	if e, ok := err.(*syntax.Error); ok {
		msg = e.Code.String() + ": " + e.Expr
	}
	hint := "Regexes use RE2 syntax. Escape special characters with \\."
	if strings.Contains(pat, "(?=") || strings.Contains(pat, "(?!") || strings.Contains(pat, "(?<") {
		hint = "Regexes use RE2 syntax, which has no lookahead, lookbehind or backreferences."
	}
	fail(pos, hint, "The regex is not valid: %s.", short(msg))
}

func groupCount(pat string) int {
	re, err := regexp.Compile(pat)
	if err != nil {
		return 0
	}
	return re.NumSubexp()
}
