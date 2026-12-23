package identity

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
)

const (
	signupCookie   = "__Host-lens-signup"
	signupLifetime = 24 * time.Hour
	codeLifetime   = 15 * time.Minute
	resetLifetime  = 30 * time.Minute
	codeTries      = 5
	maxSignups     = 5 // open sign-ups per address
	noCode         = 0 // code_expires_at of a sign-up that cannot be confirmed
)

func (s *Service) mailLimits(r *http.Request, kind, email string) []limitKey {
	return []limitKey{
		{"mail-ip:" + network(s.ClientIP(r)), policy{free: 15, base: time.Minute, max: time.Hour, forget: 6 * time.Hour}},
		{"mail-" + kind + ":" + email, policy{free: 5, base: 10 * time.Minute, max: time.Hour, forget: 24 * time.Hour}},
	}
}

func accepted(w http.ResponseWriter, status string) {
	httpx.JSON(w, http.StatusAccepted, map[string]any{"status": status})
}

func (s *Service) signup(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Email, Password, Name string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	if s.cfg.Signups == "closed" {
		return core.Errorf(403, "signups_closed", "This Lens server does not take new accounts.", "Ask its operator for access, or run your own.")
	}
	email, err := normalEmail(in.Email)
	if err != nil {
		return err
	}
	if in.Name == "" {
		in.Name, _, _ = strings.Cut(email, "@")
	}
	if in.Name, err = cleanName(in.Name, "name"); err != nil {
		return err
	}
	if err := checkNewPassword(in.Password, email); err != nil {
		return err
	}
	if _, err := s.limits.take(s.mailLimits(r, "code", email)...); err != nil {
		return err
	}
	hash, err := s.passwords.hash(r.Context(), in.Password)
	if err != nil {
		return err
	}
	browser := cookieValue(r, signupCookie)
	if browser == "" {
		browser = newSecret("")
	}
	setCookie(w, signupCookie, browser, signupLifetime)
	s.background(r, "signup", func(ctx context.Context) error {
		return s.startSignup(ctx, email, in.Name, hash, hashSecret(browser))
	})
	accepted(w, "verify_email")
	return nil
}

