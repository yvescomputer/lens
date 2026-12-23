package monitor

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

const mailsPerHour = 60 // per org

func (m *Monitor) summary(kind string, value *float64) string {
	reading := fmt.Sprintf("%s (value %s, threshold %s %s)", m.Name, formatValue(value), m.Op, formatValue(&m.Threshold))
	switch kind {
	case kindRecovered:
		return "Recovered: " + reading
	case kindRepeat:
		return "Still firing: " + reading
	case kindTest:
		return "Test: " + reading
	}
	return "Firing: " + reading
}

// notify tells every channel. One failing channel does not keep the others from being told.
func (s *Service) notify(ctx context.Context, m *Monitor, kind string, value *float64) error {
	var errs []error
	if m.Notify.Webhook != "" {
		if err := s.sendWebhook(ctx, m, kind, value); err != nil {
			errs = append(errs, err)
		}
	}
	if len(m.Notify.Emails) > 0 {
		// Asked again now: someone who left the org must not get its alerts.
		members, err := s.identity.OrgEmails(ctx, m.OrgID)
		if err != nil {
			return errors.Join(append(errs, errors.New("the member list could not be read"))...)
		}
		current := map[string]bool{}
		for _, e := range members {
			current[strings.ToLower(e)] = true
		}
		for _, to := range m.Notify.Emails {
			if !current[strings.ToLower(to)] {
				continue
			}
			if !s.mayMail(m.OrgID) {
				errs = append(errs, fmt.Errorf("this organisation already got %d notification mails in the last hour", mailsPerHour))
				break
			}
			if err := s.identity.SendMail(ctx, s.mail(m, kind, value, to)); err != nil {
				s.log.Error("monitor mail failed", "monitor", m.ID, "org", m.OrgID, "error", err)
				errs = append(errs, errors.New("an email could not be sent"))
			}
		}
	}
	return errors.Join(errs...)
}

func (s *Service) mayMail(orgID string) bool {
	s.mailMu.Lock()
	defer s.mailMu.Unlock()
	now := s.now()
	recent := s.mails[orgID][:0]
	for _, t := range s.mails[orgID] {
		if now.Sub(t) < time.Hour {
			recent = append(recent, t)
		}
	}
	ok := len(recent) < mailsPerHour
	if ok {
		recent = append(recent, now)
	}
	s.mails[orgID] = recent
	return ok
}

func (s *Service) mail(m *Monitor, kind string, value *float64, to string) core.Mail {
	words := map[string][2]string{
		kindFiring:    {"Firing", "is firing"},
		kindRepeat:    {"Still firing", "is still firing"},
		kindRecovered: {"Recovered", "has recovered"},
		kindTest:      {"Test", "sent a test"},
	}[kind]
	return core.Mail{
		To: to, Subject: words[0] + ": " + m.Name, Heading: m.Name + " " + words[1],
		Body: []string{
			fmt.Sprintf("Value: %s. The monitor fires when the value is %s %s.", formatValue(value), m.Op, formatValue(&m.Threshold)),
			fmt.Sprintf("It checks the last %s of %s every %s.", m.Window, m.Dataset, m.Interval),
			"Query: " + m.Query,
		},
		Button: "Open the monitor", URL: s.link(m),
		Footer: "You get this because the monitor lists your address. Members with the right role can change that in Lens.",
	}
}

// The reader may have another of their orgs open, so the link says which one it is.
func (s *Service) link(m *Monitor) string {
	return s.origin + "/app/monitors/" + m.ID + "?org=" + m.OrgID
}

type payload struct {
	ID      string         `json:"id"`
	Type    string         `json:"type"`
	Time    time.Time      `json:"time"`
	Text    string         `json:"text"` // chat services such as Slack show this
	URL     string         `json:"url"`
	Value   *float64       `json:"value"`
	Monitor payloadMonitor `json:"monitor"`
}

type payloadMonitor struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Dataset   string  `json:"dataset"`
	Query     string  `json:"query"`
	Window    string  `json:"window"`
	Op        string  `json:"op"`
	Threshold float64 `json:"threshold"`
}

// sendWebhook tries three times. Every try carries the same id, so a receiver can drop repeats.
func (s *Service) sendWebhook(ctx context.Context, m *Monitor, kind string, value *float64) error {
	now := s.now().UTC()
	body, err := json.Marshal(payload{ID: core.NewID("evt"), Type: "monitor." + kind, Time: now, Text: m.summary(kind, value), URL: s.link(m), Value: value,
		Monitor: payloadMonitor{m.ID, m.Name, m.Dataset, m.Query, m.Window, m.Op, m.Threshold}})
	if err != nil {
		return err
	}
	var last error
	for try := range 3 {
		if try > 0 {
			select {
			case <-ctx.Done():
				return last
			case <-time.After(s.retryWait * time.Duration(try)):
			}
		}
		var retry bool
		if retry, last = s.post(ctx, m, body, now); last == nil || !retry {
			return last
		}
	}
	return last
}

func (s *Service) post(ctx context.Context, m *Monitor, body []byte, now time.Time) (retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Notify.Webhook, bytes.NewReader(body))
	if err != nil {
		return false, errors.New("the webhook URL is not valid")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Lens-Webhook/1")
	req.Header.Set("X-Lens-Signature", Sign(s.secret(m.ID), now, body))
	res, err := s.client.Do(req)
	if err != nil {
		if errors.Is(err, errNotPublic) {
			return false, errNotPublic
		}
		// The error text names the URL, which may hold a secret, so it is not passed on.
		return true, errors.New("the webhook host could not be reached")
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	switch {
	case res.StatusCode >= 200 && res.StatusCode < 300:
		return false, nil
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return false, fmt.Errorf("the webhook answered with a redirect (%d), which Lens does not follow", res.StatusCode)
	}
	return res.StatusCode == 429 || res.StatusCode >= 500, fmt.Errorf("the webhook answered with status %d", res.StatusCode)
}

// Sign returns "t=<unix seconds>,v1=<hex HMAC-SHA256 of "<t>.<body>">".
func Sign(secret string, t time.Time, body []byte) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(ts + "."))
	h.Write(body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(h.Sum(nil))
}

var errNotPublic = errors.New("the webhook host does not resolve to a public address")

// safeTransport connects to public addresses only. The check runs on the address being dialled,
// after DNS, so a name that changes its answer cannot get around it.
func safeTransport() *http.Transport {
	d := &net.Dialer{Timeout: 5 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !public(ap.Addr()) {
			return errNotPublic
		}
		return nil
	}}
	return &http.Transport{
		Proxy: nil, DialContext: d.DialContext, DisableKeepAlives: true, ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 10 * time.Second, MaxResponseHeaderBytes: 32 << 10,
	}
}

var notPublic = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
		"192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		// Inside 2000::/3, the only global unicast range: protocol assignments with Teredo, documentation, 6to4.
		"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

var globalV6 = netip.MustParsePrefix("2000::/3")

func public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.Zone() != "" || a.Is6() && !globalV6.Contains(a) {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}
