package api

import (
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/monitor"
)

const timeHint = "Use RFC 3339 like 2026-01-31T12:00:00Z, or a relative time like now, now-15m, now-6h or now-7d."

// ParseTime reads an RFC 3339 time, a date, or "now" with an optional offset.
func ParseTime(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	if rest, ok := strings.CutPrefix(s, "now"); ok {
		if rest = strings.ReplaceAll(rest, " ", ""); rest == "" {
			return now, nil
		}
		sign := time.Duration(1)
		if rest[0] == '-' {
			sign = -1
		}
		if rest[0] == '-' || rest[0] == '+' {
			if d, err := monitor.ParseDuration(rest[1:]); err == nil {
				return now.Add(sign * d), nil
			}
		}
	}
	for _, layout := range []string{time.RFC3339Nano, time.DateOnly} {
		// A time zone can move the year out of what JSON can say.
		if t, err := time.Parse(layout, s); err == nil && t.UTC().Year() >= 1 && t.UTC().Year() <= 9999 {
			return t.UTC(), nil
		}
	}
	return time.Time{}, core.Errorf(400, "invalid_time", "The time "+quote(s)+" is not valid.", timeHint)
}

// window resolves a request's time range. Empty means the last hour before end.
func window(start, end string, now time.Time) (from, to time.Time, err error) {
	to = now
	if end != "" {
		if to, err = ParseTime(end, now); err != nil {
			return
		}
	}
	from = to.Add(-time.Hour)
	if start != "" {
		if from, err = ParseTime(start, now); err != nil {
			return
		}
	}
	if !from.Before(to) {
		err = core.Errorf(400, "invalid_range", "The start time is not before the end time.", timeHint)
	}
	return from.UTC(), to.UTC(), err
}

func quote(s string) string {
	if r := []rune(s); len(r) > 80 {
		s = string(r[:80]) + "..."
	}
	return `"` + s + `"`
}

func validRange(s string) (string, error) {
	if s == "" {
		return "1h", nil
	}
	if _, err := monitor.ParseDuration(s); err != nil {
		return "", invalidField("range", "The range "+quote(s)+" is not valid.", "Use a number and a unit: s, m, h, d or w. For example 15m, 1h or 7d.")
	}
	return s, nil
}

func validName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || len([]rune(s)) > 120 || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return "", invalidField("name", "The name must have 1 to 120 characters on one line.", "Send a short name.")
	}
	return s, nil
}