func (s *Service) startSignup(ctx context.Context, email, name, hash string, browser []byte) error {
	now := s.nowMS()
	u, err := findUser(ctx, s.db, `u.email=?`, email)
	if err != nil {
		return err
	}
	invited := true
	if s.cfg.Signups == "invite" {
		if err := s.db.QueryRowContext(ctx, `SELECT count(*)>0 FROM invites WHERE email=? AND expires_at>?`, email, now).Scan(&invited); err != nil {
			return err
		}
	}
	// A sign-up that leads nowhere is stored as well, but without a code. Otherwise a sign-in
	// with the password just chosen would tell whether the address has an account.
	id, code, codeExpires := core.NewIDAt("sgn", s.cfg.Now()), randomFrom(digits, 6), now+codeLifetime.Milliseconds()
	if u != nil || !invited {
		codeExpires = noCode
	}
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM signups WHERE email=? AND browser_hash=?`, email, browser); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO signups(id, email, name, password_hash, browser_hash, code_hash, code_expires_at, created_at, expires_at) VALUES(?,?,?,?,?,?,?,?,?)`,
			id, email, name, hash, browser, s.hashShort("verify", id, code), codeExpires, now, now+signupLifetime.Milliseconds()); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM signups WHERE id IN (SELECT id FROM signups WHERE email=? ORDER BY created_at DESC, id DESC LIMIT -1 OFFSET ?)`, email, maxSignups)
		return err
	}); err != nil {
		return err
	}
	switch {
	case u != nil:
		return s.queueMail(ctx, core.Mail{
			To: email, Subject: "You already have a Lens account", Heading: "You already have an account",
			Body: []string{
				"Someone, probably you, tried to sign up for Lens with this address. It already has an account, so nothing changed.",
				"Sign in with your password. If you forgot it, you can set a new one from the sign-in page.",
			},
			Button: "Sign in", URL: s.cfg.Origin + "/login",
		}, mailLifetime)
	case !invited:
		return s.queueMail(ctx, core.Mail{
			To: email, Subject: "This Lens server is invite only", Heading: "You need an invite",
			Body: []string{
				"Someone, probably you, tried to sign up for Lens with this address. New accounts on this server need an invite to an org.",
				"Ask an owner or admin of the org to invite this address, then sign up again.",
			},
		}, mailLifetime)
	}
	return s.mailCode(ctx, email, code)
}

func (s *Service) mailCode(ctx context.Context, email, code string) error {
	return s.queueMail(ctx, core.Mail{
		To: email, Subject: code + " is your Lens code", Heading: "Confirm your email address",
		Body:   []string{"Enter this code to finish signing up for Lens. It works for 15 minutes."},
		Code:   code,
		Button: "Confirm address", URL: s.cfg.Origin + "/verify?" + url.Values{"email": {email}, "code": {code}}.Encode(),
		Footer: "If you did not sign up, ignore this mail and do not share the code. No account is created without it.",
	}, codeMailLifetime)
}

func (s *Service) resendCode(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Email string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	email, err := normalEmail(in.Email)
	if err != nil {
		return err
	}
	if _, err := s.limits.take(s.mailLimits(r, "code", email)...); err != nil {
		return err
	}
	browser := hashSecret(cookieValue(r, signupCookie))
	s.background(r, "resend code", func(ctx context.Context) error {
		ids, err := s.strings(ctx, `SELECT id FROM signups WHERE email=? AND expires_at>? AND code_expires_at>? ORDER BY browser_hash=? DESC, created_at DESC, id DESC LIMIT 1`, email, s.nowMS(), noCode, browser)
		if err != nil || len(ids) == 0 {
			return err
		}
		code := randomFrom(digits, 6)
		ok, err := changed(ctx, s.db, `UPDATE signups SET code_hash=?, code_expires_at=?, tries=0, browser_tries=0 WHERE id=?`,
			s.hashShort("verify", ids[0], code), s.nowMS()+codeLifetime.Milliseconds(), ids[0])
		if err != nil || !ok {
			return err
		}
		return s.mailCode(ctx, email, code)
	})
	accepted(w, "verify_email")
	return nil
}

type attempt struct {
	id, name, passwordHash string
	browser, code          []byte
	codeExpires            int64
	tries, browserTries    int
}

func (s *Service) verifyEmail(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Email, Code, Client string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	client, err := s.clientKind(r, in.Client)
	if err != nil {
		return err
	}
	email, err := normalEmail(in.Email)
	if err != nil {
		return err
	}
	ctx := r.Context()
	attempts, err := collect(ctx, s.db, func(rows *sql.Rows, a *attempt) error {
		return rows.Scan(&a.id, &a.name, &a.passwordHash, &a.browser, &a.code, &a.codeExpires, &a.tries, &a.browserTries)
	}, `SELECT id, name, password_hash, browser_hash, code_hash, code_expires_at, tries, browser_tries FROM signups WHERE email=? AND expires_at>? AND code_expires_at>? ORDER BY created_at DESC`, email, s.nowMS(), noCode)
	if err != nil {
		return err
	}
	// The browser that signed up may only confirm its own sign-up, and has its own count of
	// tries, so a stranger can neither slip in their password nor use up the owner's tries.
	browser := hashSecret(cookieValue(r, signupCookie))
	own := false
	for _, a := range attempts {
		own = own || subtle.ConstantTimeCompare(a.browser, browser) == 1
	}
	column := "tries"
	if own {
		column = "browser_tries"
	}
	// The keys must not depend on whether a sign-up was found, or the throttle would tell that
	// the address has no account yet. The last one bounds parallel guesses from many networks.
	caller := network(s.ClientIP(r))
	if cookieValue(r, signupCookie) != "" {
		caller = string(browser)
	}
	undo, err := s.limits.take(
		limitKey{"verify-ip:" + network(s.ClientIP(r)), policy{free: 20, base: 30 * time.Second, max: 15 * time.Minute, forget: time.Hour}},
		limitKey{"verify:" + email + ":" + caller, policy{free: codeTries, base: 30 * time.Second, max: 15 * time.Minute, forget: time.Hour}},
		limitKey{"verify:" + email, policy{free: 30, base: time.Second, max: 45 * time.Second, forget: time.Hour}})
	if err != nil {
		return err
	}
	code := strings.Join(strings.Fields(in.Code), "")
	var hit *attempt
	for i := range attempts {
		a := &attempts[i]
		mine := subtle.ConstantTimeCompare(a.browser, browser) == 1
		tries := a.tries
		if own {
			tries = a.browserTries
		}
		if own == mine && a.codeExpires > s.nowMS() && tries < codeTries && subtle.ConstantTimeCompare(a.code, s.hashShort("verify", a.id, code)) == 1 {
			hit = a
		}
	}
	if hit == nil {
		s.background(r, "count tries", func(ctx context.Context) error {
			_, err := s.db.ExecContext(ctx, `UPDATE signups SET `+column+`=`+column+`+1 WHERE email=? AND (?=0 OR browser_hash=?)`, email, own, browser)
			return err
		})
		return core.Errorf(400, "invalid_code", "The code is wrong or has expired.", "Check the newest mail, or request a new code.")
	}
	// The address is confirmed, but the password may be a stranger's: another browser signed up,
	// or several people did. Then the owner has to choose one by mail. Apps keep no cookies, and
	// ask for the code only after they sent the password themselves.
	password := hit.passwordHash
	if !own && (client == clientWeb || len(attempts) > 1) {
		password = ""
	}
	var u *user
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		ok, err := changed(ctx, tx, `DELETE FROM signups WHERE id=? AND code_hash=?`, hit.id, hit.code)
		if err != nil {
			return err
		}
		if !ok {
			return core.Errorf(400, "invalid_code", "The code was already used.", "Sign in instead.")
		}
		if _, err := tx.Exec(`DELETE FROM signups WHERE email=?`, email); err != nil {
			return err
		}
		u, err = s.createUser(ctx, tx, email, hit.name, password)
		return err
	}); err != nil {
		return err
	}
	undo()
	s.auditUser(ctx, u, s.ClientIP(r), "account.create", u.id, nil)
	if password == "" {
		if err := s.startReset(ctx, u, "Choose your password"); err != nil {
			return err
		}
	}
	setCookie(w, signupCookie, "", 0)
	return s.signIn(w, r, u, client, "signup")
}

// createUser makes the account and its first org.
func (s *Service) createUser(ctx context.Context, tx *sql.Tx, email, name, passwordHash string) (*user, error) {
	existing, err := findUser(ctx, tx, `u.email=?`, email)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, core.Errorf(409, "account_exists", "This address already has an account.", "Sign in instead.")
	}
	u := &user{id: core.NewIDAt("usr", s.cfg.Now()), email: email, name: name, passwordHash: passwordHash, created: s.nowMS()}
	if _, err := tx.ExecContext(ctx, `INSERT INTO users(id, email, name, password_hash, created_at) VALUES(?,?,?,?,?)`, u.id, u.email, u.name, u.passwordHash, u.created); err != nil {
		return nil, err
	}
	return u, s.ensureOrg(ctx, tx, u.id)
}

// ensureOrg gives a user without any org a new one of their own, so nobody ends up in an
// account that can do nothing.
func (s *Service) ensureOrg(ctx context.Context, tx *sql.Tx, userID string) error {
	var name string
	err := tx.QueryRowContext(ctx, `SELECT name FROM users WHERE id=? AND NOT EXISTS (SELECT 1 FROM members WHERE user_id=users.id)`, userID).Scan(&name)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	id := core.NewIDAt("org", s.cfg.Now())
	if _, err := tx.ExecContext(ctx, `INSERT INTO orgs(id, name, created_at) VALUES(?,?,?)`, id, name+"'s org", s.nowMS()); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO members(org_id, user_id, role, created_at) VALUES(?,?,?,?)`, id, userID, core.RoleOwner, s.nowMS())
	return err
}

// CreateVerifiedUser makes an account without the mail round trip, for the server's operator.
// It works regardless of the sign-up mode.
func (s *Service) CreateVerifiedUser(ctx context.Context, email, name, password string) (userID, orgID string, err error) {
	if email, err = normalEmail(email); err != nil {
		return "", "", err
	}
	if name == "" {
		name, _, _ = strings.Cut(email, "@")
	}
	if name, err = cleanName(name, "name"); err != nil {
		return "", "", err
	}
	if err = checkNewPassword(password, email); err != nil {
		return "", "", err
	}
	hash, err := s.passwords.hash(ctx, password)
	if err != nil {
		return "", "", err
	}
	var u *user
	if err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if u, err = s.createUser(ctx, tx, email, name, hash); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM signups WHERE email=?`, email); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT org_id FROM members WHERE user_id=?`, u.id).Scan(&orgID)
	}); err != nil {
		return "", "", err
	}
	s.audit(ctx, []string{orgID}, "server operator", "system", "", "account.create", u.id, nil)
	return u.id, orgID, nil
}
