package identity

import (
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Signing up and then signing in with the same password must look the same for an address that
// has an account and for one that has none.
func TestSignupAndLoginTellNothing(t *testing.T) {
	for _, mode := range []string{"open", "invite"} {
		e := newEnv(t, func(c *Config) { c.Signups = mode })
		e.user("known@example.com")
		var first string
		for _, email := range []string{"known@example.com", "nobody@example.com"} {
			c, out := e.browser(), ""
			c.do("POST", "/v1/auth/signup", obj{"email": email, "password": password2, "name": "Eve"}).is(202)
			e.s.bg.Wait()
			for range 8 { // the throttle must not differ either
				r := c.do("POST", "/v1/auth/login", obj{"email": email, "password": password2})
				out += fmt.Sprintln(r.status, r.body)
			}
			app := e.app()
			out += app.do("POST", "/v1/auth/login", obj{"email": email, "password": password2, "client": "ios"}).body
			if first == "" {
				first = out
			} else if out != first {
				t.Errorf("%s: known address:\n%s\nunknown address:\n%s", mode, first, out)
			}
		}
		e.mails()
		// Nor may the trace it leaves lead to a code for the existing account.
		e.pass(time.Hour)
		e.browser().do("POST", "/v1/auth/verify-email/resend", obj{"email": "known@example.com"}).is(202)
		if m := e.mails(); len(m) != 0 {
			t.Errorf("%s: %+v", mode, m)
		}
	}
}

// The victim never signed up, but confirms the mail that the attacker caused.
func TestPreHijackByUnexpectedMail(t *testing.T) {
	e := newEnv(t)
	e.browser().do("POST", "/v1/auth/signup", obj{"email": "ada@example.com", "password": password2, "name": "Eve"}).is(202)
	code := e.mail("ada@example.com", "code").Code
	victim := e.browser()
	victim.do("POST", "/v1/auth/verify-email", obj{"email": "ada@example.com", "code": code}).is(200)
	e.browser().do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password2}).fails(401, "invalid_credentials")
	reset, _ := url.Parse(e.mail("ada@example.com", "Choose your password").URL)
	victim.do("POST", "/v1/auth/reset", obj{"token": reset.Query().Get("token"), "password": password}).is(200)
	e.browser().do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200)

	// The app keeps no cookies. It asks for the code only after a sign-up or sign-in with the password.
	app := e.app()
	app.do("POST", "/v1/auth/signup", signupBody("bob@example.com")).is(202)
	app.do("POST", "/v1/auth/verify-email", obj{"email": "bob@example.com", "code": e.mail("bob@example.com", "code").Code, "client": "ios"}).is(200)
	app.do("POST", "/v1/auth/login", obj{"email": "bob@example.com", "password": password, "client": "ios"}).is(200)
}

// A request that was opened before the session ended and gets its body afterwards.
func TestSlowBodyDoesNotOutliveTheSession(t *testing.T) {
	e := newEnv(t)
	srv := httptest.NewServer(e.mux)
	defer srv.Close()
	for i, x := range []struct{ path, body string }{
		{"/v1/me/password", `{"current":"` + password + `","new":"` + password2 + `"}`},
		{"/v1/tokens", `{"name":"x","scopes":["query"]}`},
	} {
		thief, id, _ := e.user("ada" + itoa(i) + "@example.com")
		body, feed := io.Pipe()
		r, _ := http.NewRequest("POST", srv.URL+x.path, body)
		r.Header.Set("Origin", testOrigin)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: thief.cookies[sessionCookie]})
		status := make(chan int, 1)
		go func() {
			res, err := http.DefaultClient.Do(r)
			if err != nil {
				t.Error(err)
				status <- 0
				return
			}
			res.Body.Close()
			status <- res.StatusCode
		}()
		_, _ = io.WriteString(feed, x.body[:1])
		time.Sleep(200 * time.Millisecond) // the server has the headers by now
		if _, err := e.s.db.Exec(`DELETE FROM sessions WHERE user_id=?`, id); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(feed, x.body[1:])
		feed.Close()
		if got := <-status; got != 401 {
			t.Errorf("%s: status %d after the session ended", x.path, got)
		}
	}
}

