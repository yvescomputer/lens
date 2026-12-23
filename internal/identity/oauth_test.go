package identity

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
)

const (
	verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	callback = "http://127.0.0.1:33418/callback"
)

func s256(v string) string {
	h := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func (c *client) register(redirects ...string) string {
	c.e.Helper()
	return c.do("POST", "/oauth/register", obj{"client_name": "Claude Code", "redirect_uris": redirects, "software_version": "1"}).is(201).str("client_id")
}

func authorizeQuery(clientID string, change ...string) string {
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {callback}, "state": {"st&te"}, "scope": {"query manage"},
		"code_challenge": {s256(verifier)}, "code_challenge_method": {"S256"}, "resource": {testOrigin + "/mcp"}}
	for i := 0; i < len(change); i += 2 {
		if change[i+1] == "" {
			q.Del(change[i])
		} else {
			q.Set(change[i], change[i+1])
		}
	}
	return "/oauth/authorize?" + q.Encode()
}

func (r *result) location() *url.URL {
	r.t.Helper()
	r.is(302)
	u, err := url.Parse(r.header.Get("Location"))
	if err != nil {
		r.t.Fatal(err)
	}
	return u
}

// request starts an authorization and returns the id the consent page gets.
func (c *client) request(clientID string, change ...string) string {
	c.e.Helper()
	u := c.do("GET", authorizeQuery(clientID, change...), nil).location()
	if u.Host != "lens.example.com" || u.Path != "/oauth/consent" || u.Query().Get("request") == "" {
		c.e.Fatalf("redirected to %s", u)
	}
	return u.Query().Get("request")
}

func (c *client) approve(request string, scopes ...string) url.Values {
	c.e.Helper()
	u, err := url.Parse(c.do("POST", "/v1/oauth/requests/"+request, obj{"approve": true, "scopes": scopes}).is(200).str("redirect_to"))
	if err != nil {
		c.e.Fatal(err)
	}
	return u.Query()
}

func codeForm(clientID, code string) url.Values {
	return url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code}, "redirect_uri": {callback}, "code_verifier": {verifier}}
}

func refreshForm(clientID, token string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {token}}
}

// connect runs the whole flow and returns the token answer.
func (e *env) connect(user, app *client, scopes ...string) (clientID string, tokens *result) {
	e.Helper()
	clientID = app.register(callback)
	code := user.approve(user.request(clientID), scopes...).Get("code")
	return clientID, app.form("/oauth/token", codeForm(clientID, code)).is(200)
}

func TestOAuthFlow(t *testing.T) {
	e := newEnv(t)
	c, userID, org := e.user("ada@example.com")
	app := e.app()
	clientID := app.register(callback)

	// Without a session the link leads to the consent page, but no further.
	visitor := e.browser()
	id := visitor.request(clientID)
	visitor.do("GET", "/v1/oauth/requests/"+id, nil).fails(401, "unauthorized")
	visitor.do("POST", "/v1/oauth/requests/"+id, obj{"approve": true, "scopes": []string{"query"}}).fails(401, "unauthorized")

	q := c.do("GET", "/v1/oauth/requests/"+id, nil).is(200)
	if q.str("client_name") != "Claude Code" || q.str("redirect_host") != "127.0.0.1:33418" || q.str("redirect_uri") != callback {
		t.Fatalf("%s", q.body)
	}
	back := c.approve(id, "query")
	if back.Get("state") != "st&te" || back.Get("iss") != testOrigin || !strings.HasPrefix(back.Get("code"), "lensa_") {
		t.Fatalf("%v", back)
	}
	c.do("POST", "/v1/oauth/requests/"+id, obj{"approve": true, "scopes": []string{"query"}}).fails(404, "not_found")
	e.mail("ada@example.com", "app was connected")

	r := app.form("/oauth/token", codeForm(clientID, back.Get("code"))).is(200)
	if r.header.Get("Cache-Control") != "no-store" || r.str("token_type") != "Bearer" || r.str("scope") != "query" || r.json()["expires_in"] != 3600.0 {
		t.Fatalf("%s", r.body)
	}
	access := r.str("access_token")
	if !strings.HasPrefix(access, "lenso_") || len(access) != len("lenso_")+43 {
		t.Fatalf("access token %q", access)
	}
	p, err := e.principal(access, "")
	if err != nil || p.Kind != "oauth" || p.UserID != userID || p.OrgID != org || p.Name != "Claude Code" || strings.Join(p.Scopes, " ") != "query" {
		t.Fatalf("%+v %v", p, err)
	}
	app.token = access
	app.do("GET", "/v1/me", nil).fails(403, "session_required")
	app.do("POST", "/v1/oauth/requests/"+c.request(clientID), obj{"approve": true, "scopes": []string{"manage"}}).fails(403, "session_required")

	e.pass(accessLifetime + time.Second)
	if _, err := e.principal(access, ""); err == nil {
		t.Error("an expired access token works")
	}
	grants := c.do("GET", "/v1/oauth/grants", nil).is(200).items()
	if len(grants) != 1 || grants[0]["client_name"] != "Claude Code" || grants[0]["last_used_at"] == nil {
		t.Fatalf("%v", grants)
	}
	app.token = ""
	next := app.form("/oauth/token", refreshForm(clientID, r.str("refresh_token"))).is(200)
	if _, err := e.principal(next.str("access_token"), ""); err != nil {
		t.Error(err)
	}
	eve, _, _ := e.user("eve@example.com")
	eve.do("DELETE", "/v1/oauth/grants/"+grants[0]["id"].(string), nil).fails(404, "not_found")
	c.do("DELETE", "/v1/oauth/grants/"+grants[0]["id"].(string), nil).is(204)
	if _, err := e.principal(next.str("access_token"), ""); err == nil {
		t.Error("works after it was disconnected")
	}
	app.form("/oauth/token", refreshForm(clientID, next.str("refresh_token"))).oauthFails("invalid_grant")
	if a := c.actions(); !strings.Contains(a, "app.connect") || !strings.Contains(a, "app.disconnect") {
		t.Errorf("audit log: %s", a)
	}
}

