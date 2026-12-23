package identity

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
)

const (
	challengeLifetime = 10 * time.Minute
	challengeTries    = 5
)

// guessLimits throttles guessing against one account:
//
//   - per network, so one attacker is slowed down everywhere
//   - per account and network, which escalates to 15 minutes
//   - per account over all networks, against distributed guessing. Waits stay under a minute,
//     and browsers that signed in before skip it, so it cannot lock the owner out.
func (s *Service) guessLimits(r *http.Request, what, account, device string) []limitKey {
	net := network(s.ClientIP(r))
	own := net
	if device != "" {
		own = "device:" + device
	}
	keys := []limitKey{
		{what + ":" + account + ":" + own, policy{free: 5, base: 5 * time.Second, max: 15 * time.Minute, forget: 24 * time.Hour}},
	}
	if device == "" {
		keys = append(keys,
			limitKey{"guess-ip:" + net, policy{free: 30, base: 2 * time.Second, max: 5 * time.Minute, forget: time.Hour}},
			limitKey{what + ":" + account, policy{free: 50, base: time.Second, max: 45 * time.Second, forget: 24 * time.Hour}})
	}
	return keys
}

func (s *Service) login(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Email, Password, Client string }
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
	wrong := core.Errorf(401, "invalid_credentials", "The email address or password is wrong.", "Try again, or reset the password.")
	if len(in.Password) > maxPassword {
		return wrong
	}
	ctx := r.Context()
	device, err := s.knownDevice(r, email)
	if err != nil {
		return err
	}
	undo, err := s.limits.take(s.guessLimits(r, "login", email, device)...)
	if err != nil {
		return err
	}
	u, err := findUser(ctx, s.db, `u.email=?`, email)
	if err != nil {
		return err
	}
	pending, err := s.strings(ctx, `SELECT password_hash FROM signups WHERE email=? AND expires_at>? ORDER BY browser_hash=? DESC, created_at DESC LIMIT 1`,
		email, s.nowMS(), hashSecret(cookieValue(r, signupCookie)))
	if err != nil {
		return err
	}
	hash := "" // costs the same as a real one
	if u != nil {
		hash = u.passwordHash
	}
	ok, outdated, err := s.passwords.verify(ctx, hash, in.Password)
	if err != nil {
		return err
	}
	if !ok {
		if u != nil {
			ip := s.ClientIP(r)
			s.background(r, "audit", func(ctx context.Context) error {
				s.auditUser(ctx, u, ip, "auth.login_failed", "", map[string]any{"client": client})
				return nil
			})
		}
		// Sign-ups for a taken address are stored too, so this answer, its duration and the
		// throttle are the same with and without an account.
		if len(pending) > 0 {
			match, _, err := s.passwords.verify(ctx, pending[0], in.Password)
			if err != nil {
				return err
			}
			if match {
				return core.Errorf(403, "email_unverified", "Your email address is not confirmed yet.", "Enter the code from the mail, or request a new one.")
			}
		}
		return wrong
	}
	undo()
	if outdated {
		if fresh, err := s.passwords.hash(ctx, in.Password); err == nil {
			ok, err := changed(ctx, s.db, `UPDATE users SET password_hash=? WHERE id=? AND password_hash=?`, fresh, u.id, u.passwordHash)
			if err != nil {
				return err
			}
			if ok {
				u.passwordHash = fresh
			}
		}
	}
	if !u.twoFactor() {
		return s.signIn(w, r, u, client, "password")
	}
	challenge := newSecret(prefixChallenge)
	// As in newSession: a reset may have happened since the password was checked.
	fresh, err := changed(ctx, s.db, `INSERT INTO login_challenges(hash, user_id, client, expires_at) SELECT ?,id,?,? FROM users WHERE id=? AND password_hash=?`,
		hashSecret(challenge), client, s.nowMS()+challengeLifetime.Milliseconds(), u.id, u.passwordHash)
	if err != nil {
		return err
	}
	if !fresh {
		return errUnauthorized("Your password just changed.")
	}
	httpx.JSON(w, 200, map[string]any{"status": "2fa_required", "challenge": challenge})
	return nil
}

