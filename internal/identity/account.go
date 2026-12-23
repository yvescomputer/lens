package identity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
)

const (
	recoveryCodes   = 10
	pendingLifetime = 10 * time.Minute
)

func totpContext(userID string) string { return "user/" + userID + "/totp" }

func (s *Service) getMe(w http.ResponseWriter, r *http.Request, a *actor) error {
	orgs, err := s.orgsOf(r.Context(), a.UserID)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"user": a.user.json(), "orgs": orgs})
	return nil
}

func (s *Service) patchMe(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct{ Name string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	name, err := cleanName(in.Name, "name")
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(r.Context(), `UPDATE users SET name=? WHERE id=?`, name, a.UserID); err != nil {
		return err
	}
	a.user.name = name
	return s.getMe(w, r, a)
}

// reauth asks for the password again, and for a second factor when code is not nil and
// two-factor is on. The throttle is per session: someone at a stolen session cannot guess the
// password, and cannot slow the owner down elsewhere.
func (s *Service) reauth(ctx context.Context, a *actor, password string, code *string) error {
	undo, err := s.limits.take(limitKey{"reauth:" + a.session.id, policy{free: 5, base: 10 * time.Second, max: 15 * time.Minute, forget: 24 * time.Hour}})
	if err != nil {
		return err
	}
	ok := false
	if len(password) <= maxPassword {
		if ok, _, err = s.passwords.verify(ctx, a.user.passwordHash, password); err != nil {
			return err
		}
	}
	if !ok {
		s.auditUser(ctx, a.user, a.session.ip, "auth.reauth_failed", "", nil)
		return core.Errorf(403, "wrong_password", "The password is wrong.", "Try again, or reset it from the sign-in page.")
	}
	if code != nil && a.user.twoFactor() {
		if *code == "" {
			undo()
			return core.Errorf(403, "2fa_required", "This needs a two-factor code.", "Send code from your authenticator app or a recovery code.")
		}
		if _, err := s.useSecondFactor(ctx, a.user, *code); err != nil {
			if errors.Is(err, errWrongCode) {
				// 403: the session itself is fine.
				return core.Errorf(403, errWrongCode.Code, errWrongCode.Message, errWrongCode.Hint)
			}
			return err
		}
	}
	undo()
	return nil
}

func ok(w http.ResponseWriter) error {
	httpx.JSON(w, 200, map[string]any{"status": "ok"})
	return nil
}

func (s *Service) changePassword(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct{ Current, New string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	if err := s.reauth(ctx, a, in.Current, nil); err != nil {
		return err
	}
	if in.New == in.Current {
		return core.Errorf(400, "weak_password", "The new password is the same as the current one.", "Choose a different one.")
	}
	if err := checkNewPassword(in.New, a.user.email); err != nil {
		return err
	}
	hash, err := s.passwords.hash(ctx, in.New)
	if err != nil {
		return err
	}
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := a.stillSignedIn(ctx, tx); err != nil {
			return err
		}
		return s.setPassword(ctx, tx, a.UserID, hash, a.session.id)
	}); err != nil {
		return err
	}
	if err := s.rotate(w, r, a); err != nil {
		return err
	}
	s.auditUser(ctx, a.user, s.ClientIP(r), "auth.password_change", "", nil)
	s.mailPasswordChanged(ctx, a.user)
	return ok(w)
}

func (s *Service) setup2FA(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct{ Password string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	if a.user.twoFactor() {
		return core.Errorf(409, "2fa_already_on", "Two-factor is already on.", "Turn it off first to move to another authenticator app.")
	}
	if err := s.reauth(r.Context(), a, in.Password, nil); err != nil {
		return err
	}
	secret := newTOTPSecret()
	sealed, err := s.cfg.Keys.Seal(totpContext(a.UserID), secret)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(r.Context(), `UPDATE users SET totp_pending=?, totp_pending_until=? WHERE id=?`,
		sealed, s.nowMS()+pendingLifetime.Milliseconds(), a.UserID); err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"secret": totpEncoding.EncodeToString(secret), "otpauth_uri": totpURI(secret, a.user.email)})
	return nil
}