func TestOAuthDeny(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	id := c.request(e.app().register(callback))
	evil := c.copy()
	evil.origin = "https://evil.example"
	evil.do("POST", "/v1/oauth/requests/"+id, obj{"approve": true, "scopes": []string{"query"}}).fails(403, "bad_origin")
	u, _ := url.Parse(c.do("POST", "/v1/oauth/requests/"+id, obj{"approve": false}).is(200).str("redirect_to"))
	if q := u.Query(); q.Get("error") != "access_denied" || q.Has("code") || q.Get("state") != "st&te" {
		t.Errorf("%v", u)
	}
	if n := e.count(`SELECT count(*) FROM oauth_grants`); n != 0 {
		t.Errorf("%d grants", n)
	}
}

func TestOAuthScopes(t *testing.T) {
	e := newEnv(t)
	_, ids, by := e.team()
	clientID := e.app().register(callback)
	member, owner := by["member"], by["owner"]
	id := member.request(clientID)
	if s := member.do("GET", "/v1/oauth/requests/"+id, nil).is(200).json()["scopes"].([]any); len(s) != 1 || s[0] != "query" {
		t.Errorf("a member is offered %v", s)
	}
	approve := func(c *client, id string, scopes ...string) *result {
		return c.do("POST", "/v1/oauth/requests/"+id, obj{"approve": true, "scopes": scopes})
	}
	approve(member, id, "manage").fails(403, "forbidden")
	approve(member, id).fails(400, "invalid_scope")
	approve(owner, id, "query", "ingest").fails(403, "forbidden") // was never requested
	approve(member, id, "query").is(200)
	member.do("GET", "/v1/oauth/requests/"+member.request(clientID, "scope", "manage"), nil).fails(403, "forbidden")

	// A grant follows the role of the person who gave it, and ends with the membership.
	app := e.app()
	_, tokens := e.connect(by["admin"], app, "query", "manage")
	owner.do("PATCH", "/v1/members/"+ids["admin"], obj{"role": "member"}).is(200)
	if p, err := e.principal(tokens.str("access_token"), ""); err != nil || p.Has(core.ScopeManage) || !p.Has(core.ScopeQuery) {
		t.Errorf("%+v %v", p, err)
	}
	owner.do("DELETE", "/v1/members/"+ids["admin"], nil).is(204)
	if _, err := e.principal(tokens.str("access_token"), ""); err == nil {
		t.Error("the grant outlived the membership")
	}
}

