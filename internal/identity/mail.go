package identity

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/sigv4"
)

const (
	mailLifetime     = 24 * time.Hour
	codeMailLifetime = 15 * time.Minute // a code mail that arrives later is only confusing
	mailBatch        = 10
)

//go:embed mail.html
var mailHTML string

var mailTemplate = template.Must(template.New("mail").Parse(mailHTML))

// SendMail queues m. It is encrypted on disk, survives restarts and is retried until it is
// accepted or a day old.
func (s *Service) SendMail(ctx context.Context, m core.Mail) error {
	return s.queueMail(ctx, m, mailLifetime)
}

func (s *Service) queueMail(ctx context.Context, m core.Mail, lifetime time.Duration) error {
	if _, err := normalEmail(m.To); err != nil {
		return err
	}
	if m.URL != "" && !strings.HasPrefix(m.URL, "https://") && !strings.HasPrefix(m.URL, s.cfg.Origin+"/") {
		return fmt.Errorf("mail link %q is neither https nor on this server", m.URL)
	}
	if m.URL != "" && m.Button == "" {
		m.Button = "Open"
	}
	m.Subject = strings.Join(strings.Fields(m.Subject), " ")
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	now := s.cfg.Now()
	id := core.NewIDAt("mail", now)
	sealed, err := s.cfg.Keys.Seal("mail/"+id, b)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO mail_queue(id, sealed, next_at, expires_at) VALUES(?,?,?,?)`,
		id, sealed, now.UnixMilli(), now.Add(lifetime).UnixMilli())
	if err != nil {
		return err
	}
	select {
	case s.mailWake <- struct{}{}:
	default:
	}
	return nil
}

// mailTo is for mails that accompany an action which already happened: a failure is logged,
// not returned. Repeats of one kind are limited, because anyone can loop over an action that
// sends a mail. Kinds count separately, so a flood of one cannot hide another.
func (s *Service) mailTo(ctx context.Context, lifetime time.Duration, m core.Mail) {
	if _, err := s.limits.take(limitKey{"notice:" + m.To + ":" + m.Subject, policy{free: 20, base: 10 * time.Minute, max: time.Hour, forget: 24 * time.Hour}}); err != nil {
		slog.WarnContext(ctx, "mail left out: too many of this kind", "subject", m.Subject)
		return
	}
	if err := s.queueMail(ctx, m, lifetime); err != nil {
		slog.ErrorContext(ctx, "queueing mail failed", "subject", redactDigits(m.Subject), "error", err)
	}
}

var digitRuns = regexp.MustCompile(`\d{6}`)

func redactDigits(s string) string { return digitRuns.ReplaceAllString(s, "******") }

func (s *Service) mailLoop(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		for {
			n, err := s.deliverDue(ctx)
			if err != nil && ctx.Err() == nil {
				slog.Error("mail queue", "error", err)
			}
			if n < mailBatch || err != nil {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.mailWake:
		}
	}
}

type queuedMail struct {
	id       string
	sealed   []byte
	attempts int
}

// deliverDue sends up to one batch in parallel and returns how many mails were due.
func (s *Service) deliverDue(ctx context.Context) (int, error) {
	now := s.cfg.Now().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM mail_queue WHERE expires_at<=?`, now); err != nil {
		return 0, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, sealed, attempts FROM mail_queue WHERE next_at<=? ORDER BY next_at, id LIMIT ?`, now, mailBatch)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var batch []queuedMail
	for rows.Next() {
		var q queuedMail
		if err := rows.Scan(&q.id, &q.sealed, &q.attempts); err != nil {
			return 0, err
		}
		batch = append(batch, q)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	rows.Close()
	errs := make([]error, len(batch))
	var wg sync.WaitGroup
	for i, q := range batch {
		wg.Go(func() { errs[i] = s.deliver(ctx, q) })
	}
	wg.Wait()
	return len(batch), errors.Join(errs...)
}

// permanent marks a failure that a retry cannot fix.
type permanent struct{ error }

func (s *Service) deliver(ctx context.Context, q queuedMail) error {
	drop := func() error {
		_, err := s.db.ExecContext(context.WithoutCancel(ctx), `DELETE FROM mail_queue WHERE id=?`, q.id)
		return err
	}
	b, err := s.cfg.Keys.Open("mail/"+q.id, q.sealed)
	var m core.Mail
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	if err != nil {
		slog.Error("dropping unreadable mail", "id", q.id, "error", err)
		return drop()
	}
	err = s.transport(ctx, m)
	if err == nil {
		return drop()
	}
	if ctx.Err() != nil {
		return nil // shutting down; the mail stays queued
	}
	var p permanent
	if errors.As(err, &p) {
		slog.Error("mail was refused", "id", q.id, "error", err)
		return drop()
	}
	wait := min(5*time.Second<<min(q.attempts, 12), time.Hour)
	slog.Warn("mail will be retried", "id", q.id, "in", wait, "error", err)
	_, err = s.db.ExecContext(ctx, `UPDATE mail_queue SET attempts=attempts+1, next_at=? WHERE id=?`, s.cfg.Now().Add(wait).UnixMilli(), q.id)
	return err
}

func logMail(ctx context.Context, m core.Mail) error {
	slog.InfoContext(ctx, "mail (LENS_MAIL_MODE=log)", "to", m.To, "subject", m.Subject, "code", m.Code, "url", m.URL, "body", strings.Join(m.Body, "\n"))
	return nil
}

func (s *Service) render(m core.Mail) (text, html string, err error) {
	var h bytes.Buffer
	preview := m.Heading
	if len(m.Body) > 0 {
		preview = m.Body[0]
	}
	err = mailTemplate.Execute(&h, struct {
		core.Mail
		Preview, Origin string
	}{m, preview, s.cfg.Origin})
	parts := append([]string{m.Heading}, m.Body...)
	if m.Code != "" {
		parts = append(parts, m.Code)
	}
	if m.URL != "" {
		parts = append(parts, m.Button+":\n"+m.URL)
	}
	foot := "Lens\n" + s.cfg.Origin
	if m.Footer != "" {
		foot = m.Footer + "\n\n" + foot
	}
	return strings.Join(append(parts, foot), "\n\n") + "\n", h.String(), err
}

// ses sends one mail with the SES v2 SendEmail call. SES builds the MIME message, so user text
// can never inject headers.
func (s *Service) ses(ctx context.Context, m core.Mail) error {
	text, html, err := s.render(m)
	if err != nil {
		return permanent{err}
	}
	type content struct{ Data, Charset string }
	part := func(s string) content { return content{s, "UTF-8"} }
	req := map[string]any{
		"FromEmailAddress": s.cfg.MailFrom,
		"Destination":      map[string]any{"ToAddresses": []string{m.To}},
		"Content": map[string]any{"Simple": map[string]any{
			"Subject": part(m.Subject),
			"Body":    map[string]any{"Text": part(text), "Html": part(html)},
		}},
	}
	if s.cfg.SESConfigurationSet != "" {
		req["ConfigurationSetName"] = s.cfg.SESConfigurationSet
	}
	body, err := json.Marshal(req)
	if err != nil {
		return permanent{err}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "POST", "https://email."+s.cfg.AWSRegion+".amazonaws.com/v2/email/outbound-emails", bytes.NewReader(body))
	if err != nil {
		return permanent{err}
	}
	r.Header.Set("Content-Type", "application/json")
	sigv4.Sign(r, sha256.Sum256(body), s.aws, s.cfg.AWSRegion, "ses", time.Now())
	res, err := s.cfg.HTTPClient.Do(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	if res.StatusCode < 300 {
		return nil
	}
	err = fmt.Errorf("SES answered %d %s: %s", res.StatusCode, res.Header.Get("X-Amzn-ErrorType"), bytes.TrimSpace(answer))
	// 403 is a wrong key or clock and 429 is throttling: both can be fixed while the mail waits.
	if res.StatusCode < 500 && res.StatusCode != 403 && res.StatusCode != 408 && res.StatusCode != 429 {
		return permanent{err}
	}
	return err
}