func (s *Service) enable2FA(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct{ Code string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	undo, err := s.limits.take(limitKey{"2fa-enable:" + a.session.id, policy{free: 5, base: 10 * time.Second, max: 15 * time.Minute, forget: time.Hour}})
	if err != nil {
		return err
	}
	var sealed []byte
	err = s.db.QueryRowContext(ctx, `SELECT totp_pending FROM users WHERE id=? AND totp_secret IS NULL AND totp_pending IS NOT NULL AND totp_pending_until>?`, a.UserID, s.nowMS()).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return core.Errorf(409, "2fa_not_set_up", "There is no two-factor setup to confirm.", "Start with POST /v1/me/2fa/setup. It stays open for 10 minutes.")
	}
	if err != nil {
		return err
	}
	secret, err := s.cfg.Keys.Open(totpContext(a.UserID), sealed)
	if err != nil {
		return err
	}
	step, valid := totpStep(secret, strings.Join(strings.Fields(in.Code), ""), s.cfg.Now())
	if !valid {
		return core.Errorf(400, "invalid_code", "The code does not match.", "Check that the clock of your phone is right, then enter the current code.")
	}
	var codes []string
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := a.stillSignedIn(ctx, tx); err != nil {
			return err
		}
		// Storing the step means the code just typed cannot be used again to sign in.
		done, err := changed(ctx, tx, `UPDATE users SET totp_secret=totp_pending, totp_pending=NULL, totp_last_step=? WHERE id=? AND totp_secret IS NULL AND totp_pending=?`, step, a.UserID, sealed)
		if err != nil {
			return err
		}
		if !done {
			return core.Errorf(409, "2fa_already_on", "Two-factor was just changed elsewhere.", "Reload the page.")
		}
		codes, err = s.replaceRecoveryCodes(ctx, tx, a.UserID)
		return err
	}); err != nil {
		return err
	}
	undo()
	return s.secondFactorChanged(w, r, a, "auth.2fa_enable", "Two-factor is on", "Two-factor sign-in was turned on for your Lens account.", map[string]any{"recovery_codes": codes})
}

func (s *Service) disable2FA(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct{ Password, Code string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	if !a.user.twoFactor() {
		return errNo2FA
	}
	if err := s.reauth(ctx, a, in.Password, &in.Code); err != nil {
		return err
	}
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := a.stillSignedIn(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE users SET totp_secret=NULL, totp_pending=NULL WHERE id=?`, a.UserID); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM recovery_codes WHERE user_id=?`, a.UserID)
		return err
	}); err != nil {
		return err
	}
	return s.secondFactorChanged(w, r, a, "auth.2fa_disable", "Two-factor is off", "Two-factor sign-in was turned off for your Lens account.", map[string]any{"status": "ok"})
}

var errNo2FA = core.Errorf(409, "2fa_off", "Two-factor is not on.", "Turn it on with POST /v1/me/2fa/setup.")

