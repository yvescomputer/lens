package identity

import (
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

func signupBody(email string) obj { return obj{"email": email, "password": password, "name": "Ada"} }

func TestSignupVerifyAndLogin(t *testing.T) {
	e := newEnv(t)
	c := e.browser()
	c.do("POST", "/v1/auth/signup", signupBody(" Ada@Example.com ")).is(202)
	m := e.mail("ada@example.com", "is your Lens code")
	if !sixDigits.MatchString(m.Code) || m.Subject != m.Code+" is your Lens code" {
		t.Fatalf("mail %+v", m)
	}
	link, _ := url.Parse(m.URL)
	if link.Path != "/verify" || link.Query().Get("email") != "ada@example.com" || link.Query().Get("code") != m.Code {
		t.Fatalf("link %s", m.URL)
	}
	c.do("GET", "/v1/me", nil).fails(401, "unauthorized")
	c.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).fails(403, "email_unverified")

	r := c.do("POST", "/v1/auth/verify-email", obj{"email": "ada@example.com", "code": m.Code}).is(200)
	if r.str("status") != "ok" || strings.Contains(r.body, "session_token") {
		t.Fatalf("a browser must get a cookie and no token: %s", r.body)
	}
	me := c.do("GET", "/v1/me", nil).is(200).json()
	org := me["orgs"].([]any)[0].(obj)
	if me["user"].(obj)["email"] != "ada@example.com" || org["role"] != "owner" || org["name"] != "Ada's org" {
		t.Fatalf("me: %v", me)
	}
	c.do("POST", "/v1/auth/verify-email", obj{"email": "ada@example.com", "code": m.Code}).fails(400, "invalid_code")

	c.do("POST", "/v1/auth/logout", nil).is(204)
	c.do("GET", "/v1/me", nil).fails(401, "unauthorized")
	c.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password2}).fails(401, "invalid_credentials")
	c.do("POST", "/v1/auth/login", obj{"email": "ADA@example.com", "password": password}).is(200)
	e.s.bg.Wait()
	for _, want := range []string{"account.create", "auth.login", "auth.logout", "auth.login_failed"} {
		if !strings.Contains(c.actions(), want) {
			t.Errorf("no %s in the audit log", want)
		}
	}
}

func TestNativeClientsGetABearerToken(t *testing.T) {
	e := newEnv(t)
	e.user("ada@example.com")
	a := e.app()
	r := a.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password, "client": "ios"}).is(200)
	token := r.str("session_token")
	if !strings.HasPrefix(token, "lenss_") || len(token) != len("lenss_")+43 || len(a.cookies) != 0 {
		t.Fatalf("token %q, cookies %v", token, a.cookies)
	}
	a.token = token
	a.do("GET", "/v1/me", nil).is(200)
	a.do("PATCH", "/v1/me", obj{"name": "Ada L"}).is(200) // no Origin needed

	// The two kinds are not interchangeable.
	thief := e.browser()
	thief.cookies[sessionCookie] = token
	thief.do("GET", "/v1/me", nil).fails(401, "unauthorized")
	web := e.browser()
	web.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200)
	thief = e.app()
	thief.token = web.cookies[sessionCookie]
	thief.do("GET", "/v1/me", nil).fails(401, "unauthorized")

	a.do("POST", "/v1/auth/logout", nil).is(204)
	a.do("GET", "/v1/me", nil).fails(401, "unauthorized")
}