func (s *Service) loginSecondFactor(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Challenge, Code, Client string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	ctx, hash := r.Context(), hashSecret(in.Challenge)
	expired := core.Errorf(401, "challenge_expired", "This sign-in has expired.", "Start again with your email address and password.")
	var userID, client string
	err := s.db.QueryRowContext(ctx, `SELECT user_id, client FROM login_challenges WHERE hash=? AND expires_at>? AND tries<?`, hash, s.nowMS(), challengeTries).Scan(&userID, &client)
	if errors.Is(err, sql.ErrNoRows) {
		return expired
	}
	if err != nil {
		return err
	}
	if in.Client != "" {
		client = in.Client
	}
	if client, err = s.clientKind(r, client); err != nil {
		return err
	}
	u, err := findUser(ctx, s.db, `u.id=?`, userID)
	if err != nil {
		return err
	}
	if u == nil || !u.twoFactor() {
		return expired
	}
	device, err := s.knownDevice(r, u.email)
	if err != nil {
		return err
	}
	undo, err := s.limits.take(s.guessLimits(r, "2fa", u.id, device)...)
	if err != nil {
		return err
	}
	// Count the try before checking, so parallel requests cannot get extra ones.
	var tries int
	err = s.db.QueryRowContext(ctx, `UPDATE login_challenges SET tries=tries+1 WHERE hash=? AND expires_at>? AND tries<? RETURNING tries`, hash, s.nowMS(), challengeTries).Scan(&tries)
	if errors.Is(err, sql.ErrNoRows) {
		return expired
	}
	if err != nil {
		return err
	}
	method, err := s.useSecondFactor(ctx, u, in.Code)
	if err != nil {
		if errors.Is(err, errWrongCode) {
			s.auditUser(ctx, u, s.ClientIP(r), "auth.2fa_failed", "", nil)
			if tries == 3 { // fewer are usually typos
				s.warnSecondFactor(ctx, u)
			}
		}
		return err
	}
	undo()
	ok, err := changed(ctx, s.db, `DELETE FROM login_challenges WHERE hash=?`, hash)
	if err != nil {
		return err
	}
	if !ok {
		return expired
	}
	return s.signIn(w, r, u, client, "password+"+method)
}

// warnSecondFactor tells the owner, at most once a day, that someone who fails the second
// factor already has the password.
func (s *Service) warnSecondFactor(ctx context.Context, u *user) {
	if _, err := s.limits.take(limitKey{"2fa-warn:" + u.id, policy{free: 1, base: 24 * time.Hour, max: 24 * time.Hour, forget: 25 * time.Hour}}); err != nil {
		return
	}
	s.mailTo(ctx, mailLifetime, core.Mail{
		To: u.email, Subject: "Failed sign-ins to Lens", Heading: "Someone may know your password",
		Body: []string{
			"Several sign-ins to your account used the right password but a wrong two-factor code. Your account is still protected by the second factor.",
			"If this was not you, set a new password now.",
		},
		Button: "Reset password", URL: s.cfg.Origin + "/forgot",
	})
}

var errWrongCode = core.Errorf(401, "invalid_code", "The two-factor code is wrong or was already used.", "Wait for the next code in your authenticator app, or use a recovery code.")

