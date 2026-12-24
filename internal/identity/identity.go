// Package identity owns accounts, orgs, members, sessions, two-factor login, API tokens, the
// OAuth server, outgoing mail and the audit log.
//
// Rules that hold everywhere in this package:
//
//   - Secrets are 256-bit random and stored as hashes; short codes are stored as HMACs.
//   - Answers never tell whether an address has an account. Work that differs between known and
//     unknown addresses runs after the response, in background.
//   - A credential never carries authority of its own: every request reads the current role.
package identity

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
	"github.com/yvescomputer/lens/internal/keys"
	"github.com/yvescomputer/lens/internal/sigv4"
	"github.com/yvescomputer/lens/internal/store"
)

type Config struct {
	DB     *store.DB
	Keys   *keys.Ring
	Origin string // https://lens.yves.computer, no trailing slash

	Signups         string   // open|invite|closed; "" = open
	UnlimitedEmails []string // orgs owned by these users have no quota
	TrustedProxies  []string // CIDRs or addresses whose X-Forwarded-For is believed

	MailMode            string // ses|log
	MailFrom            string // "Lens <lens@example.com>"
	AWSRegion           string
	SESConfigurationSet string
	// AWS credentials. Empty = AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN.
	AWSAccessKeyID, AWSSecretAccessKey, AWSSessionToken string
	HTTPClient                                          *http.Client // for SES

	// OnOrgDeleted erases the org's datasets and everything other packages keep for it. It is
	// retried until it succeeds, so it must be idempotent. The org's data key is destroyed after.
	// Without it, deletions stay queued for a process that has it.
	OnOrgDeleted func(ctx context.Context, orgID string) error

	Now func() time.Time
}

type Service struct {
	cfg       Config
	db        *store.DB
	passwords *hasher
	limits    *limiter
	proxies   []netip.Prefix
	unlimited map[string]bool
	shortKey  []byte
	aws       sigv4.Credentials
	transport func(context.Context, core.Mail) error
	mailWake  chan struct{}

	stop    context.CancelFunc
	workers sync.WaitGroup
	bg      sync.WaitGroup
	bgSlots chan struct{}
}

var _ core.Identity = (*Service)(nil)

// New migrates the tables and starts the mail queue and the cleanup loop. Call Close to stop them.
func New(cfg Config) (*Service, error) { return newService(cfg, defaultArgon, true) }

func newService(cfg Config, argon argonParams, run bool) (*Service, error) {
	if cfg.DB == nil || cfg.Keys == nil {
		return nil, errors.New("identity: DB and Keys are required")
	}
	cfg.Origin = strings.TrimRight(cfg.Origin, "/")
	o, err := url.Parse(cfg.Origin)
	if err != nil || o.Host == "" || o.Path != "" || (o.Scheme != "https" && !(o.Scheme == "http" && isLoopbackHost(o.Hostname()))) {
		return nil, fmt.Errorf("identity: origin %q must be https://host (http only for localhost)", cfg.Origin)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 20 * time.Second}
	}
	switch cfg.Signups {
	case "":
		cfg.Signups = "open"
	case "open", "invite", "closed":
	default:
		return nil, fmt.Errorf("identity: signups must be open, invite or closed, not %q", cfg.Signups)
	}
	s := &Service{
		cfg: cfg, db: cfg.DB,
		passwords: newHasher(cfg.Keys.Pepper(), argon),
		limits:    newLimiter(cfg.Now),
		unlimited: map[string]bool{},
		shortKey:  cfg.Keys.MAC("identity/short"),
		mailWake:  make(chan struct{}, 1),
		bgSlots:   make(chan struct{}, 64),
	}
	for _, p := range cfg.TrustedProxies {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		pre, err := parsePrefix(p)
		if err != nil {
			return nil, fmt.Errorf("identity: trusted proxy %q: %w", p, err)
		}
		s.proxies = append(s.proxies, pre)
	}
	for _, e := range cfg.UnlimitedEmails {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			s.unlimited[e] = true
		}
	}
	switch cfg.MailMode {
	case "log":
		s.transport = logMail
	case "ses":
		s.transport = s.ses
		s.aws = sigv4.Credentials{AccessKey: cfg.AWSAccessKeyID, SecretKey: cfg.AWSSecretAccessKey, SessionToken: cfg.AWSSessionToken}
		if s.aws.AccessKey == "" {
			s.aws = sigv4.Credentials{AccessKey: os.Getenv("AWS_ACCESS_KEY_ID"), SecretKey: os.Getenv("AWS_SECRET_ACCESS_KEY"), SessionToken: os.Getenv("AWS_SESSION_TOKEN")}
		}
		if _, err := mail.ParseAddress(cfg.MailFrom); err != nil {
			return nil, fmt.Errorf("identity: mail from %q: %w", cfg.MailFrom, err)
		}
		if !regexp.MustCompile(`^[a-z0-9-]+$`).MatchString(cfg.AWSRegion) || s.aws.AccessKey == "" || s.aws.SecretKey == "" {
			return nil, errors.New("identity: mail mode ses needs AWS_REGION, AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY")
		}
	default:
		return nil, fmt.Errorf("identity: mail mode must be ses or log, not %q", cfg.MailMode)
	}
	if err := s.db.Migrate(context.Background(), "identity", schema); err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	s.stop = stop
	if run {
		s.workers.Go(func() { s.mailLoop(ctx) })
		s.workers.Go(func() { s.cleanupLoop(ctx) })
	}
	return s, nil
}