func (s *Service) newRecoveryCodes(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct{ Password, Code string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	if !a.user.twoFactor() {
		return errNo2FA
	}
	if err := s.reauth(ctx, a, in.Password, &in.Code); err != nil {
		return err
	}
	var codes []string
	if err := s.db.Tx(ctx, func(tx *sql.Tx) (err error) {
		if err := a.stillSignedIn(ctx, tx); err != nil {
			return err
		}
		codes, err = s.replaceRecoveryCodes(ctx, tx, a.UserID)
		return err
	}); err != nil {
		return err
	}
	return s.secondFactorChanged(w, r, a, "auth.recovery_codes_create", "New recovery codes", "New recovery codes were created for your Lens account. The old ones no longer work.", map[string]any{"recovery_codes": codes})
}

func (s *Service) secondFactorChanged(w http.ResponseWriter, r *http.Request, a *actor, action, title, text string, answer map[string]any) error {
	if err := s.rotate(w, r, a); err != nil {
		return err
	}
	s.auditUser(r.Context(), a.user, s.ClientIP(r), action, "", nil)
	s.mailAccountChange(r.Context(), a.user, title, text)
	httpx.JSON(w, 200, answer)
	return nil
}

func (s *Service) replaceRecoveryCodes(ctx context.Context, tx *sql.Tx, userID string) ([]string, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id=?`, userID); err != nil {
		return nil, err
	}
	codes := make([]string, recoveryCodes)
	for i := range codes {
		c := randomFrom(recoveryCodeAlphabet, 12)
		codes[i] = c[:4] + "-" + c[4:8] + "-" + c[8:]
		if _, err := tx.ExecContext(ctx, `INSERT INTO recovery_codes(user_id, hash) VALUES(?,?)`, userID, s.hashShort("recovery", userID, c)); err != nil {
			return nil, err
		}
	}
	return codes, nil
}

func (s *Service) mailPasswordChanged(ctx context.Context, u *user) {
	s.mailAccountChange(ctx, u, "Your password was changed", "The password of your Lens account was changed. All other sessions were ended. API tokens and connected apps keep working; review them if you suspect someone else had access.")
}

func (s *Service) mailRecoveryUsed(ctx context.Context, u *user, left int) {
	s.mailAccountChange(ctx, u, "A recovery code was used", fmt.Sprintf("A recovery code was used for your Lens account. %d are left. Create new ones in your account settings when you run low.", left))
}

func (s *Service) mailAccountChange(ctx context.Context, u *user, title, text string) {
	s.mailTo(ctx, mailLifetime, core.Mail{
		To: u.email, Subject: title, Heading: title,
		Body: []string{
			text,
			"Time: " + s.cfg.Now().UTC().Format("2 January 2006, 15:04 UTC"),
			"If this was not you, reset your password now.",
		},
		Button: "Reset password", URL: s.cfg.Origin + "/forgot",
	})
}

func (s *Service) deleteMe(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct{ Password, Code string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	if err := s.reauth(ctx, a, in.Password, &in.Code); err != nil {
		return err
	}
	var gone, left []string
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := a.stillSignedIn(ctx, tx); err != nil {
			return err
		}
		var err error
		text := func(rows *sql.Rows, v *string) error { return rows.Scan(v) }
		if gone, err = collect(ctx, tx, text, `SELECT org_id FROM members m WHERE user_id=? AND role='owner'
			AND NOT EXISTS (SELECT 1 FROM members o WHERE o.org_id=m.org_id AND o.role='owner' AND o.user_id<>m.user_id)`, a.UserID); err != nil {
			return err
		}
		for _, org := range gone {
			others, err := collect(ctx, tx, text, `SELECT user_id FROM members WHERE org_id=? AND user_id<>?`, org, a.UserID)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM orgs WHERE id=?`, org); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO org_deletions(org_id, created_at) VALUES(?,?)`, org, s.nowMS()); err != nil {
				return err
			}
			for _, id := range others {
				if err := s.ensureOrg(ctx, tx, id); err != nil {
					return err
				}
			}
		}
		if left, err = collect(ctx, tx, text, `SELECT org_id FROM members WHERE user_id=?`, a.UserID); err != nil {
			return err
		}
		_, err = tx.Exec(`DELETE FROM users WHERE id=?`, a.UserID)
		return err
	}); err != nil {
		return err
	}
	s.audit(ctx, left, a.user.email, "session", s.ClientIP(r), "account.delete", a.UserID, nil)
	s.mailTo(ctx, mailLifetime, core.Mail{
		To: a.user.email, Subject: "Your Lens account was deleted", Heading: "Your account was deleted",
		Body: []string{"Your Lens account and the orgs that only you owned are gone, including their logs. This cannot be undone."},
	})
	s.background(r, "delete org data", s.processDeletions)
	if a.session.client == clientWeb {
		setCookie(w, sessionCookie, "", 0)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