// Every answer about an address must be the same, whether it has an account or not.
func TestNoEnumeration(t *testing.T) {
	e := newEnv(t)
	e.user("known@example.com")
	same := func(name string, fn func(c *client, email string) *result) {
		t.Helper()
		a, b := fn(e.browser(), "known@example.com"), fn(e.browser(), "nobody@example.com")
		if a.status != b.status || a.body != b.body {
			t.Errorf("%s: %d %s versus %d %s", name, a.status, a.body, b.status, b.body)
		}
		for k := range a.header {
			if b.header.Get(k) == "" {
				t.Errorf("%s: header %s only for known addresses", name, k)
			}
		}
	}
	same("signup", func(c *client, m string) *result { return c.do("POST", "/v1/auth/signup", signupBody(m)) })
	same("resend", func(c *client, m string) *result {
		return c.do("POST", "/v1/auth/verify-email/resend", obj{"email": m})
	})
	same("verify", func(c *client, m string) *result {
		return c.do("POST", "/v1/auth/verify-email", obj{"email": m, "code": "000000"})
	})
	same("login", func(c *client, m string) *result {
		return c.do("POST", "/v1/auth/login", obj{"email": m, "password": password2})
	})
	same("forgot", func(c *client, m string) *result { return c.do("POST", "/v1/auth/forgot", obj{"email": m}) })

	// Neither may the throttles differ, also after the attacker signed up with both addresses.
	probe := func(email string) (out []int) {
		c := e.browser()
		c.do("POST", "/v1/auth/signup", signupBody(email))
		e.s.bg.Wait()
		for range 8 {
			out = append(out, c.do("POST", "/v1/auth/verify-email", obj{"email": email, "code": "111111"}).status)
			out = append(out, c.do("POST", "/v1/auth/login", obj{"email": email, "password": password2}).status)
			e.s.bg.Wait()
		}
		return out
	}
	a, b := probe("known@example.com"), probe("nobody@example.com")
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("throttle differs: %v versus %v", a, b)
		}
	}
	if m := e.mails(); len(m) == 0 {
		t.Error("the owner was not told about the sign-up attempt")
	}
}

func TestUnknownAccountCostsAHash(t *testing.T) {
	e := newEnv(t)
	e.s.passwords = newHasher(e.s.cfg.Keys.Pepper(), argonParams{memoryKiB: 32 << 10, time: 2, threads: 1})
	e.user("known@example.com")
	measure := func(email string) time.Duration {
		best := time.Hour
		for range 5 {
			c := e.browser()
			start := time.Now()
			c.do("POST", "/v1/auth/login", obj{"email": email, "password": password2}).fails(401, "invalid_credentials")
			best = min(best, time.Since(start))
		}
		return best
	}
	known, unknown := measure("known@example.com"), measure("nobody@example.com")
	if ratio := float64(known) / float64(unknown); ratio < 0.5 || ratio > 2 {
		t.Errorf("known %v, unknown %v", known, unknown)
	}
}

func TestSignupOfExistingAccount(t *testing.T) {
	e := newEnv(t)
	e.user("ada@example.com")
	c := e.browser()
	c.do("POST", "/v1/auth/signup", obj{"email": "ada@example.com", "password": password2, "name": "Eve"}).is(202)
	if m := e.mail("ada@example.com", "already have"); m.Code != "" {
		t.Error("an existing owner got a code")
	}
	// The same answer as for a new address, but no way in.
	c.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password2}).fails(403, "email_unverified")
	c.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200)
}

func TestVerifyCodeLimits(t *testing.T) {
	e := newEnv(t)
	c := e.browser()
	c.do("POST", "/v1/auth/signup", signupBody("ada@example.com")).is(202)
	code := e.mail("ada@example.com", "code").Code
	wrong := "000000"
	if code == wrong {
		wrong = "000001"
	}
	verify := func(c *client, code string) *result {
		r := c.do("POST", "/v1/auth/verify-email", obj{"email": "ada@example.com", "code": code})
		e.s.bg.Wait()
		return r
	}
	// Strangers at other addresses cannot use up the tries of the browser that signed up.
	for range 10 {
		verify(e.browser(), wrong).fails(400, "invalid_code")
	}
	verify(e.browser(), code).fails(400, "invalid_code") // their five tries are gone
	for range 5 {
		verify(c, wrong).fails(400, "invalid_code")
	}
	if r := verify(c, code).fails(429, "rate_limited"); r.header.Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	e.pass(time.Minute)
	verify(c, code).fails(400, "invalid_code") // five tries per code, waiting does not help
	e.pass(time.Minute)
	c.do("POST", "/v1/auth/verify-email/resend", obj{"email": "ada@example.com"}).is(202)
	fresh := e.mail("ada@example.com", "code").Code
	e.pass(codeLifetime + time.Second)
	verify(c, fresh).fails(400, "invalid_code") // too old
	e.pass(time.Hour)
	c.do("POST", "/v1/auth/verify-email/resend", obj{"email": "ada@example.com"}).is(202)
	again := e.mail("ada@example.com", "code").Code
	verify(c, again[:3]+" "+again[3:]).is(200)
}

