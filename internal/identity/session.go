package identity

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
)

const (
	sessionCookie = "__Host-lens"
	deviceCookie  = "__Host-lens-device"

	sessionIdle     = 30 * 24 * time.Hour
	sessionAbsolute = 90 * 24 * time.Hour
	deviceLifetime  = 365 * 24 * time.Hour
	touchEvery      = 5 * time.Minute // how often last_seen and last_used are written
	maxSessions     = 50              // per user; the least recently used one ends
	maxDevices      = 100             // per user; the one not seen for longest is forgotten
)

const (
	clientWeb = "web"
	clientIOS = "ios"
	clientCLI = "cli"
)

type user struct {
	id, email, name, passwordHash string
	totpSecret                    []byte // encrypted
	created                       int64
}

func (u *user) twoFactor() bool { return u.totpSecret != nil }

func (u *user) json() map[string]any {
	return map[string]any{"id": u.id, "email": u.email, "name": u.name, "two_factor": u.twoFactor(), "created_at": fromMS(u.created)}
}

const userColumns = `u.id, u.email, u.name, u.password_hash, u.totp_secret, u.created_at`

func (u *user) fields() []any {
	return []any{&u.id, &u.email, &u.name, &u.passwordHash, &u.totpSecret, &u.created}
}

// findUser returns nil without an error when there is no such user.
func findUser(ctx context.Context, db querier, where string, args ...any) (*user, error) {
	var u user
	err := db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users u WHERE `+where, args...).Scan(u.fields()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &u, err
}

type session struct {
	id, client, ip, userAgent string
	created, lastSeen         int64
}

// actor is a person acting through a session.
type actor struct {
	*core.Principal
	user    *user
	session *session
}

func (a *actor) manages() bool { return a.Role == core.RoleOwner || a.Role == core.RoleAdmin }

// roleScopes is the most a role allows. Sessions, API tokens and OAuth grants are all cut down
// to it on every request.
func roleScopes(role string) []string {
	switch role {
	case core.RoleOwner, core.RoleAdmin:
		return []string{core.ScopeIngest, core.ScopeQuery, core.ScopeManage}
	case core.RoleMember:
		return []string{core.ScopeIngest, core.ScopeQuery}
	}
	return nil
}

func intersect(a, b []string) []string {
	out := []string{}
	for _, x := range a {
		if slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

func errUnauthorized(message string) error {
	return core.Errorf(401, "unauthorized", message, "Sign in, or send Authorization: Bearer <token> with an API token from the Tokens page.")
}

// Authenticate accepts the web session cookie or a bearer token. When both are present the
// bearer token counts, so a request never falls back to a more powerful credential.
func (s *Service) Authenticate(r *http.Request) (*core.Principal, error) {
	if h := r.Header.Get("Authorization"); h != "" {
		token := bearer(h)
		switch {
		case token == "":
			return nil, errUnauthorized("The Authorization header is not a bearer token.")
		case strings.HasPrefix(token, prefixAPIToken):
			return s.authAPIToken(r, token)
		case strings.HasPrefix(token, prefixAccess):
			return s.authAccessToken(r, token)
		case strings.HasPrefix(token, prefixSession):
			a, err := s.authSession(r, token, false)
			if err != nil {
				return nil, err
			}
			return a.Principal, nil
		}
		return nil, errUnauthorized("This is not a Lens token.")
	}
	a, err := s.authCookie(r)
	if err != nil {
		return nil, err
	}
	return a.Principal, nil
}

// bearer returns the token of an Authorization header, or "" when it holds something else.
func bearer(header string) string {
	scheme, token, _ := strings.Cut(header, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// requireSession is Authenticate for account routes.
func (s *Service) requireSession(r *http.Request) (*actor, error) {
	if h := r.Header.Get("Authorization"); h != "" {
		if token := bearer(h); strings.HasPrefix(token, prefixSession) {
			return s.authSession(r, token, false)
		}
		if _, err := s.Authenticate(r); err != nil {
			return nil, err
		}
		return nil, core.Errorf(403, "session_required", "API tokens and connected apps cannot use account routes.", "Sign in with lens login or in the web app.")
	}
	return s.authCookie(r)
}

func (s *Service) authCookie(r *http.Request) (*actor, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil, errUnauthorized("You are not signed in.")
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if err := s.checkOrigin(r); err != nil {
			return nil, err
		}
	}
	return s.authSession(r, c.Value, true)
}

// checkOrigin stops other sites from acting with the visitor's cookie. Browsers send Origin on
// every POST, PATCH, PUT and DELETE, and scripts cannot change it.
func (s *Service) checkOrigin(r *http.Request) error {
	if o := r.Header.Values("Origin"); len(o) != 1 || o[0] != s.cfg.Origin {
		return core.Errorf(403, "bad_origin", "Browser requests that change something must come from "+s.cfg.Origin+".",
			"Outside a browser use a bearer token, or sign in with client \"cli\".")
	}
	return nil
}

// authSession loads a session. Cookie and bearer sessions are not interchangeable: a stolen
// cookie value is useless without the Origin check that comes with cookies.
func (s *Service) authSession(r *http.Request, token string, cookie bool) (*actor, error) {
	ctx, now := r.Context(), s.cfg.Now()
	var u user
	var ses session
	err := s.db.QueryRowContext(ctx, `SELECT s.id, s.client, s.ip, s.user_agent, s.created_at, s.last_seen_at, `+userColumns+`
		FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.hash=? AND s.last_seen_at>? AND s.created_at>?`,
		hashSecret(token), now.Add(-sessionIdle).UnixMilli(), now.Add(-sessionAbsolute).UnixMilli()).
		Scan(append([]any{&ses.id, &ses.client, &ses.ip, &ses.userAgent, &ses.created, &ses.lastSeen}, u.fields()...)...)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && cookie != (ses.client == clientWeb)) {
		return nil, errUnauthorized("Your session has ended.")
	}
	if err != nil {
		return nil, err
	}
	p := &core.Principal{Kind: "session", ID: ses.id, Name: u.email, UserID: u.id}
	want := r.Header.Get("X-Lens-Org")
	err = s.db.QueryRowContext(ctx, `SELECT org_id, role FROM members WHERE user_id=? AND (?='' OR org_id=?) ORDER BY created_at, org_id LIMIT 1`,
		u.id, want, want).Scan(&p.OrgID, &p.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.Errorf(403, "forbidden", "You are not a member of this org.", "Leave out X-Lens-Org or use an id from GET /v1/me.")
	}
	if err != nil {
		return nil, err
	}
	p.Scopes = roleScopes(p.Role)
	if now.UnixMilli()-ses.lastSeen >= touchEvery.Milliseconds() {
		ses.ip, ses.lastSeen = s.ClientIP(r), now.UnixMilli()
		if _, err := s.db.ExecContext(ctx, `UPDATE sessions SET last_seen_at=?, ip=? WHERE id=?`, ses.lastSeen, ses.ip, ses.id); err != nil {
			return nil, err
		}
	}
	return &actor{p, &u, &ses}, nil
}

// clientKind checks the client field of a sign-in and, for browsers, the Origin. Without the
// Origin check another site could sign a visitor in to the attacker's account.
func (s *Service) clientKind(r *http.Request, client string) (string, error) {
	switch client {
	case "", clientWeb:
		return clientWeb, s.checkOrigin(r)
	case clientIOS, clientCLI:
		return client, nil
	}
	return "", core.Errorf(400, "invalid_client", "client must be web, ios or cli.", "Leave it out in a browser.")
}

func setCookie(w http.ResponseWriter, name, value string, life time.Duration) {
	c := &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: int(life / time.Second), Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
	if value == "" {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

func cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

// signIn always creates a new session, also when the browser already had one: the old one ends,
// so a planted session id is worth nothing.
func (s *Service) signIn(w http.ResponseWriter, r *http.Request, u *user, client, how string) error {
	token, err := s.newSession(r, u, client, how, s.ClientIP(r), r.UserAgent())
	if err != nil {
		return err
	}
	if err := s.rememberDevice(w, r, u, client); err != nil {
		return err
	}
	orgs, err := s.orgsOf(r.Context(), u.id)
	if err != nil {
		return err
	}
	out := map[string]any{"status": "ok", "user": u.json(), "orgs": orgs}
	if client == clientWeb {
		if old := cookieValue(r, sessionCookie); old != "" {
			if _, err := s.db.ExecContext(r.Context(), `DELETE FROM sessions WHERE hash=?`, hashSecret(old)); err != nil {
				return err
			}
		}
		setCookie(w, sessionCookie, token, sessionAbsolute)
	} else {
		out["session_token"] = token
	}
	httpx.JSON(w, 200, out)
	return nil
}

func (s *Service) newSession(r *http.Request, u *user, client, how, ip, userAgent string) (string, error) {
	ctx, now := r.Context(), s.nowMS()
	token := newSecret(prefixSession)
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		// The password may have been reset since it was checked. Then this sign-in is void.
		ok, err := changed(ctx, tx, `INSERT INTO sessions(id, hash, user_id, client, ip, user_agent, created_at, last_seen_at)
			SELECT ?,?,id,?,?,?,?,? FROM users WHERE id=? AND password_hash=?`,
			core.NewIDAt("ses", s.cfg.Now()), hashSecret(token), client, ip, cut(userAgent, 300), now, now, u.id, u.passwordHash)
		if err != nil {
			return err
		}
		if !ok {
			return errUnauthorized("Your password just changed.")
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE id IN (
			SELECT id FROM sessions WHERE user_id=? ORDER BY last_seen_at DESC, id DESC LIMIT -1 OFFSET ?)`, u.id, maxSessions)
		return err
	})
	if err != nil {
		return "", err
	}
	s.auditUser(ctx, u, ip, "auth.login", "", map[string]any{"client": client, "method": how})
	return token, nil
}