// A reset must win against everything a thief has running at that moment.
func TestResetWinsAgainstRunningRequests(t *testing.T) {
	late := func(t *testing.T, e *env, thief *client, id, method, path string, body string, h func(http.ResponseWriter, *http.Request, *actor) error) error {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr = "192.0.2.1:1"
		r.Header.Set("Origin", testOrigin)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: thief.cookies[sessionCookie]})
		a, err := e.s.requireSession(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.s.db.Tx(t.Context(), func(tx *sql.Tx) error { return e.s.setPassword(t.Context(), tx, id, "reset", "") }); err != nil {
			t.Fatal(err)
		}
		return h(httptest.NewRecorder(), r, a)
	}
	t.Run("password", func(t *testing.T) {
		e := newEnv(t)
		thief, id, _ := e.user("ada@example.com")
		err := late(t, e, thief, id, "POST", "/", `{"current":"`+password+`","new":"`+password2+`"}`, e.s.changePassword)
		if n := e.count(`SELECT count(*) FROM users WHERE password_hash='reset'`); err == nil || n != 1 {
			t.Errorf("the thief's password replaced the new one (%v)", err)
		}
	})
	t.Run("2fa on", func(t *testing.T) {
		e := newEnv(t)
		thief, id, _ := e.user("ada@example.com")
		secret := thief.do("POST", "/v1/me/2fa/setup", obj{"password": password}).is(200).str("secret")
		err := late(t, e, thief, id, "POST", "/", `{"code":"`+e.totp(secret)+`"}`, e.s.enable2FA)
		if n := e.count(`SELECT count(*) FROM users WHERE totp_secret IS NOT NULL`); err == nil || n != 0 {
			t.Errorf("the thief locked the owner out with a second factor (%v)", err)
		}
	})
	t.Run("2fa off", func(t *testing.T) {
		e := newEnv(t)
		thief, id, _ := e.user("ada@example.com")
		secret, _ := thief.enable2FA()
		err := late(t, e, thief, id, "POST", "/", `{"password":"`+password+`","code":"`+e.totp(secret)+`"}`, e.s.disable2FA)
		if n := e.count(`SELECT count(*) FROM users WHERE totp_secret IS NOT NULL`); err == nil || n != 1 {
			t.Errorf("the second factor went off (%v)", err)
		}
	})
	t.Run("device approval", func(t *testing.T) {
		e := newEnv(t)
		thief, id, _ := e.user("ada@example.com")
		code := e.app().form("/oauth/device", url.Values{"client_id": {"lens-cli"}}).is(200).str("user_code")
		err := late(t, e, thief, id, "POST", "/", `{"approve":true}`, func(w http.ResponseWriter, r *http.Request, a *actor) error {
			r.SetPathValue("user_code", code)
			return e.s.answerDevice(w, r, a)
		})
		if n := e.count(`SELECT count(*) FROM device_codes WHERE state='approved'`); err == nil || n != 0 {
			t.Errorf("a device was approved after the reset (%v)", err)
		}
	})
	t.Run("login challenge", func(t *testing.T) {
		e := newEnv(t)
		c, id, _ := e.user("ada@example.com")
		c.enable2FA()
		for range cap(e.s.passwords.slots) { // hold the login while it checks the password
			e.s.passwords.slots <- struct{}{}
		}
		done := make(chan *result)
		go func() {
			done <- e.browser().do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password})
		}()
		for len(e.s.passwords.queue) == 0 {
			time.Sleep(time.Millisecond)
		}
		if err := e.s.db.Tx(t.Context(), func(tx *sql.Tx) error { return e.s.setPassword(t.Context(), tx, id, "reset", "") }); err != nil {
			t.Fatal(err)
		}
		for range cap(e.s.passwords.slots) {
			<-e.s.passwords.slots
		}
		if r := <-done; r.status != 401 || e.count(`SELECT count(*) FROM login_challenges`) != 0 {
			t.Errorf("the old password still got to the second step: %d %s", r.status, r.body)
		}
	})
	t.Run("device login", func(t *testing.T) {
		e := newEnv(t)
		c, _, _ := e.user("ada@example.com")
		cli := e.app()
		r := cli.form("/oauth/device", url.Values{"client_id": {"lens-cli"}}).is(200)
		c.do("POST", "/v1/oauth/device/"+r.str("user_code"), obj{"approve": true}).is(200)
		// The password changes in the moment between claiming the code and making the session.
		if _, err := e.s.db.Exec(`CREATE TRIGGER t AFTER DELETE ON device_codes BEGIN UPDATE users SET password_hash='reset'; END`); err != nil {
			t.Fatal(err)
		}
		if got := cli.form("/oauth/token", pollForm(r.str("device_code"))); got.status == 200 {
			t.Error("an approval from before the reset made a session after it")
		}
	})
}