func TestAuthorizeRequests(t *testing.T) {
	e := newEnv(t)
	c := e.browser()
	clientID := c.register(callback, "https://app.example.com/cb?x=1", "cursor://anysphere.cursor/oauth")

	// Nothing may be redirected before client and address are known to match.
	for _, change := range [][]string{
		{"client_id", "cli_unknown"},
		{"client_id", ""},
		{"redirect_uri", ""},
		{"redirect_uri", "https://evil.example/cb"},
		{"redirect_uri", "https://app.example.com/cb"},
		{"redirect_uri", "https://app.example.com/cb?x=1&y=2"},
		{"redirect_uri", "https://app.example.com:444/cb?x=1"},
		{"redirect_uri", "https://app.example.com/cb/../evil?x=1"},
		{"redirect_uri", "http://127.0.0.1:33418/other"},
		{"redirect_uri", "http://127.0.0.1:33418@evil.example/callback"},
		{"redirect_uri", "http://localhost:33418/callback"},
		{"redirect_uri", "http://127.0.0.1.evil.example:33418/callback"},
		{"redirect_uri", "https://127.0.0.1:33418/callback"},
		{"redirect_uri", callback + "#x"},
		{"redirect_uri", callback + "?x"},
		{"redirect_uri", "javascript:alert(1)"},
	} {
		if r := c.do("GET", authorizeQuery(clientID, change...), nil); r.status != 400 || r.header.Get("Location") != "" || !strings.HasPrefix(r.header.Get("Content-Type"), "text/plain") {
			t.Errorf("%v: %d %s", change, r.status, r.header.Get("Location"))
		}
	}
	if r := c.do("GET", authorizeQuery(clientID)+"&redirect_uri=https://evil.example/", nil); r.status != 400 {
		t.Errorf("two redirect URIs: %d", r.status)
	}
	for _, x := range [][]string{
		{"unsupported_response_type", "response_type", "token"},
		{"invalid_request", "code_challenge", ""},
		{"invalid_request", "code_challenge_method", ""},
		{"invalid_request", "code_challenge_method", "plain"},
		{"invalid_request", "code_challenge", "short"},
		{"invalid_scope", "scope", "admin"},
		{"invalid_target", "resource", "https://other.example/mcp"},
	} {
		q := c.do("GET", authorizeQuery(clientID, x[1:]...), nil).location()
		if q.Host != "127.0.0.1:33418" || q.Query().Get("error") != x[0] || q.Query().Get("state") != "st&te" || q.Query().Get("iss") != testOrigin {
			t.Errorf("%v: %s", x, q)
		}
	}
	c.request(clientID, "redirect_uri", "http://127.0.0.1:50000/callback") // any port on loopback
	c.request(clientID, "redirect_uri", "https://app.example.com/cb?x=1")
	c.request(clientID, "scope", "query offline_access")
	c.request(clientID, "scope", "", "resource", testOrigin+"/")

	ada, _, _ := e.user("ada@example.com")
	for redirect, want := range map[string]string{
		"https://app.example.com/cb?x=1":  "https://app.example.com/cb?x=1&code=",
		"cursor://anysphere.cursor/oauth": "cursor://anysphere.cursor/oauth?code=",
	} {
		id := ada.request(clientID, "redirect_uri", redirect)
		if to := ada.do("POST", "/v1/oauth/requests/"+id, obj{"approve": true, "scopes": []string{"query"}}).is(200).str("redirect_to"); !strings.HasPrefix(to, want) {
			t.Errorf("redirect to %s", to)
		}
	}
	id := ada.request(clientID)
	e.pass(requestLifetime + time.Second)
	ada.do("GET", "/v1/oauth/requests/"+id, nil).fails(404, "not_found")
}