// stillSignedIn is for changes that decide who can get in to an account. Checking a password
// takes time. When the owner resets it meanwhile, a request from an ended session must not win.
func (a *actor) stillSignedIn(ctx context.Context, tx *sql.Tx) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM sessions WHERE id=?`, a.session.id).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return errUnauthorized("Your session has ended.")
	}
	return err
}

// rotate gives the current browser session a new secret after a change of password or
// two-factor settings. Bearer sessions keep theirs: they are never sent without being asked
// for, so they cannot be planted, and the apps would lose their login.
func (s *Service) rotate(w http.ResponseWriter, r *http.Request, a *actor) error {
	if a.session.client != clientWeb {
		return nil
	}
	token := newSecret(prefixSession)
	if _, err := s.db.ExecContext(r.Context(), `UPDATE sessions SET hash=? WHERE id=?`, hashSecret(token), a.session.id); err != nil {
		return err
	}
	setCookie(w, sessionCookie, token, sessionAbsolute-s.cfg.Now().Sub(fromMS(a.session.created)))
	return nil
}

// knownDevice reports whether this browser has signed in to the account before. Those attempts
// get their own throttle, so an attacker hammering the account cannot lock its owner out.
func (s *Service) knownDevice(r *http.Request, email string) (string, error) {
	v := cookieValue(r, deviceCookie)
	if v == "" {
		return "", nil
	}
	h := s.hashShort("device-cookie", v)
	var n int
	err := s.db.QueryRowContext(r.Context(), `SELECT count(*) FROM devices d JOIN users u ON u.id=d.user_id WHERE u.email=? AND d.hash=?`, email, h).Scan(&n)
	if err != nil || n == 0 {
		return "", err
	}
	return string(h), nil
}

// rememberDevice records the device and mails the owner when it is new. A device is known by
// its long-lived cookie, or by client, user agent and network for apps and cleared browsers.
func (s *Service) rememberDevice(w http.ResponseWriter, r *http.Request, u *user, client string) error {
	ip := s.ClientIP(r)
	hashes := [][]byte{s.hashShort("device-print", client, r.UserAgent(), network(ip))}
	if client == clientWeb {
		v := cookieValue(r, deviceCookie)
		if v == "" {
			v = newSecret("")
		}
		setCookie(w, deviceCookie, v, deviceLifetime)
		hashes = append(hashes, s.hashShort("device-cookie", v))
	}
	known, others := false, false
	err := s.db.Tx(r.Context(), func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT count(*)>0 FROM devices WHERE user_id=?`, u.id).Scan(&others); err != nil {
			return err
		}
		for _, h := range hashes {
			ok, err := changed(r.Context(), tx, `UPDATE devices SET last_seen_at=? WHERE user_id=? AND hash=?`, s.nowMS(), u.id, h)
			if err != nil {
				return err
			}
			known = known || ok
			if !ok {
				if _, err := tx.Exec(`INSERT INTO devices(user_id, hash, last_seen_at) VALUES(?,?,?)`, u.id, h, s.nowMS()); err != nil {
					return err
				}
			}
		}
		_, err := tx.Exec(`DELETE FROM devices WHERE user_id=? AND hash IN (SELECT hash FROM devices WHERE user_id=? ORDER BY last_seen_at DESC LIMIT -1 OFFSET ?)`, u.id, u.id, maxDevices)
		return err
	})
	if err != nil {
		return err
	}
	if others && !known {
		s.mailNewSignIn(r.Context(), u, client, ip, r.UserAgent())
	}
	return nil
}

