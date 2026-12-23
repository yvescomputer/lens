package identity

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
)

// Device login (RFC 8628) is only for the Lens CLI, so it ends in a full session of the person
// who approves. Other apps use the authorization code flow and get scoped tokens.
const (
	deviceGrant    = "urn:ietf:params:oauth:grant-type:device_code"
	deviceClient   = "lens-cli"
	deviceCodeLife = 10 * time.Minute
	pollSeconds    = 5
)

func (s *Service) deviceStart(w http.ResponseWriter, r *http.Request) error {
	f, err := s.oauthForm(w, r)
	if err != nil {
		return err
	}
	if f.Get("client_id") != deviceClient {
		return badOAuth("unauthorized_client", "Device login is only for client_id "+deviceClient+". Apps register at /oauth/register and use the authorization code flow.")
	}
	ip := s.ClientIP(r)
	if _, err := s.limits.take(limitKey{"device:" + network(ip), policy{free: 20, base: 10 * time.Second, max: 15 * time.Minute, forget: time.Hour}}); err != nil {
		return err
	}
	device, user := newSecret(prefixDevice), randomFrom(userCodeAlphabet, 8)
	now := s.nowMS()
	if _, err := s.db.ExecContext(r.Context(), `INSERT INTO device_codes(hash, user_code_hash, ip, user_agent, state, interval_s, created_at, expires_at) VALUES(?,?,?,?,'pending',?,?,?)`,
		hashSecret(device), s.hashShort("user-code", user), ip, cut(r.UserAgent(), 300), pollSeconds, now, now+deviceCodeLife.Milliseconds()); err != nil {
		return err
	}
	shown := user[:4] + "-" + user[4:]
	httpx.JSON(w, 200, map[string]any{
		"device_code": device, "user_code": shown,
		"verification_uri": s.cfg.Origin + "/device", "verification_uri_complete": s.cfg.Origin + "/device?" + url.Values{"code": {shown}}.Encode(),
		"interval": pollSeconds, "expires_in": int(deviceCodeLife / time.Second),
	})
	return nil
}

var errNoDevice = core.Errorf(404, "not_found", "This code is wrong, was used already or has expired.", "Check it against your terminal, or run lens login again.")

// userCode reads the code from the path. Typed codes come in any case and with or without the dash.
func (s *Service) userCode(r *http.Request, a *actor) (code string, undo func(), err error) {
	undo, err = s.limits.take(limitKey{"user-code:" + a.UserID, policy{free: 20, base: 10 * time.Second, max: 15 * time.Minute, forget: time.Hour}})
	code = strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(r.PathValue("user_code")))
	return code, undo, err
}

func (s *Service) getDevice(w http.ResponseWriter, r *http.Request, a *actor) error {
	code, undo, err := s.userCode(r, a)
	if err != nil {
		return err
	}
	var ip, agent string
	var created, expires int64
	err = s.db.QueryRowContext(r.Context(), `SELECT ip, user_agent, created_at, expires_at FROM device_codes WHERE user_code_hash=? AND state='pending' AND expires_at>?`,
		s.hashShort("user-code", code), s.nowMS()).Scan(&ip, &agent, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return errNoDevice
	}
	if err != nil {
		return err
	}
	undo()
	// Address and device let the person notice a code that somebody else sent them.
	httpx.JSON(w, 200, map[string]any{
		"user_code": code[:4] + "-" + code[4:], "client_name": clientName(clientCLI), "ip": ip, "device": describeAgent(agent),
		"same_network": network(ip) == network(s.ClientIP(r)), "created_at": fromMS(created), "expires_at": fromMS(expires),
	})
	return nil
}

func (s *Service) answerDevice(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct{ Approve bool }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	code, undo, err := s.userCode(r, a)
	if err != nil {
		return err
	}
	state, action := "denied", "device.deny"
	if in.Approve {
		state, action = "approved", "device.approve"
	}
	var ip string
	err = s.db.QueryRowContext(r.Context(), `UPDATE device_codes SET state=?, user_id=? WHERE user_code_hash=? AND state='pending' AND expires_at>? AND EXISTS (SELECT 1 FROM sessions WHERE id=?) RETURNING ip`,
		state, a.UserID, s.hashShort("user-code", code), s.nowMS(), a.session.id).Scan(&ip)
	if errors.Is(err, sql.ErrNoRows) {
		return errNoDevice
	}
	if err != nil {
		return err
	}
	undo()
	s.auditUser(r.Context(), a.user, s.ClientIP(r), action, clientName(clientCLI), map[string]any{"device_ip": ip})
	return ok(w)
}

func (s *Service) pollDevice(w http.ResponseWriter, r *http.Request, f url.Values) error {
	ctx, hash, now := r.Context(), hashSecret(f.Get("device_code")), s.nowMS()
	if f.Get("client_id") != deviceClient {
		return badOAuth("invalid_grant", "The code belongs to another client.")
	}
	var state string
	var userID sql.NullString
	var interval, last, expires int64
	err := s.db.QueryRowContext(ctx, `SELECT state, user_id, interval_s, last_poll_at, expires_at FROM device_codes WHERE hash=?`, hash).Scan(&state, &userID, &interval, &last, &expires)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && expires <= now) {
		return badOAuth("expired_token", "The code was used already or has expired.")
	}
	if err != nil {
		return err
	}
	// Half a second of slack for clients whose timer runs a little early.
	early := now-last < interval*1000-500
	if early {
		interval += 5
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE device_codes SET last_poll_at=?, interval_s=? WHERE hash=?`, now, interval, hash); err != nil {
		return err
	}
	switch {
	case early:
		return badOAuth("slow_down", "Wait longer between tries.")
	case state == "pending":
		return badOAuth("authorization_pending", "Nobody has approved the code yet.")
	}
	// Read the user before claiming the code: a reset in between then voids the sign-in, because
	// newSession compares the password.
	u, err := findUser(ctx, s.db, `u.id=?`, userID.String)
	if err != nil {
		return err
	}
	claimed, err := changed(ctx, s.db, `DELETE FROM device_codes WHERE hash=? AND state=?`, hash, state)
	if err != nil {
		return err
	}
	if !claimed {
		return badOAuth("expired_token", "The code was used already.")
	}
	if state != "approved" {
		return badOAuth("access_denied", "The login was refused.")
	}
	if u == nil {
		return badOAuth("access_denied", "The account no longer exists.")
	}
	token, err := s.newSession(r, u, clientCLI, "device", s.ClientIP(r), r.UserAgent())
	if err != nil {
		return err
	}
	if err := s.rememberDevice(w, r, u, clientCLI); err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"access_token": token, "token_type": "Bearer", "expires_in": int(sessionAbsolute / time.Second)})
	return nil
}