func TestRegister(t *testing.T) {
	e := newEnv(t)
	for _, u := range []string{"", "x", "/cb", "http://evil.example/cb", "javascript://x/%0aalert(1)", "JavaScript://x/", "data://x/", "file://host/x",
		"https://u:p@example.com/", "https://example.com/#f", "https://example.com/a b", "https://ex\u00e4mple.com/", "https:example.com", `https://example.com\@evil.example/`} {
		e.app().do("POST", "/oauth/register", obj{"redirect_uris": []string{u}}).oauthFails("invalid_redirect_uri")
	}
	e.app().do("POST", "/oauth/register", obj{"client_name": "x"}).oauthFails("invalid_redirect_uri")
	e.app().do("POST", "/oauth/register", obj{"client_name": "see https://evil.example", "redirect_uris": []string{callback}}).oauthFails("invalid_client_metadata")
	e.app().send("POST", "/oauth/register", "application/json", strings.NewReader("{")).oauthFails("invalid_client_metadata")
	c := e.app()
	limited := false
	for range 30 {
		limited = limited || c.do("POST", "/oauth/register", obj{"redirect_uris": []string{callback}}).status == 429
	}
	if !limited {
		t.Error("registration is not throttled")
	}
	e.pass(91 * 24 * time.Hour)
	if err := e.s.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM oauth_clients`); n != 0 {
		t.Errorf("%d unused clients kept", n)
	}
}

func TestCodeExchange(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	app := e.app()
	clientID, other := app.register(callback), app.register(callback)
	fresh := func() string { return c.approve(c.request(clientID), "query").Get("code") }
	code := fresh()
	for name, change := range map[string][2]string{
		"other client":     {"client_id", other},
		"wrong verifier":   {"code_verifier", strings.Repeat("a", 43)},
		"no verifier":      {"code_verifier", ""},
		"the challenge":    {"code_verifier", s256(verifier)},
		"other redirect":   {"redirect_uri", "http://127.0.0.1:1/callback"},
		"unknown code":     {"code", "lensa_x"},
		"code as a prefix": {"code", code + "x"},
	} {
		f := codeForm(clientID, code)
		f.Set(change[0], change[1])
		if r := app.form("/oauth/token", f); r.status != 400 || r.json()["error"] != "invalid_grant" {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	f := codeForm(clientID, code)
	f.Set("resource", "https://other.example")
	app.form("/oauth/token", f).oauthFails("invalid_target")
	f = codeForm(clientID, code)
	f["code"] = append(f["code"], "x")
	app.form("/oauth/token", f).oauthFails("invalid_request")
	app.form("/oauth/token", url.Values{"grant_type": {"password"}, "client_id": {clientID}}).oauthFails("unsupported_grant_type")
	app.form("/oauth/token", url.Values{"grant_type": {"authorization_code"}}).oauthFails("invalid_request")
	app.do("GET", "/oauth/token?"+codeForm(clientID, code).Encode(), nil).is(405)

	tokens := app.form("/oauth/token", codeForm(clientID, code)).is(200)
	e.mails()
	// A code that comes back means someone else has seen it: everything issued for it ends.
	app.form("/oauth/token", codeForm(clientID, code)).oauthFails("invalid_grant")
	if _, err := e.principal(tokens.str("access_token"), ""); err == nil {
		t.Error("tokens survived the reuse of their code")
	}
	e.mail("ada@example.com", "disconnected")
	if !strings.Contains(c.actions(), "app.reuse_detected") {
		t.Error("reuse is not in the audit log")
	}
	late := fresh()
	e.pass(authCodeLife + time.Second)
	app.form("/oauth/token", codeForm(clientID, late)).oauthFails("invalid_grant")

	// Some libraries put the client id into a Basic header, and OAuth 2.1 drops redirect_uri.
	f = codeForm(clientID, fresh())
	f.Del("client_id")
	f.Del("redirect_uri")
	app.headers = map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(clientID+":"))}
	app.form("/oauth/token", f).is(200)
}

func TestCodeExchangeInParallel(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	app := e.app()
	clientID := app.register(callback)
	code := c.approve(c.request(clientID), "query").Get("code")
	var wg sync.WaitGroup
	got := make([]*result, 8)
	for i := range got {
		wg.Go(func() { got[i] = app.copy().form("/oauth/token", codeForm(clientID, code)) })
	}
	wg.Wait()
	won := 0
	for _, r := range got {
		if r.status == 200 {
			won++
		}
	}
	if won > 1 {
		t.Errorf("one code gave %d token pairs", won)
	}
}

func TestRefreshRotation(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	app := e.app()
	clientID, first := e.connect(c, app, "query")
	other := app.register(callback)
	app.form("/oauth/token", refreshForm(other, first.str("refresh_token"))).oauthFails("invalid_grant")
	app.form("/oauth/token", refreshForm(clientID, first.str("access_token"))).oauthFails("invalid_grant")
	wide := refreshForm(clientID, first.str("refresh_token"))
	wide.Set("scope", "query manage")
	app.form("/oauth/token", wide).oauthFails("invalid_scope")

	second := app.form("/oauth/token", refreshForm(clientID, first.str("refresh_token"))).is(200)
	third := app.form("/oauth/token", refreshForm(clientID, second.str("refresh_token"))).is(200)
	if _, err := e.principal(third.str("access_token"), ""); err != nil {
		t.Fatal(err)
	}
	e.mails()
	// The thief comes with the first token: the whole family ends, the newest tokens included.
	app.form("/oauth/token", refreshForm(clientID, first.str("refresh_token"))).oauthFails("invalid_grant")
	if _, err := e.principal(third.str("access_token"), ""); err == nil {
		t.Error("access survived refresh token reuse")
	}
	app.form("/oauth/token", refreshForm(clientID, third.str("refresh_token"))).oauthFails("invalid_grant")
	e.mail("ada@example.com", "disconnected")

	clientID, r := e.connect(c, app, "query")
	for range 6 { // used every 55 days, a grant lasts until its year is over
		e.pass(55 * 24 * time.Hour)
		if err := e.s.cleanup(t.Context()); err != nil {
			t.Fatal(err)
		}
		r = app.form("/oauth/token", refreshForm(clientID, r.str("refresh_token"))).is(200)
	}
	e.pass(36 * 24 * time.Hour)
	app.form("/oauth/token", refreshForm(clientID, r.str("refresh_token"))).oauthFails("invalid_grant")

	clientID, r = e.connect(e.again(c), app, "query")
	e.pass(refreshLifetime + time.Second)
	app.form("/oauth/token", refreshForm(clientID, r.str("refresh_token"))).oauthFails("invalid_grant")
	if err := e.s.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM oauth_tokens`); n != 0 {
		t.Errorf("%d expired tokens kept", n)
	}
}

