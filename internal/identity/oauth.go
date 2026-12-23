package identity

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
)

const (
	requestLifetime = 30 * time.Minute // long enough to sign up on the way
	authCodeLife    = time.Minute
	accessLifetime  = time.Hour
	refreshLifetime = 60 * 24 * time.Hour // since the last use
	grantLifetime   = 365 * 24 * time.Hour
	maxGrants       = 100 // per member; the least recently used one ends
	maxGrantTokens  = 100 // per grant, used refresh tokens included; the oldest ones go
)

// oauthError is written the way RFC 6749 wants it: {"error":"code","error_description":"..."}.
type oauthError struct {
	status     int
	code, text string
}

func (e *oauthError) Error() string { return e.code + ": " + e.text }

func (e *oauthError) write(w http.ResponseWriter) {
	httpx.JSON(w, e.status, map[string]string{"error": e.code, "error_description": e.text})
}

func badOAuth(code, text string) error { return &oauthError{400, code, text} }

func (s *Service) mcpResource() string { return s.cfg.Origin + "/mcp" }

// resourceMetadata is RFC 9728. MCP clients compare resource with the address they were given.
func (s *Service) resourceMetadata(w http.ResponseWriter, _ *http.Request) error {
	httpx.JSON(w, 200, map[string]any{
		"resource":                 s.mcpResource(),
		"resource_name":            "Lens",
		"authorization_servers":    []string{s.cfg.Origin},
		"scopes_supported":         []string{core.ScopeQuery, core.ScopeManage},
		"bearer_methods_supported": []string{"header"},
		"resource_documentation":   s.cfg.Origin + "/docs/agents",
	})
	return nil
}

// serverMetadata is RFC 8414.
func (s *Service) serverMetadata(w http.ResponseWriter, _ *http.Request) error {
	o := s.cfg.Origin
	httpx.JSON(w, 200, map[string]any{
		"issuer":                                         o,
		"authorization_endpoint":                         o + "/oauth/authorize",
		"token_endpoint":                                 o + "/oauth/token",
		"registration_endpoint":                          o + "/oauth/register",
		"revocation_endpoint":                            o + "/oauth/revoke",
		"device_authorization_endpoint":                  o + "/oauth/device",
		"scopes_supported":                               roleScopes(core.RoleOwner),
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token", deviceGrant},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"code_challenge_methods_supported":               []string{"S256"},
		"authorization_response_iss_parameter_supported": true,
		"service_documentation":                          o + "/docs/agents",
	})
	return nil
}

// Schemes a browser would run or open itself. Everything else belongs to an installed app.
var badSchemes = []string{"javascript", "data", "vbscript", "file", "blob", "filesystem", "about", "view-source",
	"ws", "wss", "ftp", "mailto", "tel", "sms", "intent", "chrome", "resource"}

func parseRedirect(raw string) (*url.URL, error) {
	bad := func(why string) (*url.URL, error) { return nil, badOAuth("invalid_redirect_uri", why) }
	if raw == "" || len(raw) > 2000 || strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r > '~' || r == '\\' }) {
		return bad("A redirect URI must be 1 to 2000 plain ASCII characters.")
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Host == "" || u.Opaque != "":
		return bad("A redirect URI must look like scheme://host/path.")
	case u.User != nil || strings.Contains(raw, "#"):
		return bad("A redirect URI must not have a user name or a fragment.")
	case slices.Contains(badSchemes, u.Scheme):
		return bad("This scheme is not allowed in a redirect URI.")
	case u.Scheme == "http" && !isLoopbackHost(u.Hostname()):
		return bad("Plain http is only allowed for localhost. Use https.")
	}
	return u, nil
}

// redirectAllowed compares exactly. Only the port of a loopback address may differ, because
// native apps get a random one from the system (RFC 8252, 7.3).
func redirectAllowed(registered []string, raw string) bool {
	if slices.Contains(registered, raw) {
		return true
	}
	u, err := parseRedirect(raw)
	if err != nil || u.Scheme != "http" {
		return false
	}
	return slices.ContainsFunc(registered, func(r string) bool {
		k, err := parseRedirect(r)
		return err == nil && k.Scheme == "http" && k.Hostname() == u.Hostname() && k.EscapedPath() == u.EscapedPath() && k.RawQuery == u.RawQuery
	})
}

