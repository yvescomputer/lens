package lens

import (
	"regexp"
	"strings"
)

const redacted = `"[redacted]"`

var (
	secretKey  = regexp.MustCompile(`password|passwd|secret|token|authorization|cookie|api[-_]?key|private[-_]?key|credit[-_]?card`)
	counterKey = regexp.MustCompile(`tokens|token[-_]?(count|usage|limit|budget)`)
	digits     = regexp.MustCompile(`^"[0-9]+(\.[0-9]+)?"$`)
)

type verdict int

const (
	keep verdict = iota
	redact
	counter // looks like a secret but counts something, such as max_tokens
)

type redactor struct{ extra map[string]bool }

func newRedactor(keys []string) *redactor {
	r := &redactor{extra: map[string]bool{}}
	for _, k := range keys {
		r.extra[strings.ToLower(k)] = true
	}
	return r
}

func (r *redactor) check(key string) verdict {
	if r == nil {
		return keep
	}
	key = strings.ToLower(key)
	switch {
	case r.extra[key]:
		return redact
	case !secretKey.MatchString(key):
		return keep
	case secretKey.MatchString(counterKey.ReplaceAllString(key, "")):
		return redact
	}
	return counter
}

// counterAllows reports whether the encoded value of a counter key is safe to send.
func counterAllows(json []byte) bool {
	switch json[0] {
	case '[':
		return false
	case '"':
		return digits.Match(json)
	}
	return true
}