// again signs ada in once more after a long jump in time.
func (e *env) again(c *client) *client {
	e.Helper()
	c.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200)
	return c
}

func TestRevoke(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	app := e.app()
	clientID, r := e.connect(c, app, "query")
	app.form("/oauth/revoke", url.Values{"token": {"lensr_unknown"}, "client_id": {clientID}}).is(200)
	app.form("/oauth/revoke", url.Values{"token": {r.str("refresh_token")}, "client_id": {"cli_other"}}).oauthFails("invalid_grant")
	if _, err := e.principal(r.str("access_token"), ""); err != nil {
		t.Fatal(err)
	}
	app.form("/oauth/revoke", url.Values{"token": {r.str("refresh_token")}, "client_id": {clientID}}).is(200)
	if _, err := e.principal(r.str("access_token"), ""); err == nil {
		t.Error("works after revocation")
	}
}

func pollForm(code string) url.Values {
	return url.Values{"grant_type": {deviceGrant}, "client_id": {"lens-cli"}, "device_code": {code}}
}

func TestDeviceLogin(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	cli := e.app()
	cli.form("/oauth/device", url.Values{"client_id": {cli.register(callback)}}).oauthFails("unauthorized_client")
	start := func() (*result, string) {
		r := cli.form("/oauth/device", url.Values{"client_id": {"lens-cli"}}).is(200)
		return r, r.str("device_code")
	}
	r, code := start()
	shown := r.str("user_code")
	if len(shown) != 9 || shown[4] != '-' || r.str("verification_uri_complete") != testOrigin+"/device?code="+shown {
		t.Fatalf("%s", r.body)
	}
	cli.form("/oauth/token", pollForm(code)).oauthFails("authorization_pending")
	cli.form("/oauth/token", pollForm(code)).oauthFails("slow_down")
	e.pass(6 * time.Second)
	cli.form("/oauth/token", pollForm(code)).oauthFails("slow_down") // the interval has grown to 10 s
	e.pass(20 * time.Second)
	cli.form("/oauth/token", pollForm(code)).oauthFails("authorization_pending")

	e.browser().do("GET", "/v1/oauth/device/"+shown, nil).fails(401, "unauthorized")
	typed := strings.ToLower(strings.ReplaceAll(shown, "-", ""))
	d := c.do("GET", "/v1/oauth/device/"+typed, nil).is(200)
	if d.str("client_name") != "Lens CLI" || d.str("ip") != cli.ip || d.json()["same_network"] != false || d.str("user_code") != shown {
		t.Fatalf("%s", d.body)
	}
	evil := c.copy()
	evil.origin = "https://evil.example"
	evil.do("POST", "/v1/oauth/device/"+shown, obj{"approve": true}).fails(403, "bad_origin")
	c.do("POST", "/v1/oauth/device/"+shown, obj{"approve": true}).is(200)
	c.do("POST", "/v1/oauth/device/"+shown, obj{"approve": true}).fails(404, "not_found")
	e.pass(20 * time.Second)
	wrong := pollForm(code)
	wrong.Set("client_id", "other")
	cli.form("/oauth/token", wrong).oauthFails("invalid_grant")
	tok := cli.form("/oauth/token", pollForm(code)).is(200).str("access_token")
	e.mail("ada@example.com", "New sign-in")
	e.pass(20 * time.Second)
	cli.form("/oauth/token", pollForm(code)).oauthFails("expired_token")
	cli.token = tok
	if me := cli.do("GET", "/v1/me", nil).is(200).json()["user"].(obj); me["email"] != "ada@example.com" {
		t.Errorf("%v", me)
	}
	cli.token = ""

	r, code = start()
	c.do("POST", "/v1/oauth/device/"+r.str("user_code"), obj{"approve": false}).is(200)
	cli.form("/oauth/token", pollForm(code)).oauthFails("access_denied")

	r, code = start()
	e.pass(deviceCodeLife + time.Second)
	c.do("GET", "/v1/oauth/device/"+r.str("user_code"), nil).fails(404, "not_found")
	cli.form("/oauth/token", pollForm(code)).oauthFails("expired_token")

	// An approval does not outlive a password change.
	r, code = start()
	c.do("POST", "/v1/oauth/device/"+r.str("user_code"), obj{"approve": true}).is(200)
	c.do("POST", "/v1/me/password", obj{"current": password, "new": password2}).is(200)
	cli.form("/oauth/token", pollForm(code)).oauthFails("expired_token")

	limited := false
	for range 30 {
		limited = limited || c.do("GET", "/v1/oauth/device/BCDFGHJK", nil).status == 429
	}
	if !limited {
		t.Error("user codes can be guessed without limit")
	}
}