// redirectHost is what the consent page shows: the one thing a client cannot make up.
func redirectHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		return u.Host
	}
	return u.Scheme + "://" + u.Host
}

// oauthRegister is dynamic client registration (RFC 7591). All clients are public: they prove
// themselves with PKCE and get no secret.
func (s *Service) oauthRegister(w http.ResponseWriter, r *http.Request) error {
	if _, err := s.limits.take(limitKey{"register:" + network(s.ClientIP(r)), policy{free: 20, base: 30 * time.Second, max: time.Hour, forget: 6 * time.Hour}}); err != nil {
		return err
	}
	var in struct {
		Name         string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	// Clients send fields we do not use, so unknown ones are fine here.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		return badOAuth("invalid_client_metadata", "The request body is not a valid JSON object.")
	}
	if in.Name == "" {
		in.Name = "Unnamed app"
	}
	name, err := cleanName(in.Name, "client name")
	if err != nil {
		return badOAuth("invalid_client_metadata", "client_name must be 1 to 80 printable characters without links.")
	}
	if n := len(in.RedirectURIs); n < 1 || n > 10 {
		return badOAuth("invalid_redirect_uri", "Register 1 to 10 redirect_uris.")
	}
	for _, u := range in.RedirectURIs {
		if _, err := parseRedirect(u); err != nil {
			return err
		}
	}
	uris, err := json.Marshal(in.RedirectURIs)
	if err != nil {
		return err
	}
	id, now := core.NewIDAt("cli", s.cfg.Now()), s.cfg.Now()
	if _, err := s.db.ExecContext(r.Context(), `INSERT INTO oauth_clients(id, name, redirect_uris, created_at) VALUES(?,?,?,?)`, id, name, string(uris), now.UnixMilli()); err != nil {
		return err
	}
	httpx.JSON(w, 201, map[string]any{
		"client_id": id, "client_id_issued_at": now.Unix(), "client_name": name, "redirect_uris": in.RedirectURIs,
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "none",
	})
	return nil
}

var challengePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// withParams adds an authorization response to a redirect URI.
func withParams(redirect string, params url.Values) string {
	for k := range params {
		if params.Get(k) == "" {
			delete(params, k)
		}
	}
	sep := "?"
	if strings.Contains(redirect, "?") {
		sep = "&"
	}
	return redirect + sep + params.Encode()
}