func TestParallelCodeGuessesAreBounded(t *testing.T) {
	e := newEnv(t)
	c := e.browser()
	c.do("POST", "/v1/auth/signup", signupBody("ada@example.com")).is(202)
	e.mails()
	var tried sync.Map
	var wg sync.WaitGroup
	n := 200
	for i := range n {
		b := e.browser()
		wg.Go(func() {
			tried.Store(i, b.do("POST", "/v1/auth/verify-email", obj{"email": "ada@example.com", "code": "x"}).status)
		})
	}
	wg.Wait()
	passed := 0
	tried.Range(func(_, v any) bool {
		if v == 400 {
			passed++
		}
		return true
	})
	if passed > 30 {
		t.Errorf("%d parallel guesses were checked", passed)
	}
}

// An attacker signs up with the victim's address and hopes that the victim confirms it.
func TestPreHijack(t *testing.T) {
	e := newEnv(t)
	attacker, victim := e.browser(), e.browser()
	attacker.do("POST", "/v1/auth/signup", obj{"email": "ada@example.com", "password": password2, "name": "Eve"}).is(202)
	e.mails()
	victim.do("POST", "/v1/auth/signup", signupBody("ada@example.com")).is(202)
	code := e.mail("ada@example.com", "code").Code
	victim.do("POST", "/v1/auth/verify-email", obj{"email": "ada@example.com", "code": code}).is(200)
	e.browser().do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password2}).fails(401, "invalid_credentials")
	e.browser().do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200)

	// On another device nobody can tell whose password is right, so the owner chooses a new one by mail.
	attacker.do("POST", "/v1/auth/signup", obj{"email": "bob@example.com", "password": password2, "name": "Eve"}).is(202)
	attackCode := e.mail("bob@example.com", "code").Code
	victim.do("POST", "/v1/auth/signup", signupBody("bob@example.com")).is(202)
	e.mails()
	phone := e.browser()
	phone.do("POST", "/v1/auth/verify-email", obj{"email": "bob@example.com", "code": attackCode}).is(200)
	reset := e.mail("bob@example.com", "Choose your password")
	for _, p := range []string{password, password2} {
		e.browser().do("POST", "/v1/auth/login", obj{"email": "bob@example.com", "password": p}).fails(401, "invalid_credentials")
	}
	u, _ := url.Parse(reset.URL)
	phone.do("POST", "/v1/auth/reset", obj{"token": u.Query().Get("token"), "password": "fig lantern quartz river"}).is(200)
	e.browser().do("POST", "/v1/auth/login", obj{"email": "bob@example.com", "password": "fig lantern quartz river"}).is(200)
}

func TestSignupModes(t *testing.T) {
	closed := newEnv(t, func(c *Config) { c.Signups = "closed" })
	closed.browser().do("POST", "/v1/auth/signup", signupBody("ada@example.com")).fails(403, "signups_closed")

	e := newEnv(t, func(c *Config) { c.Signups = "invite" })
	owner, _, _ := e.user("owner@example.com")
	c := e.browser()
	c.do("POST", "/v1/auth/signup", signupBody("ada@example.com")).is(202)
	if m := e.mail("ada@example.com", "invite only"); m.Code != "" {
		t.Fatal("got a code without an invite")
	}
	owner.do("POST", "/v1/invites", obj{"email": "ada@example.com", "role": "member"}).is(201)
	e.mails()
	c.do("POST", "/v1/auth/signup", signupBody("ada@example.com")).is(202)
	c.do("POST", "/v1/auth/verify-email", obj{"email": "ada@example.com", "code": e.mail("ada@example.com", "code").Code}).is(200)
}