func TestMetadata(t *testing.T) {
	e := newEnv(t)
	c := e.app()
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		if r := c.do("GET", path, nil).is(200); r.str("resource") != testOrigin+"/mcp" {
			t.Errorf("%s", r.body)
		}
	}
	if r := c.do("GET", "/.well-known/oauth-authorization-server", nil).is(200); r.str("issuer") != testOrigin {
		t.Errorf("%s", r.body)
	}
}

// The official Go MCP client connects by itself: discovery, registration, PKCE, tokens.
func TestMCPClientInterop(t *testing.T) {
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	e := newEnv(t, func(c *Config) { c.Origin = srv.URL })
	httpx.PublicOrigin = srv.URL
	defer func() { httpx.PublicOrigin = "" }()
	user, _, _ := e.user("ada@example.com")
	mux.Handle("/", e.mux)
	who := make(chan *core.Principal, 100)
	server := mcp.NewServer(&mcp.Implementation{Name: "lens", Version: "test"}, nil)
	type empty struct{}
	mcp.AddTool(server, &mcp.Tool{Name: "overview"}, func(context.Context, *mcp.CallToolRequest, empty) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fine"}}}, nil, nil
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		p, err := e.s.Authenticate(r)
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		who <- p
		h.ServeHTTP(w, r)
	})

	handler, err := auth.NewAuthorizationCodeHandler(&auth.AuthorizationCodeHandlerConfig{
		DynamicClientRegistrationConfig: &auth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{
			RedirectURIs: []string{callback}, ClientName: "Interop", GrantTypes: []string{"authorization_code", "refresh_token"}}},
		AuthorizationCodeFetcher: func(_ context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
			u, err := url.Parse(args.URL)
			if err != nil {
				return nil, err
			}
			consent := user.do("GET", u.RequestURI(), nil).location()
			back := user.approve(consent.Query().Get("request"), "query", "manage")
			return &auth.AuthorizationResult{Code: back.Get("code"), State: back.Get("state"), Iss: back.Get("iss")}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", OAuthHandler: handler, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "overview"}); err != nil || res.IsError {
		t.Fatalf("%+v %v", res, err)
	}
	if p := <-who; p.Kind != "oauth" || p.Name != "Interop" || strings.Join(p.Scopes, " ") != "query manage" {
		t.Errorf("%+v", p)
	}
}
