package engine

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yvescomputer/lens/internal/core"
)

// drain clusters messages into templates online, after He et al., "Drain" (ICWS 2017):
// variable parts are masked, then a message joins the most similar template with the same
// number of tokens and the same first token.
type drain struct {
	groups map[groupKey][]*cluster
	all    []*cluster
}

type groupKey struct {
	tokens int
	first  string
}

type cluster struct {
	tokens   []string
	count    int64
	levels   map[string]int64
	services map[string]int64
	first    time.Time
	last     time.Time
	id       string
	sample   string
	histo    [histoBuckets]int64
	baseline int64 // events of the baseline window, used by Compare
}

const (
	wildcard      = "<*>"
	similarity    = 0.5
	maxTokens     = 60
	maxMessage    = 600
	histoBuckets  = 24
	maxGroupSize  = 200
	maxClusters   = 20_000 // after these, only the number of tokens tells groups apart
	noMessageName = "(no message)"
)

func newDrain() *drain { return &drain{groups: map[groupKey][]*cluster{}} }

// add returns the cluster of a message, creating or widening one when needed.
func (d *drain) add(message string) *cluster {
	tokens := tokenize(message)
	key := groupKey{len(tokens), tokens[0]}
	if strings.Contains(key.first, wildcard) || len(d.all) >= maxClusters && d.groups[key] == nil {
		key.first = wildcard
	}
	group := d.groups[key]
	var best *cluster
	bestScore := -1.0
	for _, c := range group {
		same := 0
		for i, t := range c.tokens {
			if t == tokens[i] {
				same++
			}
		}
		if s := float64(same) / float64(len(tokens)); s > bestScore {
			best, bestScore = c, s
		}
	}
	if best != nil && (bestScore >= similarity && len(tokens) > 2 || bestScore == 1 || len(group) >= maxGroupSize) {
		for i, t := range best.tokens {
			if t != tokens[i] {
				best.tokens[i] = wildcard
			}
		}
		return best
	}
	c := &cluster{tokens: tokens, levels: map[string]int64{}, services: map[string]int64{}}
	d.groups[key] = append(group, c)
	d.all = append(d.all, c)
	return c
}

// tokenize masks what varies and splits at white space. It never returns an empty list.
func tokenize(message string) []string {
	if i := strings.IndexByte(message, '\n'); i >= 0 {
		message = message[:i] // stack traces and dumps differ below the first line
	}
	if len(message) > maxMessage {
		message = shorten(message, maxMessage)
	}
	tokens := strings.Fields(maskQuoted(message))
	if len(tokens) == 0 {
		return []string{noMessageName}
	}
	if len(tokens) > maxTokens {
		tokens = append(tokens[:maxTokens:maxTokens], "...")
	}
	for i, t := range tokens {
		tokens[i] = maskToken(t)
	}
	return tokens
}

// maskQuoted replaces the text between quotes. An apostrophe inside a word is no quote.
func maskQuoted(s string) string {
	if !strings.ContainsAny(s, "\"'`") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		if (c == '"' || c == '\'' || c == '`') && (i == 0 || !isWord(s[i-1])) {
			if n := strings.IndexByte(s[i+1:], c); n > 0 && (i+n+2 >= len(s) || !isWord(s[i+n+2])) {
				b.WriteByte(c)
				b.WriteString(wildcard)
				b.WriteByte(c)
				i += n + 2
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= utf8.RuneSelf
}

// maskToken replaces the variable pieces of one word. Pieces are separated by the
// punctuation found in key=value pairs, paths, URLs and lists.
func maskToken(t string) string {
	if !strings.ContainsAny(t, "0123456789") {
		return t
	}
	if v, tail := trimTail(t); isAddress(v) {
		return wildcard + tail
	}
	var b strings.Builder
	start := 0
	flush := func(end int) {
		if p := t[start:end]; isVariable(p) {
			b.WriteString(wildcard)
		} else {
			b.WriteString(p)
		}
	}
	for i := range len(t) {
		if strings.IndexByte("=,;:()[]{}\"'`<>|/@&?#", t[i]) >= 0 {
			flush(i)
			b.WriteByte(t[i])
			start = i + 1
		}
	}
	flush(len(t))
	out := b.String()
	for strings.Contains(out, wildcard+":"+wildcard) { // times and addresses with a port
		out = strings.ReplaceAll(out, wildcard+":"+wildcard, wildcard)
	}
	return out
}

func trimTail(t string) (string, string) {
	v := strings.TrimRight(t, ".,;:)")
	return v, t[len(v):]
}

// isAddress recognises IPv6 addresses, which contain separators.
func isAddress(t string) bool {
	if strings.Count(t, ":") < 2 {
		return false
	}
	return strings.Trim(t, "0123456789abcdefABCDEF:.[]%") == ""
}

// isVariable reports whether a piece with digits is a value and not part of a name like
// http2, sha256 or p95.
func isVariable(p string) bool {
	digits, letters := 0, 0
	for i := range len(p) {
		switch c := p[i]; {
		case c >= '0' && c <= '9':
			digits++
		case isWord(c) && c != '_':
			letters++
		}
	}
	if digits == 0 {
		return false
	}
	leading := p[0] >= 'a' && p[0] <= 'z' || p[0] >= 'A' && p[0] <= 'Z'
	return !(leading && digits <= 3 && letters <= 5 && len(p) == digits+letters)
}

func (c *cluster) record(at time.Time, level, service string, n int64) {
	c.count += n
	if c.first.IsZero() || at.Before(c.first) {
		c.first = at
	}
	if at.After(c.last) {
		c.last = at
	}
	if level != "" {
		c.levels[level] += n
	}
	if service != "" {
		c.services[service] += n
	}
}

func (c *cluster) pattern(total int64) core.Pattern {
	p := core.Pattern{Template: strings.Join(c.tokens, " "), Count: c.count, Levels: most(c.levels), Services: most(c.services),
		First: c.first, Last: c.last, SampleID: c.id, Sample: c.sample, Histo: c.histo[:]}
	if total > 0 {
		p.Share = float64(c.count) / float64(total)
	}
	return p
}

// most returns up to five keys, most frequent first.
func most(m map[string]int64) []string {
	keys := sortedKeys(m)
	slices.SortStableFunc(keys, func(a, b string) int { return int(min(max(m[b]-m[a], -1), 1)) })
	return keys[:min(len(keys), 5)]
}