func (s *Service) mailNewSignIn(ctx context.Context, u *user, client, ip, userAgent string) {
	s.mailTo(ctx, mailLifetime, core.Mail{
		To: u.email, Subject: "New sign-in to Lens", Heading: "New sign-in to your account",
		Body: []string{
			"Someone signed in to your Lens account from a device we have not seen before.",
			"Time: " + s.cfg.Now().UTC().Format("2 January 2006, 15:04 UTC"),
			"App: " + clientName(client) + ", " + describeAgent(userAgent),
			"IP address: " + ip,
			"If this was you, there is nothing to do. If not, change your password now. That ends all other sessions.",
		},
		Button: "Review sessions", URL: s.cfg.Origin + "/app/settings/security",
	})
}

func clientName(client string) string {
	switch client {
	case clientIOS:
		return "Lens for iOS"
	case clientCLI:
		return "Lens CLI"
	}
	return "Browser"
}

// describeAgent names browser and system only. The raw header is attacker-controlled text that
// has no place in a mail from us.
func describeAgent(ua string) string {
	pick := func(fallback string, pairs ...string) string {
		for i := 0; i < len(pairs); i += 2 {
			if strings.Contains(ua, pairs[i]) {
				return pairs[i+1]
			}
		}
		return fallback
	}
	app := pick("unknown app", "Edg/", "Edge", "OPR/", "Opera", "Firefox/", "Firefox", "CriOS/", "Chrome", "Chrome/", "Chrome", "Safari/", "Safari", "lens-cli/", "lens", "curl/", "curl", "CFNetwork/", "native app")
	return app + " on " + pick("an unknown system", "iPhone", "iPhone", "iPad", "iPad", "Android", "Android", "Windows", "Windows", "Mac OS X", "macOS", "Darwin", "an Apple device", "Linux", "Linux")
}