func TestInputRules(t *testing.T) {
	e := newEnv(t)
	c := e.browser()
	for _, email := range []string{"", "ada", "ada@", "ada@localhost", "ada@example.com\nBcc: x@example.com", "a b@example.com", "ada@example.com,bob@example.com", strings.Repeat("a", 65) + "@example.com"} {
		c.do("POST", "/v1/auth/signup", signupBody(email)).fails(400, "invalid_email")
	}
	for _, p := range []string{"short", "aaaaaaaaaaaaaaaa", "password12345", "Password2026!!!", "123456789012", "qwertyuiop123", "ada.lovelace@example.com", strings.Repeat("ab1cde", 60)} {
		c.do("POST", "/v1/auth/signup", obj{"email": "ada.lovelace@example.com", "password": p, "name": "Ada"}).fails(400, "weak_password")
	}
	for _, n := range []string{"visit https://example.com", "a\x00b", strings.Repeat("x", 81)} {
		c.do("POST", "/v1/auth/signup", obj{"email": "ada@example.com", "password": password, "name": n}).fails(400, "invalid_name")
	}
	if len(e.mails()) != 0 {
		t.Error("a refused sign-up sent mail")
	}
}

func TestOriginChecks(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	for _, origin := range []string{"https://evil.example", "null", "", testOrigin + ".evil.example", "http://lens.example.com"} {
		evil := c.copy()
		evil.origin = origin
		evil.do("PATCH", "/v1/me", obj{"name": "x"}).fails(403, "bad_origin")
		evil.do("POST", "/v1/tokens", obj{"name": "x", "scopes": []string{"query"}}).fails(403, "bad_origin")
		evil.do("POST", "/v1/auth/logout", nil).fails(403, "bad_origin")
		evil.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).fails(403, "bad_origin")
		if origin != "" {
			evil.do("POST", "/v1/auth/signup", signupBody("eve@example.com")).fails(403, "bad_origin")
			evil.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password, "client": "cli"}).fails(403, "bad_origin")
		}
	}
	c.do("GET", "/v1/me", nil).is(200)
}

func TestLoginThrottle(t *testing.T) {
	e := newEnv(t)
	owner, _, _ := e.user("ada@example.com")
	attacker := e.browser()
	guess := func(c *client) *result {
		return c.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password2})
	}
	for range 5 {
		guess(attacker).fails(401, "invalid_credentials")
	}
	var last time.Duration
	for range 12 {
		r := guess(attacker).fails(429, "rate_limited")
		wait, err := time.ParseDuration(r.header.Get("Retry-After") + "s")
		if err != nil || wait < last || wait > 15*time.Minute {
			t.Fatalf("wait %v after %v", wait, last)
		}
		last = wait
		e.pass(wait)
		guess(attacker).fails(401, "invalid_credentials")
	}
	if last != 15*time.Minute {
		t.Errorf("the delay ended at %v", last)
	}
	// The right password does not get through while waiting either.
	attacker.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).fails(429, "rate_limited")

	// Many networks at once: the account itself slows down, but the owner's browser gets in at once,
	// and any other browser of the owner after less than a minute.
	for range 80 {
		guess(e.browser())
	}
	guess(e.browser()).fails(429, "rate_limited")
	owner.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200)
	e.pass(46 * time.Second)
	e.browser().do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200)
}

