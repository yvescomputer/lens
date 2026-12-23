package monitor

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

const (
	minInterval = time.Minute
	maxInterval = 24 * time.Hour
	minWindow   = time.Minute
	maxWindow   = 30 * 24 * time.Hour
	maxEmails   = 10
	maxPerOrg   = 100
)

// ParseDuration reads a whole number with a unit: s, m, h, d or w.
func ParseDuration(s string) (time.Duration, error) {
	units := map[byte]time.Duration{'s': time.Second, 'm': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}
	if len(s) >= 2 && len(s) <= 7 {
		n, err := strconv.ParseUint(s[:len(s)-1], 10, 32)
		if unit := units[s[len(s)-1]]; err == nil && n > 0 && unit > 0 && n <= uint64(10*365*24*time.Hour/unit) {
			return time.Duration(n) * unit, nil
		}
	}
	return 0, errors.New("not a duration")
}

func invalid(field, msg, hint string) error {
	return core.Errorf(400, "invalid_"+field, msg, hint)
}

func duration(field, s string, low, high time.Duration, bounds string) error {
	d, err := ParseDuration(s)
	if err != nil {
		return invalid(field, fmt.Sprintf("The %s %q is not valid.", field, s), "Use a number and a unit, for example 5m, 1h or 1d.")
	}
	if d < low || d > high {
		return invalid(field, fmt.Sprintf("The %s must be between %s.", field, bounds), "Pick a value in that range.")
	}
	return nil
}

// validate checks everything except the query, which Service.check runs for real.
func (s *Service) validate(ctx context.Context, m *Monitor, notifyChanged bool) error {
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" || len([]rune(m.Name)) > 120 || strings.ContainsFunc(m.Name, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return invalid("name", "The name must have 1 to 120 characters on one line.", "Send a short name, for example \"API errors\".")
	}
	if err := duration("window", m.Window, minWindow, maxWindow, "1m and 30d"); err != nil {
		return err
	}
	if err := duration("interval", m.Interval, minInterval, maxInterval, "1m and 1d"); err != nil {
		return err
	}
	if !slices.Contains([]string{">", ">=", "<", "<=", "=="}, m.Op) {
		return invalid("op", fmt.Sprintf("The operator %q is not known.", m.Op), "Use one of: > >= < <= ==.")
	}
	if math.IsNaN(m.Threshold) || math.IsInf(m.Threshold, 0) {
		return invalid("threshold", "The threshold must be a number.", "Send a number.")
	}
	if !notifyChanged {
		return nil
	}
	if m.Notify.Webhook != "" {
		if err := validWebhook(m.Notify.Webhook); err != nil {
			return err
		}
	}
	if len(m.Notify.Emails) > maxEmails {
		return invalid("emails", "A monitor can notify at most 10 addresses.", "Use a webhook for larger groups.")
	}
	members, err := s.identity.OrgEmails(ctx, m.OrgID)
	if err != nil {
		return err
	}
	emails := []string{}
	for _, e := range m.Notify.Emails {
		i := slices.IndexFunc(members, func(have string) bool { return strings.EqualFold(have, strings.TrimSpace(e)) })
		if i < 0 {
			return invalid("emails", fmt.Sprintf("%q is not a verified address of a member of this organisation.", e), "Invite the person first, or use a webhook. Members: "+strings.Join(members, ", ")+".")
		}
		if !slices.Contains(emails, members[i]) {
			emails = append(emails, members[i])
		}
	}
	m.Notify.Emails = emails
	return nil
}

func validWebhook(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || len(raw) > 2048 {
		return invalid("webhook", "The webhook must be a full https URL without credentials in it.", "For example https://example.com/hooks/lens.")
	}
	return nil
}