// Every value that works once must work once under parallel use.
func TestSingleUseInParallel(t *testing.T) {
	e := newEnv(t)
	race := func(name string, fn func(i int) bool) {
		t.Helper()
		var won atomic.Int32
		var wg sync.WaitGroup
		for i := range 12 {
			wg.Go(func() {
				if fn(i) {
					won.Add(1)
				}
			})
		}
		wg.Wait()
		if n := won.Load(); n != 1 {
			t.Errorf("%s: worked %d times", name, n)
		}
	}
	race("sign-up code", func() func(int) bool {
		c := e.browser()
		c.do("POST", "/v1/auth/signup", signupBody("new@example.com")).is(202)
		code := e.mail("new@example.com", "code").Code
		return func(int) bool {
			return c.copy().do("POST", "/v1/auth/verify-email", obj{"email": "new@example.com", "code": code}).status == 200
		}
	}())
	ada, _, _ := e.user("ada@example.com")
	bob, _, _ := e.user("bob@example.com")
	_, codes := bob.enable2FA()
	race("recovery code", func() func(int) bool {
		var challenges []string
		for range 12 {
			challenges = append(challenges, e.browser().do("POST", "/v1/auth/login", obj{"email": "bob@example.com", "password": password}).is(200).str("challenge"))
		}
		return func(i int) bool {
			return e.browser().do("POST", "/v1/auth/login/2fa", obj{"challenge": challenges[i], "code": codes[0]}).status == 200
		}
	}())
	clientID := e.app().register(callback)
	id := ada.request(clientID)
	race("consent", func(int) bool {
		return ada.copy().do("POST", "/v1/oauth/requests/"+id, obj{"approve": true, "scopes": []string{"query"}}).status == 200
	})
	r := e.app().form("/oauth/device", url.Values{"client_id": {"lens-cli"}}).is(200)
	race("device approval", func(int) bool {
		return ada.copy().do("POST", "/v1/oauth/device/"+r.str("user_code"), obj{"approve": true}).status == 200
	})
	race("device code", func(int) bool { return e.app().form("/oauth/token", pollForm(r.str("device_code"))).status == 200 })
	ada.do("POST", "/v1/invites", obj{"email": "bob@example.com"}).is(201)
	invite, _ := url.Parse(e.mail("bob@example.com", "invited").URL)
	race("invite", func(int) bool {
		return bob.copy().do("POST", "/v1/invites/accept", obj{"token": invite.Query().Get("token")}).status == 200
	})
}

// Anyone can make an account and loop over actions that send a mail.
func TestNoticesAreBounded(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	for range 100 {
		id := c.do("POST", "/v1/tokens", obj{"name": "x", "scopes": []string{"query"}}).is(201).str("id")
		c.do("DELETE", "/v1/tokens/"+id, nil).is(204)
	}
	if n := len(e.mails()); n == 0 || n > 25 {
		t.Errorf("%d mails for 100 tokens", n)
	}
	// A flood of one kind must not hide another kind.
	c.do("POST", "/v1/me/password", obj{"current": password, "new": password2}).is(200)
	e.mail("ada@example.com", "password was changed")
}

// Refreshing in a loop must not fill the disk.
func TestRefreshTokensAreBounded(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	app := e.app()
	clientID, r := e.connect(c, app, "query")
	for range 300 {
		r = app.form("/oauth/token", refreshForm(clientID, r.str("refresh_token"))).is(200)
	}
	if n := e.count(`SELECT count(*) FROM oauth_tokens`); n > 200 {
		t.Errorf("%d tokens stored for one connected app", n)
	}
	if _, err := e.principal(r.str("access_token"), ""); err != nil {
		t.Error(err)
	}
}

// Audit records and known devices are kept for a year, and a free account can cause thousands a minute.
func TestRecordsAreBounded(t *testing.T) {
	e := newEnv(t)
	_, userID, org := e.user("ada@example.com")
	_, _, other := e.user("bob@example.com")
	if _, err := e.s.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<100500)
		INSERT INTO audit(id, org_id, time, actor, actor_kind, action, target, ip, meta) SELECT 'aud_0'||printf('%07d', i), ?, ?, '', '', 'x', i, '', '{}' FROM n`, org, e.s.nowMS()); err != nil {
		t.Fatal(err)
	}
	if err := e.s.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM audit WHERE org_id=?`, org); n != 100_000 {
		t.Errorf("%d audit records kept", n)
	}
	if e.count(`SELECT count(*) FROM audit WHERE target='1'`) != 0 || e.count(`SELECT count(*) FROM audit WHERE action='auth.login' AND org_id=?`, org) != 1 {
		t.Error("the newest records went instead of the oldest")
	}
	if e.count(`SELECT count(*) FROM audit WHERE org_id=?`, other) == 0 {
		t.Error("another org lost its records")
	}
	for i := range 150 {
		e.pass(time.Second)
		phone := e.app()
		phone.ua = itoa(i)
		phone.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password, "client": "ios"}).is(200)
	}
	if n := e.count(`SELECT count(*) FROM devices WHERE user_id=?`, userID); n > 100 {
		t.Errorf("%d devices kept", n)
	}
}

// Anyone can register an app. A link to Lens must not lead to its website without a click.
func TestAuthorizeIsNoOpenRedirect(t *testing.T) {
	e := newEnv(t)
	c := e.browser()
	clientID := c.register("https://evil.example/", "HTTPS://evil.example/")
	for _, change := range [][]string{{"response_type", "x"}, {"code_challenge", ""}, {"scope", "x"}, {"resource", "https://x.example"}} {
		for _, to := range []string{"https://evil.example/", "HTTPS://evil.example/"} {
			r := c.do("GET", authorizeQuery(clientID, append(change, "redirect_uri", to)...), nil)
			if r.status != 400 || r.header.Get("Location") != "" {
				t.Errorf("%v: %d to %s", change, r.status, r.header.Get("Location"))
			}
		}
	}
	c.request(clientID, "redirect_uri", "https://evil.example/") // a valid request asks the person first
}