// useSecondFactor accepts a TOTP code or a recovery code and burns it.
func (s *Service) useSecondFactor(ctx context.Context, u *user, code string) (method string, err error) {
	code = strings.ToLower(strings.NewReplacer(" ", "", "-", "").Replace(code))
	if len(code) == 6 {
		secret, err := s.cfg.Keys.Open(totpContext(u.id), u.totpSecret)
		if err != nil {
			return "", err
		}
		if step, ok := totpStep(secret, code, s.cfg.Now()); ok {
			ok, err := changed(ctx, s.db, `UPDATE users SET totp_last_step=? WHERE id=? AND totp_last_step<?`, step, u.id, step)
			if err != nil || ok {
				return "totp", err
			}
		}
		return "", errWrongCode
	}
	ok, err := changed(ctx, s.db, `DELETE FROM recovery_codes WHERE user_id=? AND hash=?`, u.id, s.hashShort("recovery", u.id, code))
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errWrongCode
	}
	var left int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM recovery_codes WHERE user_id=?`, u.id).Scan(&left); err != nil {
		return "", err
	}
	s.mailRecoveryUsed(ctx, u, left)
	return "recovery_code", nil
}

func (s *Service) forgot(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Email string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	email, err := normalEmail(in.Email)
	if err != nil {
		return err
	}
	device, err := s.knownDevice(r, email)
	if err != nil {
		return err
	}
	limits := s.mailLimits(r, "reset", email)
	if device != "" { // others asking for this address must not use up the owner's requests
		limits[1].key = "mail-reset-device:" + device
	}
	if _, err := s.limits.take(limits...); err != nil {
		return err
	}
	ip := s.ClientIP(r)
	s.background(r, "forgot password", func(ctx context.Context) error {
		u, err := findUser(ctx, s.db, `u.email=?`, email)
		if err != nil || u == nil {
			return err
		}
		s.auditUser(ctx, u, ip, "auth.password_reset_request", "", nil)
		return s.startReset(ctx, u, "Reset your password")
	})
	accepted(w, "ok")
	return nil
}

func (s *Service) startReset(ctx context.Context, u *user, heading string) error {
	token := newSecret(prefixReset)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO password_resets(hash, user_id, expires_at) VALUES(?,?,?)`,
		hashSecret(token), u.id, s.nowMS()+resetLifetime.Milliseconds()); err != nil {
		return err
	}
	return s.queueMail(ctx, core.Mail{
		To: u.email, Subject: heading, Heading: heading,
		Body:   []string{"Use this link to choose a new password for Lens. It works once, for 30 minutes."},
		Button: "Choose password", URL: s.cfg.Origin + "/reset?token=" + token,
		Footer: "If you did not ask for this, ignore this mail. Your password stays as it is.",
	}, resetLifetime)
}

func (s *Service) reset(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Token, Password string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	ctx, hash := r.Context(), hashSecret(in.Token)
	invalid := core.Errorf(400, "invalid_token", "This reset link was used already or has expired.", "Request a new one.")
	u, err := findUser(ctx, s.db, `u.id=(SELECT user_id FROM password_resets WHERE hash=? AND expires_at>?)`, hash, s.nowMS())
	if err != nil {
		return err
	}
	if u == nil {
		return invalid
	}
	if err := checkNewPassword(in.Password, u.email); err != nil {
		return err
	}
	fresh, err := s.passwords.hash(ctx, in.Password)
	if err != nil {
		return err
	}
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		ok, err := changed(ctx, tx, `DELETE FROM password_resets WHERE hash=? AND expires_at>?`, hash, s.nowMS())
		if err != nil {
			return err
		}
		if !ok {
			return invalid
		}
		return s.setPassword(ctx, tx, u.id, fresh, "")
	}); err != nil {
		return err
	}
	// The owner proved access to the mailbox: clear what an attacker's guessing left behind,
	// and give this browser its own throttle from now on.
	s.limits.reset("login:"+u.email, "login:"+u.email+":"+network(s.ClientIP(r)), "2fa:"+u.id, "2fa:"+u.id+":"+network(s.ClientIP(r)))
	if err := s.trustBrowser(w, r, u); err != nil {
		return err
	}
	s.auditUser(ctx, u, s.ClientIP(r), "auth.password_reset", "", nil)
	s.mailPasswordChanged(ctx, u)
	httpx.JSON(w, 200, map[string]any{"status": "ok"})
	return nil
}

// setPassword also ends everything that was started with the old one: sessions (but keepSession),
// half-finished sign-ins, reset links and approved device logins.
func (s *Service) setPassword(ctx context.Context, tx *sql.Tx, userID, hash, keepSession string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash=? WHERE id=?`, hash, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id=? AND id<>?`, userID, keepSession); err != nil {
		return err
	}
	for _, table := range []string{"login_challenges", "password_resets", "device_codes"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE user_id=?`, userID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) trustBrowser(w http.ResponseWriter, r *http.Request, u *user) error {
	v := cookieValue(r, deviceCookie)
	if v == "" {
		v = newSecret("")
	}
	setCookie(w, deviceCookie, v, deviceLifetime)
	_, err := s.db.ExecContext(r.Context(), `INSERT INTO devices(user_id, hash, last_seen_at) VALUES(?,?,?) ON CONFLICT DO UPDATE SET last_seen_at=excluded.last_seen_at`,
		u.id, s.hashShort("device-cookie", v), s.nowMS())
	return err
}
