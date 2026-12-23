package lql

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

type kind uint8

const (
	tEOF kind = iota
	tIdent
	tString
	tLong
	tReal
	tDuration // microseconds in token.i
	tOp       // punctuation and operators, including "!in", "in~", "project-away"
	tRaw      // the unquoted text inside datetime(...)
)

type token struct {
	kind kind
	pos  int
	end  int
	s    string
	i    int64
	f    float64
}

func (t token) is(op string) bool { return t.kind == tOp && t.s == op }

// word reports whether t is the bare word w. Words are case-insensitive only where SQL
// habits make that useful (and, or, not, by, asc, desc).
func (t token) word(w string) bool { return t.kind == tIdent && strings.EqualFold(t.s, w) }

func (t token) describe() string {
	switch t.kind {
	case tEOF:
		return "the end of the query"
	case tString:
		return "the string " + strconv.Quote(short(t.s))
	default:
		return "`" + short(t.s) + "`"
	}
}

func short(s string) string {
	if len(s) <= 40 {
		return s
	}
	cut := 40
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

const (
	maxQueryBytes = 32 << 10
	maxTokens     = 8000
)

// Operators that contain a dash, so that "a -b" elsewhere still means subtraction.
var dashedOps = []string{"project-away", "project-rename", "project-keep"}

func isIdentStart(c byte) bool {
	return c == '_' || c == '$' || c == '@' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
func isDigit(c byte) bool     { return c >= '0' && c <= '9' }
func isIdentPart(c byte) bool { return isIdentStart(c) && c != '@' || isDigit(c) }

func lex(src string) ([]token, error) {
	if len(src) > maxQueryBytes {
		return nil, errAt(maxQueryBytes, "The query is longer than 32 KB.", "Shorten it, for example by replacing a long list with a pattern.")
	}
	if p := strings.IndexByte(src, 0); p >= 0 {
		return nil, errAt(p, "The query contains a NUL character.", "Remove it.")
	}
	if !utf8.ValidString(src) {
		return nil, errAt(0, "The query is not valid UTF-8.", "Send the query as UTF-8 text.")
	}
	var out []token
	i := 0
	for {
		for i < len(src) {
			c := src[i]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ';' && strings.TrimSpace(src[i+1:]) == "" {
				i++
			} else if strings.HasPrefix(src[i:], "//") {
				if nl := strings.IndexByte(src[i:], '\n'); nl >= 0 {
					i += nl + 1
				} else {
					i = len(src)
				}
			} else {
				break
			}
		}
		if i >= len(src) {
			return append(out, token{kind: tEOF, pos: len(src), end: len(src)}), nil
		}
		if len(out) >= maxTokens {
			return nil, errAt(i, "The query has too many parts.", "Shorten the query.")
		}
		t, err := lexOne(src, i, out)
		if err != nil {
			return nil, err
		}
		t.pos = i
		i = t.end
		out = append(out, t)
	}
}

func lexOne(src string, i int, prev []token) (token, error) {
	c := src[i]
	if n := len(prev); n >= 2 && prev[n-1].is("(") && prev[n-2].kind == tIdent && prev[n-2].s == "datetime" && isDigit(c) {
		end := strings.IndexByte(src[i:], ')')
		if end < 0 {
			return token{}, errAt(i, "datetime( is not closed.", `Write datetime(2026-01-31T12:00:00Z).`)
		}
		return token{kind: tRaw, end: i + end, s: strings.TrimSpace(src[i : i+end])}, nil
	}
	switch {
	case c == '@' && i+1 < len(src) && (src[i+1] == '"' || src[i+1] == '\''):
		return lexVerbatim(src, i)
	case isIdentStart(c):
		j := i + 1
		for j < len(src) && isIdentPart(src[j]) {
			j++
		}
		for _, d := range dashedOps {
			if strings.HasPrefix(src[i:], d) && (i+len(d) == len(src) || !isIdentPart(src[i+len(d)])) && len(prev) > 0 && prev[len(prev)-1].is("|") {
				return token{kind: tOp, end: i + len(d), s: d}, nil
			}
		}
		if src[i:j] == "in" && j < len(src) && src[j] == '~' {
			return token{kind: tOp, end: j + 1, s: "in~"}, nil
		}
		return token{kind: tIdent, end: j, s: src[i:j]}, nil
	case isDigit(c), c == '.' && i+1 < len(src) && isDigit(src[i+1]):
		return lexNumber(src, i)
	case c == '"' || c == '\'':
		return lexString(src, i)
	case c == '!' && i+1 < len(src) && isIdentStart(src[i+1]):
		j := i + 2
		for j < len(src) && isIdentPart(src[j]) {
			j++
		}
		if src[i:j] == "!in" && j < len(src) && src[j] == '~' {
			j++
		}
		return token{kind: tOp, end: j, s: src[i:j]}, nil
	}
	for _, op := range []string{"==", "!=", "=~", "!~", "<=", ">=", "<>", "&&", "||", ".."} {
		if strings.HasPrefix(src[i:], op) {
			return token{kind: tOp, end: i + 2, s: op}, nil
		}
	}
	if strings.IndexByte("|()[],.=<>+-*/%:!", c) >= 0 {
		return token{kind: tOp, end: i + 1, s: src[i : i+1]}, nil
	}
	r, _ := utf8.DecodeRuneInString(src[i:])
	hint := "Remove it, or put text in double quotes."
	if r == '“' || r == '”' || r == '‘' || r == '’' {
		hint = `Use straight quotes: "text".`
	}
	return token{}, errAt(i, "Unexpected character "+strconv.QuoteRune(r)+".", hint)
}

var durationUnits = map[string]float64{
	"d": 86400e6, "day": 86400e6, "days": 86400e6,
	"h": 3600e6, "hr": 3600e6, "hour": 3600e6, "hours": 3600e6,
	"m": 60e6, "min": 60e6, "minute": 60e6, "minutes": 60e6,
	"s": 1e6, "sec": 1e6, "second": 1e6, "seconds": 1e6,
	"ms": 1e3, "us": 1, "microsecond": 1, "microseconds": 1,
}

func lexNumber(src string, i int) (token, error) {
	j, real := i, false
	for j < len(src) && isDigit(src[j]) {
		j++
	}
	if j < len(src) && src[j] == '.' && (j+1 >= len(src) || src[j+1] != '.') {
		real = true
		for j++; j < len(src) && isDigit(src[j]); j++ {
		}
	}
	if j < len(src) && (src[j] == 'e' || src[j] == 'E') {
		k := j + 1
		if k < len(src) && (src[k] == '+' || src[k] == '-') {
			k++
		}
		if k < len(src) && isDigit(src[k]) {
			real = true
			for j = k; j < len(src) && isDigit(src[j]); j++ {
			}
		}
	}
	num, unit := src[i:j], j
	for j < len(src) && isIdentPart(src[j]) {
		j++
	}
	f, err := strconv.ParseFloat(num, 64)
	if err != nil || math.IsInf(f, 0) {
		return token{}, errAt(i, "The number "+short(num)+" is too large.", "Use a smaller number.")
	}
	if unit != j {
		mul, ok := durationUnits[src[unit:j]]
		if !ok {
			return token{}, errAt(unit, "Unknown unit `"+short(src[unit:j])+"` after a number.", "Durations are written 500ms, 30s, 5m, 1h or 7d. Names that start with a digit need ['...'].")
		}
		if f*mul > 36500*86400e6 {
			return token{}, errAt(i, "The duration "+short(src[i:j])+" is too long.", "Use at most 36500d.")
		}
		return token{kind: tDuration, end: j, s: src[i:j], i: int64(math.Round(f * mul))}, nil
	}
	if !real {
		if n, err := strconv.ParseInt(num, 10, 64); err == nil {
			return token{kind: tLong, end: j, s: num, i: n, f: f}, nil
		}
	}
	return token{kind: tReal, end: j, s: num, f: f}, nil
}

func lexVerbatim(src string, i int) (token, error) {
	quote := src[i+1]
	var b strings.Builder
	for j := i + 2; j < len(src); j++ {
		if src[j] != quote {
			b.WriteByte(src[j])
			continue
		}
		if j+1 < len(src) && src[j+1] == quote {
			b.WriteByte(quote)
			j++
			continue
		}
		return token{kind: tString, end: j + 1, s: b.String()}, nil
	}
	return token{}, errAt(i, "This string is not closed.", "Add the closing quote.")
}

func lexString(src string, i int) (token, error) {
	quote := src[i]
	var b strings.Builder
	for j := i + 1; j < len(src); j++ {
		switch c := src[j]; {
		case c == quote:
			return token{kind: tString, end: j + 1, s: b.String()}, nil
		case c == '\n':
			return token{}, errAt(i, "This string is not closed.", `Add the closing quote. Write a line break inside a string as \n.`)
		case c == '\\' && j+1 < len(src):
			j++
			switch e := src[j]; e {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case '\\', '"', '\'', '/':
				b.WriteByte(e)
			case 'u':
				if j+4 < len(src) {
					if n, err := strconv.ParseUint(src[j+1:j+5], 16, 16); err == nil && n != 0 && utf8.ValidRune(rune(n)) {
						b.WriteRune(rune(n))
						j += 4
						continue
					}
				}
				return token{}, errAt(j-1, "This \\u escape is not valid.", `Write \u followed by 4 hex digits, or the character itself.`)
			default:
				// Kept as written so that regexes such as "\d+" work without double escaping.
				b.WriteByte('\\')
				b.WriteByte(e)
			}
		default:
			b.WriteByte(c)
		}
	}
	return token{}, errAt(i, "This string is not closed.", "Add the closing quote.")
}
