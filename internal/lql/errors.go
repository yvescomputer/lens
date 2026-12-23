package lql

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/yvescomputer/lens/internal/core"
)

const docsPath = "/docs/query-language"

func errAt(pos int, message, hint string) *core.Error {
	return &core.Error{Status: http.StatusBadRequest, Code: "invalid_query", Message: message, Hint: hint, Docs: docsPath, Position: &pos}
}

func errf(pos int, hint, format string, args ...any) *core.Error {
	return errAt(pos, fmt.Sprintf(format, args...), hint)
}

// closest returns the candidate that name was probably meant to be, or "".
func closest(name string, candidates []string) string {
	low := strings.ToLower(name)
	best, bestScore := "", 1<<30
	for _, c := range candidates {
		cl := strings.ToLower(c)
		// Scores are doubled edits, so that a shared beginning can rank just below a typo.
		score, limit := 2*distance(low, cl), 2*max(1, min(len(low), len(cl))/3)
		switch {
		case cl == low:
			score = 0
		case len(low) >= 3 && (strings.HasSuffix(cl, "."+low) || strings.HasSuffix(low, "."+cl)):
			score = 2
		case score > limit && len(low) >= 3 && (strings.HasPrefix(cl, low) || strings.HasPrefix(low, cl) && len(cl) >= 3):
			score, limit = limit+1, limit+1
		}
		if score <= limit && (score < bestScore || score == bestScore && c < best) {
			best, bestScore = c, score
		}
	}
	return best
}

// distance is the edit distance with adjacent swaps counted as one edit.
func distance(a, b string) int {
	if len(a) > 64 || len(b) > 64 {
		return 1 << 20
	}
	prev2, prev, cur := make([]int, len(b)+1), make([]int, len(b)+1), make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[len(b)]
}

// suggest builds the hint for an unknown name. what is "operator", "function" or "field".
func suggest(name, what string, candidates []string, synonyms map[string]string) string {
	if s, ok := synonyms[strings.ToLower(name)]; ok {
		return "Use " + s + "."
	}
	if c := closest(name, candidates); c != "" {
		return "Did you mean `" + c + "`?"
	}
	if len(candidates) == 0 {
		return ""
	}
	list := slices.Clone(candidates)
	slices.Sort(list)
	more := ""
	if len(list) > 30 {
		list, more = list[:30], ", ..."
	}
	return "Known " + what + "s: " + strings.Join(list, ", ") + more + "."
}