// oauthAuthorize checks the request and hands it to the consent page. It needs no session and
// decides nothing.
func (s *Service) oauthAuthorize(w http.ResponseWriter, r *http.Request) error {
	if _, err := s.limits.take(limitKey{"authorize:" + network(s.ClientIP(r)), policy{free: 60, base: 5 * time.Second, max: 10 * time.Minute, forget: time.Hour}}); err != nil {
		return err
	}
	// Until client and redirect URI are known to belong together, errors stay on this page.
	stop := func(text string) error {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(400)
		_, _ = w.Write([]byte("This sign-in link does not work.\n\n" + text + "\n\nGo back to the app that sent you here and connect it again.\n"))
		return nil
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return stop("The address is damaged.")
	}
	if len(q["client_id"]) != 1 || len(q["redirect_uri"]) != 1 {
		return stop("client_id and redirect_uri must be there exactly once.")
	}
	var uris string
	err = s.db.QueryRowContext(r.Context(), `SELECT redirect_uris FROM oauth_clients WHERE id=?`, q.Get("client_id")).Scan(&uris)
	if errors.Is(err, sql.ErrNoRows) {
		return stop("The app is not registered here, or its registration has expired.")
	}
	if err != nil {
		return err
	}
	var registered []string
	if err := json.Unmarshal([]byte(uris), &registered); err != nil {
		return err
	}
	redirect := q.Get("redirect_uri")
	if !redirectAllowed(registered, redirect) {
		return stop("The app asked to send you to an address it has not registered.")
	}

	fail := func(code, text string) error {
		if u, err := url.Parse(redirect); err != nil || u.Scheme == "https" {
			// Anyone can register an address. Sending visitors on unasked would make every link
			// to this server a possible link to any other site (RFC 9700, 4.11.2).
			return stop(text)
		}
		http.Redirect(w, r, withParams(redirect, url.Values{"error": {code}, "error_description": {text}, "state": {q.Get("state")}, "iss": {s.cfg.Origin}}), http.StatusFound)
		return nil
	}
	for k, v := range q {
		if len(v) > 1 && k != "resource" {
			return fail("invalid_request", cut(k, 40)+" is there twice.")
		}
	}
	if q.Get("response_type") != "code" {
		return fail("unsupported_response_type", "Only response_type=code is supported.")
	}
	if q.Get("code_challenge_method") != "S256" || !challengePattern.MatchString(q.Get("code_challenge")) {
		return fail("invalid_request", "PKCE with code_challenge_method=S256 is required.")
	}
	if !s.ownResource(q["resource"]) {
		return fail("invalid_target", "The resource must be "+s.mcpResource()+".")
	}
	if len(q.Get("state")) > 4096 {
		return fail("invalid_request", "state is too long.")
	}
	scopes := []string{core.ScopeQuery, core.ScopeManage}
	if asked := strings.Fields(q.Get("scope")); len(asked) > 0 {
		// Scopes we do not know, like offline_access, are left out. The token answer says what was granted.
		if scopes = intersect(roleScopes(core.RoleOwner), asked); len(scopes) == 0 {
			return fail("invalid_scope", "Use one or more of ingest, query and manage.")
		}
	}
	id := newSecret(prefixRequest)
	if _, err := s.db.ExecContext(r.Context(), `INSERT INTO oauth_requests(hash, client_id, redirect_uri, scopes, state, code_challenge, expires_at) VALUES(?,?,?,?,?,?,?)`,
		hashSecret(id), q.Get("client_id"), redirect, strings.Join(scopes, " "), q.Get("state"), q.Get("code_challenge"), s.nowMS()+requestLifetime.Milliseconds()); err != nil {
		return err
	}
	http.Redirect(w, r, s.cfg.Origin+"/oauth/consent?"+url.Values{"request": {id}}.Encode(), http.StatusFound)
	return nil
}

// ownResource checks RFC 8707 resource indicators, so a token is never issued to someone who
// believes it is for another server.
func (s *Service) ownResource(resources []string) bool {
	for _, r := range resources {
		if r = strings.TrimRight(r, "/"); r != s.cfg.Origin && r != s.mcpResource() {
			return false
		}
	}
	return true
}

type oauthRequest struct {
	clientID, clientName, redirect, state, challenge string
	scopes                                           []string
	expires                                          int64
}

var errNoRequest = core.Errorf(404, "not_found", "This request was answered already or has expired.", "Connect again from the app.")

func (s *Service) findRequest(ctx context.Context, id string) (*oauthRequest, error) {
	var q oauthRequest
	var scopes string
	err := s.db.QueryRowContext(ctx, `SELECT c.id, c.name, r.redirect_uri, r.scopes, r.state, r.code_challenge, r.expires_at
		FROM oauth_requests r JOIN oauth_clients c ON c.id=r.client_id WHERE r.hash=? AND r.expires_at>?`, hashSecret(id), s.nowMS()).
		Scan(&q.clientID, &q.clientName, &q.redirect, &scopes, &q.state, &q.challenge, &q.expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoRequest
	}
	q.scopes = strings.Fields(scopes)
	return &q, err
}