func TestPasswordSprayFromOneAddress(t *testing.T) {
	e := newEnv(t)
	c := e.browser()
	limited := 0
	for i := range 40 {
		if c.do("POST", "/v1/auth/login", obj{"email": "user" + itoa(i) + "@example.com", "password": password2}).status == 429 {
			limited++
		}
	}
	if limited == 0 {
		t.Error("one address tried 40 accounts without a wait")
	}
	// Addresses of one IPv6 network count as one.
	c = e.browser()
	limited = 0
	for i := range 40 {
		c.ip = "[2001:db8:1:2::" + itoa(i+1) + "]"
		if c.do("POST", "/v1/auth/login", obj{"email": "v6user" + itoa(i) + "@example.com", "password": password2}).status == 429 {
			limited++
		}
	}
	if limited == 0 {
		t.Error("an IPv6 /64 is not one network")
	}
}

func TestReset(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	secret, _ := c.enable2FA()
	e.browser().do("POST", "/v1/auth/forgot", obj{"email": "ada@example.com"}).is(202)
	first, _ := url.Parse(e.mail("ada@example.com", "Reset your password").URL)
	e.browser().do("POST", "/v1/auth/forgot", obj{"email": "ada@example.com"}).is(202)
	second, _ := url.Parse(e.mail("ada@example.com", "Reset your password").URL)

	b := e.browser()
	tok := second.Query().Get("token")
	b.do("POST", "/v1/auth/reset", obj{"token": tok, "password": "short"}).fails(400, "weak_password") // the link survives a typo
	b.do("POST", "/v1/auth/reset", obj{"token": tok + "x", "password": password2}).fails(400, "invalid_token")
	b.do("POST", "/v1/auth/reset", obj{"token": tok, "password": password2}).is(200)
	e.mail("ada@example.com", "password was changed")
	b.do("GET", "/v1/me", nil).fails(401, "unauthorized") // no session without the second factor
	for _, used := range []string{tok, first.Query().Get("token")} {
		b.do("POST", "/v1/auth/reset", obj{"token": used, "password": password}).fails(400, "invalid_token")
	}
	c.do("GET", "/v1/me", nil).fails(401, "unauthorized") // old sessions ended
	b.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).fails(401, "invalid_credentials")
	r := b.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password2}).is(200)
	if r.str("status") != "2fa_required" {
		t.Fatalf("reset turned two-factor off: %s", r.body)
	}
	b.do("POST", "/v1/auth/login/2fa", obj{"challenge": r.str("challenge"), "code": e.totp(secret)}).is(200)

	b.do("POST", "/v1/auth/forgot", obj{"email": "ada@example.com"}).is(202)
	late, _ := url.Parse(e.mail("ada@example.com", "Reset your password").URL)
	e.pass(resetLifetime + time.Second)
	b.do("POST", "/v1/auth/reset", obj{"token": late.Query().Get("token"), "password": password}).fails(400, "invalid_token")
}