func cut(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.ToValidUTF8(s, "")
}

type orgJSON struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

func (s *Service) orgsOf(ctx context.Context, userID string) ([]orgJSON, error) {
	return collect(ctx, s.db, func(rows *sql.Rows, o *orgJSON) error { return rows.Scan(&o.ID, &o.Name, &o.Role) },
		`SELECT o.id, o.name, m.role FROM members m JOIN orgs o ON o.id=m.org_id WHERE m.user_id=? ORDER BY m.created_at, o.id`, userID)
}

func (s *Service) logout(w http.ResponseWriter, r *http.Request) error {
	token := ""
	if h := r.Header.Get("Authorization"); h != "" {
		token = bearer(h)
	} else if token = cookieValue(r, sessionCookie); token != "" {
		if err := s.checkOrigin(r); err != nil {
			return err
		}
		setCookie(w, sessionCookie, "", 0)
	}
	if token != "" {
		u, err := findUser(r.Context(), s.db, `u.id=(SELECT user_id FROM sessions WHERE hash=?)`, hashSecret(token))
		if err != nil {
			return err
		}
		if _, err := s.db.ExecContext(r.Context(), `DELETE FROM sessions WHERE hash=?`, hashSecret(token)); err != nil {
			return err
		}
		if u != nil {
			s.auditUser(r.Context(), u, s.ClientIP(r), "auth.logout", "", nil)
		}
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Service) listSessions(w http.ResponseWriter, r *http.Request, a *actor) error {
	type item struct {
		ID        string    `json:"id"`
		Client    string    `json:"client"`
		IP        string    `json:"ip"`
		UserAgent string    `json:"user_agent"`
		Created   time.Time `json:"created_at"`
		LastSeen  time.Time `json:"last_seen_at"`
		Current   bool      `json:"current"`
	}
	now := s.cfg.Now()
	items, err := collect(r.Context(), s.db, func(rows *sql.Rows, i *item) error {
		var created, seen int64
		err := rows.Scan(&i.ID, &i.Client, &i.IP, &i.UserAgent, &created, &seen)
		i.Created, i.LastSeen, i.Current = fromMS(created), fromMS(seen), i.ID == a.session.id
		return err
	}, `SELECT id, client, ip, user_agent, created_at, last_seen_at FROM sessions
		WHERE user_id=? AND last_seen_at>? AND created_at>? ORDER BY last_seen_at DESC, id DESC`,
		a.UserID, now.Add(-sessionIdle).UnixMilli(), now.Add(-sessionAbsolute).UnixMilli())
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"items": items})
	return nil
}

func (s *Service) deleteSession(w http.ResponseWriter, r *http.Request, a *actor) error {
	id := r.PathValue("id")
	ok, err := changed(r.Context(), s.db, `DELETE FROM sessions WHERE id=? AND user_id=?`, id, a.UserID)
	if err != nil {
		return err
	}
	if !ok {
		return core.Errorf(404, "not_found", "There is no such session.", "List them with GET /v1/me/sessions.")
	}
	if id == a.session.id && a.session.client == clientWeb {
		setCookie(w, sessionCookie, "", 0)
	}
	s.auditUser(r.Context(), a.user, s.ClientIP(r), "session.revoke", id, nil)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