func (s *Service) getOAuthRequest(w http.ResponseWriter, r *http.Request, a *actor) error {
	q, err := s.findRequest(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	scopes := intersect(q.scopes, a.Scopes)
	if len(scopes) == 0 {
		return core.Errorf(403, "forbidden", "The app asks for more than your role in this org allows.", "Pick another org, or ask an owner or admin.")
	}
	httpx.JSON(w, 200, map[string]any{
		"client_id": q.clientID, "client_name": q.clientName, "redirect_uri": q.redirect, "redirect_host": redirectHost(q.redirect),
		"scopes": scopes, "org_id": a.OrgID, "expires_at": fromMS(q.expires),
	})
	return nil
}

func (s *Service) answerOAuthRequest(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct {
		Approve bool
		Scopes  []string
	}
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	ctx, id := r.Context(), r.PathValue("id")
	q, err := s.findRequest(ctx, id)
	if err != nil {
		return err
	}
	answer := url.Values{"state": {q.state}, "iss": {s.cfg.Origin}}
	var scopes []string
	if in.Approve {
		if scopes, err = pickScopes(in.Scopes, intersect(q.scopes, a.Scopes)); err != nil {
			return err
		}
	}
	code, now := newSecret(prefixCode), s.cfg.Now()
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		ok, err := changed(ctx, tx, `DELETE FROM oauth_requests WHERE hash=?`, hashSecret(id))
		if err != nil {
			return err
		}
		if !ok {
			return errNoRequest
		}
		if !in.Approve {
			return nil
		}
		if _, err := tx.Exec(`INSERT INTO oauth_grants(id, client_id, org_id, user_id, scopes, redirect_uri, code_hash, code_challenge, code_expires_at, created_at, expires_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			core.NewIDAt("grt", now), q.clientID, a.OrgID, a.UserID, strings.Join(scopes, " "), q.redirect, hashSecret(code), q.challenge,
			now.Add(authCodeLife).UnixMilli(), now.UnixMilli(), now.Add(grantLifetime).UnixMilli()); err != nil {
			return err
		}
		_, err = tx.Exec(`DELETE FROM oauth_grants WHERE id IN (SELECT id FROM oauth_grants WHERE org_id=? AND user_id=?
			ORDER BY COALESCE(last_used_at, created_at) DESC, id DESC LIMIT -1 OFFSET ?)`, a.OrgID, a.UserID, maxGrants)
		return err
	}); err != nil {
		return err
	}
	host := redirectHost(q.redirect)
	if !in.Approve {
		s.Audit(ctx, a.Principal, r, "app.deny", q.clientName, map[string]any{"redirect_host": host})
		answer.Set("error", "access_denied")
		httpx.JSON(w, 200, map[string]any{"redirect_to": withParams(q.redirect, answer)})
		return nil
	}
	s.Audit(ctx, a.Principal, r, "app.connect", q.clientName, map[string]any{"redirect_host": host, "scopes": scopes})
	s.mailTo(ctx, mailLifetime, core.Mail{
		To: a.user.email, Subject: "An app was connected to Lens", Heading: "An app was connected",
		Body: []string{
			"Name it gave itself: " + q.clientName,
			"Address: " + host,
			"Scopes: " + strings.Join(scopes, ", "),
			"Time: " + now.UTC().Format("2 January 2006, 15:04 UTC"),
			"If this was not you, disconnect the app and change your password.",
		},
		Button: "Review apps", URL: s.cfg.Origin + "/app/settings/tokens",
	})
	answer.Set("code", code)
	httpx.JSON(w, 200, map[string]any{"redirect_to": withParams(q.redirect, answer)})
	return nil
}

func (s *Service) oauthForm(w http.ResponseWriter, r *http.Request) (url.Values, error) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		return nil, badOAuth("invalid_request", "Send the parameters form-encoded in the body.")
	}
	f := r.PostForm
	for k, v := range f {
		if len(v) > 1 && k != "resource" {
			return nil, badOAuth("invalid_request", cut(k, 40)+" is there twice.")
		}
	}
	if id, _, ok := r.BasicAuth(); ok && f.Get("client_id") == "" {
		if id, err := url.QueryUnescape(id); err == nil {
			f.Set("client_id", id) // some libraries send public clients like this, with an empty secret
		}
	}
	return f, nil
}

func (s *Service) oauthToken(w http.ResponseWriter, r *http.Request) error {
	f, err := s.oauthForm(w, r)
	if err != nil {
		return err
	}
	if f.Get("client_id") == "" {
		return badOAuth("invalid_request", "client_id is missing.")
	}
	if !s.ownResource(f["resource"]) {
		return badOAuth("invalid_target", "The resource must be "+s.mcpResource()+".")
	}
	switch f.Get("grant_type") {
	case "authorization_code":
		return s.exchangeCode(w, r, f)
	case "refresh_token":
		return s.refresh(w, r, f)
	case deviceGrant:
		return s.pollDevice(w, r, f)
	}
	return badOAuth("unsupported_grant_type", "Use authorization_code, refresh_token or "+deviceGrant+".")
}

type grant struct {
	id, clientID, clientName, orgID, scopes, email, role string
	expires                                              int64
}

const grantColumns = `g.id, g.client_id, c.name, g.org_id, g.scopes, u.email, m.role, g.expires_at`

// Joining members means a grant dies with the membership and follows the current role.
const grantJoins = ` JOIN oauth_clients c ON c.id=g.client_id JOIN users u ON u.id=g.user_id JOIN members m ON m.org_id=g.org_id AND m.user_id=g.user_id `

func (g *grant) fields() []any {
	return []any{&g.id, &g.clientID, &g.clientName, &g.orgID, &g.scopes, &g.email, &g.role, &g.expires}
}

func (g *grant) allowed() []string { return intersect(strings.Fields(g.scopes), roleScopes(g.role)) }

func validVerifier(v, challenge string) bool {
	if len(v) < 43 || len(v) > 128 {
		return false
	}
	h := sha256.Sum256([]byte(v))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(h[:])), []byte(challenge)) == 1
}

func (s *Service) exchangeCode(w http.ResponseWriter, r *http.Request, f url.Values) error {
	ctx := r.Context()
	invalid := badOAuth("invalid_grant", "The code is wrong, was used already or has expired.")
	var g grant
	var redirect, challenge string
	var expires int64
	var used sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT `+grantColumns+`, g.redirect_uri, g.code_challenge, g.code_expires_at, g.code_used_at FROM oauth_grants g`+grantJoins+`WHERE g.code_hash=?`, hashSecret(f.Get("code"))).
		Scan(append(g.fields(), &redirect, &challenge, &expires, &used)...)
	if errors.Is(err, sql.ErrNoRows) {
		return invalid
	}
	if err != nil {
		return err
	}
	if used.Valid {
		s.revokeStolen(ctx, r, &g, "code")
		return invalid
	}
	// OAuth 2.1 clients may leave redirect_uri out here; PKCE already ties the code to them.
	if g.clientID != f.Get("client_id") || expires <= s.nowMS() || (f.Has("redirect_uri") && f.Get("redirect_uri") != redirect) {
		return invalid
	}
	if !validVerifier(f.Get("code_verifier"), challenge) {
		return badOAuth("invalid_grant", "code_verifier does not match the code_challenge.")
	}
	return s.issueTokens(w, r, &g, `UPDATE oauth_grants SET code_used_at=? WHERE id=? AND code_used_at IS NULL`, g.id, "code")
}

func (s *Service) refresh(w http.ResponseWriter, r *http.Request, f url.Values) error {
	ctx, hash := r.Context(), hashSecret(f.Get("refresh_token"))
	invalid := badOAuth("invalid_grant", "The refresh token is wrong, was used already or has expired.")
	var g grant
	var expires int64
	var used sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT `+grantColumns+`, t.expires_at, t.used_at FROM oauth_tokens t JOIN oauth_grants g ON g.id=t.grant_id`+grantJoins+`WHERE t.hash=? AND t.kind='refresh'`, hash).
		Scan(append(g.fields(), &expires, &used)...)
	if errors.Is(err, sql.ErrNoRows) {
		return invalid
	}
	if err != nil {
		return err
	}
	if used.Valid {
		s.revokeStolen(ctx, r, &g, "refresh token")
		return invalid
	}
	if g.clientID != f.Get("client_id") || min(expires, g.expires) <= s.nowMS() {
		return invalid
	}
	for _, want := range strings.Fields(f.Get("scope")) {
		if !slices.Contains(strings.Fields(g.scopes), want) {
			return badOAuth("invalid_scope", "The scope "+cut(want, 40)+" was not granted.")
		}
	}
	return s.issueTokens(w, r, &g, `UPDATE oauth_tokens SET used_at=? WHERE hash=? AND used_at IS NULL`, hash, "refresh token")
}

// issueTokens claims the code or refresh token with a write that only one request can win. The
// loser has presented a value that is already used, which is treated as theft.
func (s *Service) issueTokens(w http.ResponseWriter, r *http.Request, g *grant, claim string, key any, what string) error {
	ctx, now := r.Context(), s.cfg.Now()
	access, refresh := newSecret(prefixAccess), newSecret(prefixRefresh)
	won := false
	if err := s.db.Tx(ctx, func(tx *sql.Tx) (err error) {
		if won, err = changed(ctx, tx, claim, now.UnixMilli(), key); err != nil || !won {
			return err
		}
		if _, err := tx.Exec(`UPDATE oauth_grants SET last_used_at=? WHERE id=?`, now.UnixMilli(), g.id); err != nil {
			return err
		}
		for _, t := range []struct {
			secret, kind string
			life         time.Duration
		}{{access, "access", accessLifetime}, {refresh, "refresh", refreshLifetime}} {
			if _, err := tx.Exec(`INSERT INTO oauth_tokens(hash, grant_id, kind, expires_at) VALUES(?,?,?,?)`,
				hashSecret(t.secret), g.id, t.kind, min(now.Add(t.life).UnixMilli(), g.expires)); err != nil {
				return err
			}
		}
		// Without a limit, a client that refreshes in a loop would fill the disk.
		_, err = tx.Exec(`DELETE FROM oauth_tokens WHERE hash IN (SELECT hash FROM oauth_tokens WHERE grant_id=? ORDER BY rowid DESC LIMIT -1 OFFSET ?)`, g.id, maxGrantTokens)
		return err
	}); err != nil {
		return err
	}
	if !won {
		s.revokeStolen(ctx, r, g, what)
		return badOAuth("invalid_grant", "The "+what+" was used already.")
	}
	httpx.JSON(w, 200, map[string]any{
		"access_token": access, "token_type": "Bearer", "expires_in": int(accessLifetime / time.Second),
		"refresh_token": refresh, "scope": strings.Join(g.allowed(), " "),
	})
	return nil
}

// revokeStolen ends a grant when a used code or refresh token comes back. Either the app or a
// thief holds a copy, and there is no telling who is who, so both lose access.
func (s *Service) revokeStolen(ctx context.Context, r *http.Request, g *grant, what string) {
	ok, err := changed(context.WithoutCancel(ctx), s.db, `DELETE FROM oauth_grants WHERE id=?`, g.id)
	if err != nil {
		slog.ErrorContext(ctx, "revoking a reused grant failed", "grant", g.id, "error", err)
	}
	if !ok {
		return
	}
	s.audit(ctx, []string{g.orgID}, g.email, "oauth", s.ClientIP(r), "app.reuse_detected", g.clientName, map[string]any{"value": what})
	s.mailTo(ctx, mailLifetime, core.Mail{
		To: g.email, Subject: "An app was disconnected from Lens", Heading: "An app was disconnected",
		Body: []string{
			"The app " + g.clientName + " sent a " + what + " that was already used. This can be a fault in the app, or someone has a copy of its login. To be safe, Lens ended its access.",
			"Connect the app again if you still use it.",
		},
	})
}

// oauthRevoke is RFC 7009. Giving up either token ends the whole grant. Unknown tokens get the
// same answer as known ones.
func (s *Service) oauthRevoke(w http.ResponseWriter, r *http.Request) error {
	f, err := s.oauthForm(w, r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var g grant
	err = s.db.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM oauth_tokens t JOIN oauth_grants g ON g.id=t.grant_id`+grantJoins+`WHERE t.hash=?`, hashSecret(f.Get("token"))).Scan(g.fields()...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		if id := f.Get("client_id"); id != "" && id != g.clientID {
			return badOAuth("invalid_grant", "The token belongs to another client.")
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM oauth_grants WHERE id=?`, g.id); err != nil {
			return err
		}
		s.audit(ctx, []string{g.orgID}, g.email, "oauth", s.ClientIP(r), "app.disconnect", g.clientName, nil)
	}
	httpx.JSON(w, 200, map[string]any{})
	return nil
}

func (s *Service) authAccessToken(r *http.Request, token string) (*core.Principal, error) {
	ctx, now := r.Context(), s.nowMS()
	var g grant
	var userID string
	var used sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT `+grantColumns+`, g.user_id, g.last_used_at FROM oauth_tokens t JOIN oauth_grants g ON g.id=t.grant_id`+grantJoins+`
		WHERE t.hash=? AND t.kind='access' AND t.expires_at>?`, hashSecret(token), now).Scan(append(g.fields(), &userID, &used)...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errUnauthorized("This access token has expired or was revoked.")
	}
	if err != nil {
		return nil, err
	}
	if err := checkOrgHeader(r, g.orgID); err != nil {
		return nil, err
	}
	if now-used.Int64 >= touchEvery.Milliseconds() {
		if _, err := s.db.ExecContext(ctx, `UPDATE oauth_grants SET last_used_at=? WHERE id=?`, now, g.id); err != nil {
			return nil, err
		}
	}
	return &core.Principal{Kind: "oauth", ID: g.id, Name: g.clientName, UserID: userID, OrgID: g.orgID, Role: g.role, Scopes: g.allowed()}, nil
}

// listGrants shows members the apps they connected, and managers all apps of the org.
func (s *Service) listGrants(w http.ResponseWriter, r *http.Request, a *actor) error {
	type item struct {
		ID        string     `json:"id"`
		Client    string     `json:"client_name"`
		Host      string     `json:"redirect_host"`
		Scopes    []string   `json:"scopes"`
		Created   time.Time  `json:"created_at"`
		LastUsed  *time.Time `json:"last_used_at"`
		CreatedBy string     `json:"created_by"`
	}
	items, err := collect(r.Context(), s.db, func(rows *sql.Rows, i *item) error {
		var redirect, scopes string
		var created int64
		var used sql.NullInt64
		err := rows.Scan(&i.ID, &i.Client, &redirect, &scopes, &created, &used, &i.CreatedBy)
		i.Host, i.Scopes, i.Created, i.LastUsed = redirectHost(redirect), strings.Fields(scopes), fromMS(created), fromNullMS(used)
		return err
	}, `SELECT g.id, c.name, g.redirect_uri, g.scopes, g.created_at, g.last_used_at, u.email FROM oauth_grants g
		JOIN oauth_clients c ON c.id=g.client_id JOIN users u ON u.id=g.user_id
		WHERE g.org_id=? AND g.expires_at>? AND g.code_used_at IS NOT NULL AND (? OR g.user_id=?) ORDER BY g.created_at DESC, g.id DESC`, a.OrgID, s.nowMS(), a.manages(), a.UserID)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"items": items})
	return nil
}

func (s *Service) deleteGrant(w http.ResponseWriter, r *http.Request, a *actor) error {
	ctx, id := r.Context(), r.PathValue("id")
	var name string
	err := s.db.QueryRowContext(ctx, `DELETE FROM oauth_grants WHERE id=? AND org_id=? AND (? OR user_id=?)
		RETURNING (SELECT name FROM oauth_clients WHERE id=client_id)`, id, a.OrgID, a.manages(), a.UserID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return core.Errorf(404, "not_found", "There is no such connected app.", "List them with GET /v1/oauth/grants.")
	}
	if err != nil {
		return err
	}
	s.Audit(ctx, a.Principal, r, "app.disconnect", name, nil)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