func TestResetIsSingleUseInParallel(t *testing.T) {
	e := newEnv(t)
	e.user("ada@example.com")
	e.browser().do("POST", "/v1/auth/forgot", obj{"email": "ada@example.com"}).is(202)
	link, _ := url.Parse(e.mail("ada@example.com", "Reset").URL)
	var mu sync.Mutex
	var wg sync.WaitGroup
	won := 0
	for i := range 8 {
		c := e.browser()
		wg.Go(func() {
			if c.do("POST", "/v1/auth/reset", obj{"token": link.Query().Get("token"), "password": password2 + itoa(i)}).status == 200 {
				mu.Lock()
				won++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if won != 1 {
		t.Errorf("%d requests used one reset link", won)
	}
}

// Someone who keeps asking for reset mails must not stop the owner from getting one.
func TestResetMailLimits(t *testing.T) {
	e := newEnv(t)
	owner, _, _ := e.user("ada@example.com")
	sent := 0
	for range 30 {
		if e.browser().do("POST", "/v1/auth/forgot", obj{"email": "ada@example.com"}).status == 202 {
			sent++
		}
	}
	if sent > 5 {
		t.Errorf("%d mails to one address", sent)
	}
	e.mails()
	owner.do("POST", "/v1/auth/forgot", obj{"email": "ada@example.com"}).is(202)
	e.mail("ada@example.com", "Reset")
}

func TestSessionLifetimes(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	for range 4 { // in use: 80 days
		e.pass(20 * 24 * time.Hour)
		c.do("GET", "/v1/me", nil).is(200)
	}
	e.pass(11 * 24 * time.Hour) // day 91
	c.do("GET", "/v1/me", nil).fails(401, "unauthorized")

	c.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200)
	e.pass(sessionIdle + time.Minute)
	c.do("GET", "/v1/me", nil).fails(401, "unauthorized")
	if err := e.s.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM sessions`); n != 0 {
		t.Errorf("%d expired sessions left", n)
	}
}

func TestSessionFixation(t *testing.T) {
	e := newEnv(t)
	e.user("ada@example.com")
	c := e.browser()
	c.cookies[sessionCookie] = "lenss_planted"
	c.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200)
	first := c.cookies[sessionCookie]
	if first == "lenss_planted" {
		t.Fatal("kept a planted session id")
	}
	c.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200)
	old := e.browser()
	old.cookies[sessionCookie] = first
	old.do("GET", "/v1/me", nil).fails(401, "unauthorized")
}

func TestNewDeviceMail(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	login := obj{"email": "ada@example.com", "password": password}
	c.ip = freshIP() // same browser, other network
	c.do("POST", "/v1/auth/login", login).is(200)
	if m := e.mails(); len(m) != 0 {
		t.Fatalf("mail for a known browser: %+v", m)
	}
	other := e.browser()
	other.ua = "Mozilla/5.0 <script>alert(1)</script> (Windows NT 10.0) Chrome/150"
	other.do("POST", "/v1/auth/login", login).is(200)
	body := strings.Join(e.mail("ada@example.com", "New sign-in").Body, "\n")
	if !strings.Contains(body, "Chrome on Windows") || !strings.Contains(body, other.ip) || strings.Contains(body, "script") {
		t.Errorf("body %s", body)
	}
}

func TestClientIP(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.TrustedProxies = []string{"10.0.0.0/8", "::1"} })
	for _, x := range []struct{ remote, forwarded, want string }{
		{"203.0.113.9:1", "1.2.3.4", "203.0.113.9"}, // not a proxy: the header is a lie
		{"10.0.0.1:1", "", "10.0.0.1"},
		{"10.0.0.1:1", "203.0.113.9", "203.0.113.9"},
		{"10.0.0.1:1", "1.1.1.1, 203.0.113.9", "203.0.113.9"}, // the client put 1.1.1.1 there
		{"10.0.0.1:1", "1.1.1.1, 203.0.113.9, 10.0.0.2", "203.0.113.9"},
		{"10.0.0.1:1", "203.0.113.9, nonsense", "10.0.0.1"},
		{"[::1]:1", "2001:db8::1", "2001:db8::1"},
		{"[::ffff:10.0.0.1]:1", "::ffff:203.0.113.9", "203.0.113.9"},
	} {
		r := newRequest(x.remote, x.forwarded)
		if got := e.s.ClientIP(r); got != x.want {
			t.Errorf("%v: got %s", x, got)
		}
	}
}

func TestUnlimited(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.UnlimitedEmails = []string{" Boss@Example.com "} })
	_, boss, bossOrg := e.user("boss@example.com")
	_, _, adaOrg := e.user("ada@example.com")
	e.join(adaOrg, boss, core.RoleAdmin) // being a member is not enough
	for org, want := range map[string]bool{bossOrg: true, adaOrg: false} {
		if got, err := e.s.Unlimited(t.Context(), org); err != nil || got != want {
			t.Errorf("%s: %v %v", org, got, err)
		}
	}
	if list, err := e.s.OrgEmails(t.Context(), adaOrg); err != nil || strings.Join(list, " ") != "ada@example.com boss@example.com" {
		t.Errorf("%v %v", list, err)
	}
}