// Close stops the workers and waits for work that requests left in background. Queued mail
// stays in the database for the next start. Shut the HTTP server down first.
func (s *Service) Close() {
	s.bg.Wait()
	s.stop()
	s.workers.Wait()
}

// background runs fn after the response, so its duration is invisible to the caller.
func (s *Service) background(r *http.Request, what string, fn func(ctx context.Context) error) {
	ctx := context.WithoutCancel(r.Context())
	s.bgSlots <- struct{}{}
	s.bg.Go(func() {
		defer func() { <-s.bgSlots }()
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := fn(ctx); err != nil {
			slog.ErrorContext(ctx, "background work failed", "what", what, "error", err)
		}
	})
}

type handler func(http.ResponseWriter, *http.Request) error

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	err := h(w, r)
	var t *throttled
	if errors.As(err, &t) {
		err = t.write(w)
	}
	var o *oauthError
	if errors.As(err, &o) {
		o.write(w)
		return
	}
	if err != nil {
		httpx.Fail(w, r, err)
	}
}

func (s *Service) Routes(mux *http.ServeMux) {
	open := func(pattern string, h handler) { mux.Handle(pattern, h) }
	// Another site must not be able to start a sign-up or a sign-in in the visitor's browser.
	auth := func(pattern string, h handler) {
		mux.Handle(pattern, handler(func(w http.ResponseWriter, r *http.Request) error {
			if r.Header.Get("Origin") != "" {
				if err := s.checkOrigin(r); err != nil {
					return err
				}
			}
			return h(w, r)
		}))
	}
	// session routes refuse API tokens and OAuth grants: no token can reach account settings.
	// They read the whole body before they check the session, or a request that sends its body
	// slowly could still act minutes after the session was ended.
	session := func(pattern string, h func(http.ResponseWriter, *http.Request, *actor) error) {
		mux.Handle(pattern, handler(func(w http.ResponseWriter, r *http.Request) error {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
			if err != nil {
				return core.Errorf(400, "invalid_json", "The request body could not be read: "+err.Error(), "Send at most 64 KB.")
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			a, err := s.requireSession(r)
			if err != nil {
				return err
			}
			return h(w, r, a)
		}))
	}

	auth("POST /v1/auth/signup", s.signup)
	auth("POST /v1/auth/verify-email", s.verifyEmail)
	auth("POST /v1/auth/verify-email/resend", s.resendCode)
	auth("POST /v1/auth/login", s.login)
	auth("POST /v1/auth/login/2fa", s.loginSecondFactor)
	auth("POST /v1/auth/logout", s.logout)
	auth("POST /v1/auth/forgot", s.forgot)
	auth("POST /v1/auth/reset", s.reset)

	session("GET /v1/me", s.getMe)
	session("PATCH /v1/me", s.patchMe)
	session("DELETE /v1/me", s.deleteMe)
	session("POST /v1/me/password", s.changePassword)
	session("POST /v1/me/2fa/setup", s.setup2FA)
	session("POST /v1/me/2fa/enable", s.enable2FA)
	session("POST /v1/me/2fa/disable", s.disable2FA)
	session("POST /v1/me/2fa/recovery-codes", s.newRecoveryCodes)
	session("GET /v1/me/sessions", s.listSessions)
	session("DELETE /v1/me/sessions/{id}", s.deleteSession)

	session("PATCH /v1/orgs/{id}", s.patchOrg)
	session("GET /v1/members", s.listMembers)
	session("PATCH /v1/members/{user_id}", s.patchMember)
	session("DELETE /v1/members/{user_id}", s.deleteMember)
	session("GET /v1/invites", s.listInvites)
	session("POST /v1/invites", s.createInvite)
	session("DELETE /v1/invites/{id}", s.deleteInvite)
	session("POST /v1/invites/accept", s.acceptInvite)
	session("GET /v1/tokens", s.listTokens)
	session("POST /v1/tokens", s.createToken)
	session("DELETE /v1/tokens/{id}", s.deleteToken)
	session("GET /v1/audit", s.listAudit)

	session("POST /v1/setups", s.startSetup)
	session("GET /v1/setups", s.listSetups)
	session("DELETE /v1/setups/{id}", s.deleteSetup)
	open("GET /setup/{code}", s.showSetup)
	open("POST /v1/setups/claim", s.claimSetup)
	open("POST /v1/setups/steps", s.reportSetup)

	open("GET /.well-known/oauth-protected-resource", s.resourceMetadata)
	open("GET /.well-known/oauth-protected-resource/mcp", s.resourceMetadata)
	open("GET /.well-known/oauth-authorization-server", s.serverMetadata)
	open("POST /oauth/register", s.oauthRegister)
	open("GET /oauth/authorize", s.oauthAuthorize)
	open("POST /oauth/token", s.oauthToken)
	open("POST /oauth/revoke", s.oauthRevoke)
	open("POST /oauth/device", s.deviceStart)
	session("GET /v1/oauth/requests/{id}", s.getOAuthRequest)
	session("POST /v1/oauth/requests/{id}", s.answerOAuthRequest)
	session("GET /v1/oauth/grants", s.listGrants)
	session("DELETE /v1/oauth/grants/{id}", s.deleteGrant)
	session("GET /v1/oauth/device/{user_code}", s.getDevice)
	session("POST /v1/oauth/device/{user_code}", s.answerDevice)
}

// Unlimited reports whether an owner of the org is listed in UnlimitedEmails.
func (s *Service) Unlimited(ctx context.Context, orgID string) (bool, error) {
	if len(s.unlimited) == 0 {
		return false, nil
	}
	emails, err := s.strings(ctx, `SELECT u.email FROM members m JOIN users u ON u.id=m.user_id WHERE m.org_id=? AND m.role='owner'`, orgID)
	for _, e := range emails {
		if s.unlimited[e] {
			return true, err
		}
	}
	return false, err
}

// OrgEmails returns the verified addresses of all members.
func (s *Service) OrgEmails(ctx context.Context, orgID string) ([]string, error) {
	return s.strings(ctx, `SELECT u.email FROM members m JOIN users u ON u.id=m.user_id WHERE m.org_id=? ORDER BY u.email`, orgID)
}

// MemberEmail returns the address of one member, or "" when there is no such member.
func (s *Service) MemberEmail(ctx context.Context, orgID, userID string) (string, error) {
	list, err := s.strings(ctx, `SELECT u.email FROM members m JOIN users u ON u.id=m.user_id WHERE m.org_id=? AND m.user_id=?`, orgID, userID)
	return strings.Join(list, ""), err
}

func (s *Service) strings(ctx context.Context, query string, args ...any) ([]string, error) {
	return collect(ctx, s.db, func(rows *sql.Rows, v *string) error { return rows.Scan(v) }, query, args...)
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// collect never returns a nil slice, so lists encode as [] and not null.
func collect[T any](ctx context.Context, db querier, scan func(*sql.Rows, *T) error, query string, args ...any) ([]T, error) {
	out := []T{}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var v T
		if err := scan(rows, &v); err != nil {
			return out, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// changed runs a write and reports whether it touched a row. It is how single-use values are
// claimed: only one of two parallel requests can see true.
func changed(ctx context.Context, db querier, query string, args ...any) (bool, error) {
	res, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Service) nowMS() int64 { return s.cfg.Now().UnixMilli() }

func fromMS(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

func fromNullMS(ms sql.NullInt64) *time.Time {
	if !ms.Valid {
		return nil
	}
	t := fromMS(ms.Int64)
	return &t
}

var emailPattern = regexp.MustCompile(`^[a-z0-9.!#$%&'*+/=?^_{|}~-]{1,64}@([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9-]{2,63}$`)

func normalEmail(e string) (string, error) {
	e = strings.ToLower(strings.TrimSpace(e))
	if len(e) > 254 || !emailPattern.MatchString(e) {
		return "", core.Errorf(400, "invalid_email", "This is not a valid email address.", "Send an address like ada@example.com.")
	}
	return e, nil
}

// cleanName keeps names printable and refuses links, because names are shown in mails to others.
func cleanName(n, what string) (string, error) {
	n = strings.Join(strings.Fields(n), " ")
	bad := !utf8.ValidString(n) || strings.Contains(n, "://") || strings.ContainsFunc(n, func(r rune) bool {
		return !unicode.IsPrint(r)
	})
	if bad || n == "" || utf8.RuneCountInString(n) > 80 {
		return "", core.Errorf(400, "invalid_name", "The "+what+" is not valid.", "Use 1 to 80 printable characters and no links.")
	}
	return n, nil
}
