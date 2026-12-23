package identity

import (
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/keys"
)

func (e *env) challenge(c *client) string {
	e.Helper()
	r := c.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200)
	if r.str("status") != "2fa_required" || strings.Contains(r.body, "user") {
		e.Fatalf("answer before the second factor: %s", r.body)
	}
	return r.str("challenge")
}

func TestTwoFactor(t *testing.T) {
	e := newEnv(t)
	c, userID, _ := e.user("ada@example.com")
	c.do("POST", "/v1/me/2fa/enable", obj{"code": "123456"}).fails(409, "2fa_not_set_up")
	c.do("POST", "/v1/me/2fa/setup", obj{"password": password2}).fails(403, "wrong_password")
	r := c.do("POST", "/v1/me/2fa/setup", obj{"password": password}).is(200)
	secret := r.str("secret")
	uri, err := url.Parse(r.str("otpauth_uri"))
	if err != nil || uri.Scheme != "otpauth" || uri.Query().Get("secret") != secret || uri.Path != "/Lens:ada@example.com" {
		t.Fatalf("uri %v %v", uri, err)
	}
	c.do("POST", "/v1/me/2fa/enable", obj{"code": "abcdef"}).fails(400, "invalid_code")
	before := c.cookies[sessionCookie]
	code := e.totp(secret)
	enabled := c.do("POST", "/v1/me/2fa/enable", obj{"code": code}).is(200)
	if n := len(enabled.json()["recovery_codes"].([]any)); n != 10 {
		t.Fatalf("%d recovery codes", n)
	}
	e.mail("ada@example.com", "Two-factor is on")
	if c.cookies[sessionCookie] == before {
		t.Error("the session was not rotated")
	}
	old := e.browser()
	old.cookies[sessionCookie] = before
	old.do("GET", "/v1/me", nil).fails(401, "unauthorized")
	c.do("POST", "/v1/me/2fa/setup", obj{"password": password}).fails(409, "2fa_already_on")

	var sealed []byte
	if err := e.s.db.QueryRow(`SELECT totp_secret FROM users WHERE id=?`, userID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	raw, _ := totpEncoding.DecodeString(secret)
	if strings.Contains(string(sealed), string(raw)) {
		t.Error("the TOTP secret is stored in the clear")
	}

	// The code that turned it on is burned, and so is every code after its first use.
	b := e.browser()
	b.do("POST", "/v1/auth/login/2fa", obj{"challenge": e.challenge(b), "code": code}).fails(401, "invalid_code")
	e.pass(30 * time.Second)
	code = e.totp(secret)
	ch := e.challenge(b)
	b.do("POST", "/v1/auth/login/2fa", obj{"challenge": ch, "code": code[:3] + " " + code[3:]}).is(200)
	b.do("GET", "/v1/me", nil).is(200)
	b.do("POST", "/v1/auth/login/2fa", obj{"challenge": ch, "code": code}).fails(401, "challenge_expired")
	b.do("POST", "/v1/auth/login/2fa", obj{"challenge": e.challenge(b), "code": code}).fails(401, "invalid_code")

	e.pass(time.Minute)
	b.do("POST", "/v1/me/2fa/disable", obj{"password": password, "code": ""}).fails(403, "2fa_required")
	b.do("POST", "/v1/me/2fa/disable", obj{"password": password, "code": "000000"}).fails(403, "invalid_code")
	b.do("POST", "/v1/me/2fa/disable", obj{"password": password2, "code": e.totp(secret)}).fails(403, "wrong_password")
	b.do("POST", "/v1/me/2fa/disable", obj{"password": password, "code": e.totp(secret)}).is(200)
	e.mail("ada@example.com", "Two-factor is off")
	if r := e.browser().do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200); r.str("status") != "ok" {
		t.Error("still asks for a code")
	}
}

func TestSecondFactorGuessing(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	secret, _ := c.enable2FA()
	e.mails()
	a := e.browser()
	ch := e.challenge(a)
	for range challengeTries {
		a.do("POST", "/v1/auth/login/2fa", obj{"challenge": ch, "code": "12345"}).fails(401, "invalid_code")
	}
	a.do("POST", "/v1/auth/login/2fa", obj{"challenge": ch, "code": e.totp(secret)}).fails(401, "challenge_expired")
	// A new challenge does not reset the throttle.
	ch = e.challenge(a)
	a.do("POST", "/v1/auth/login/2fa", obj{"challenge": ch, "code": "12345"}).fails(429, "rate_limited")
	e.mail("ada@example.com", "Failed sign-ins")
	e.pass(challengeLifetime + time.Second)
	a.do("POST", "/v1/auth/login/2fa", obj{"challenge": ch, "code": e.totp(secret)}).fails(401, "challenge_expired")
	a.do("POST", "/v1/auth/login/2fa", obj{"challenge": "lensc_x", "code": "1"}).fails(401, "challenge_expired")
}

func TestTOTPReplayInParallel(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	secret, _ := c.enable2FA()
	code := e.totp(secret)
	var clients []*client
	var challenges []string
	for range 5 {
		b := e.browser()
		clients, challenges = append(clients, b), append(challenges, e.challenge(b))
	}
	var wg sync.WaitGroup
	ok := make([]bool, len(clients))
	for i, b := range clients {
		wg.Go(func() {
			ok[i] = b.do("POST", "/v1/auth/login/2fa", obj{"challenge": challenges[i], "code": code}).status == 200
		})
	}
	wg.Wait()
	n := 0
	for _, v := range ok {
		if v {
			n++
		}
	}
	if n != 1 {
		t.Errorf("one code signed in %d times", n)
	}
}

func TestRecoveryCodes(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	secret, codes := c.enable2FA()
	b := e.browser()
	b.do("POST", "/v1/auth/login/2fa", obj{"challenge": e.challenge(b), "code": strings.ToUpper(codes[0])}).is(200)
	if m := e.mail("ada@example.com", "recovery code was used"); !strings.Contains(m.Body[0], "9 are left") {
		t.Errorf("%v", m.Body)
	}
	b.do("POST", "/v1/auth/login/2fa", obj{"challenge": e.challenge(b), "code": codes[0]}).fails(401, "invalid_code")

	r := c.do("POST", "/v1/me/2fa/recovery-codes", obj{"password": password, "code": e.totp(secret)}).is(200)
	fresh := r.json()["recovery_codes"].([]any)[0].(string)
	b.do("POST", "/v1/auth/login/2fa", obj{"challenge": e.challenge(b), "code": codes[1]}).fails(401, "invalid_code")
	b.do("POST", "/v1/auth/login/2fa", obj{"challenge": e.challenge(b), "code": fresh}).is(200)
	if n := e.count(`SELECT count(*) FROM recovery_codes WHERE hash=?`, []byte(fresh)); n != 0 {
		t.Error("recovery codes are stored in the clear")
	}
}

func TestChangePassword(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	other := e.browser()
	other.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200)
	e.mails()
	c.do("POST", "/v1/me/password", obj{"current": password2, "new": password2}).fails(403, "wrong_password")
	c.do("POST", "/v1/me/password", obj{"current": password, "new": password}).fails(400, "weak_password")
	before := c.cookies[sessionCookie]
	c.do("POST", "/v1/me/password", obj{"current": password, "new": password2}).is(200)
	e.mail("ada@example.com", "password was changed")
	if c.cookies[sessionCookie] == before {
		t.Error("the session was not rotated")
	}
	c.do("GET", "/v1/me", nil).is(200)
	other.do("GET", "/v1/me", nil).fails(401, "unauthorized")

	// A stolen session does not allow endless password guesses.
	for range 5 {
		c.do("POST", "/v1/me/password", obj{"current": password, "new": "x"})
	}
	c.do("POST", "/v1/me/password", obj{"current": password2, "new": password}).fails(429, "rate_limited")
}

func TestSessions(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	eve, _, _ := e.user("eve@example.com")
	phone := e.app()
	phone.token = phone.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password, "client": "ios"}).is(200).str("session_token")
	items := c.do("GET", "/v1/me/sessions", nil).is(200).items()
	if len(items) != 2 {
		t.Fatalf("%v", items)
	}
	var id string
	for _, i := range items {
		if (i["client"] == "web") != (i["current"] == true) {
			t.Errorf("wrong current session: %v", i)
		}
		if i["client"] == "ios" {
			id = i["id"].(string)
		}
	}
	eve.do("DELETE", "/v1/me/sessions/"+id, nil).fails(404, "not_found")
	phone.do("GET", "/v1/me", nil).is(200)
	c.do("DELETE", "/v1/me/sessions/"+id, nil).is(204)
	phone.do("GET", "/v1/me", nil).fails(401, "unauthorized")
}

func TestDeleteAccount(t *testing.T) {
	e := newEnv(t)
	ada, adaID, adaOrg := e.user("ada@example.com")
	bob, bobID, bobOrg := e.user("bob@example.com")
	e.join(adaOrg, bobID, core.RoleMember)
	e.join(bobOrg, adaID, core.RoleOwner) // shared: must survive
	key, err := e.s.cfg.Keys.DataKey(t.Context(), adaOrg)
	if err != nil || len(key) != 32 {
		t.Fatal(err)
	}
	var erased []string
	broken := true
	e.erase = func(org string) error {
		erased = append(erased, org)
		if broken {
			return errors.New("disk is busy")
		}
		return nil
	}
	ada.do("DELETE", "/v1/me", obj{"password": password2}).fails(403, "wrong_password")
	ada.do("DELETE", "/v1/me", obj{"password": password}).is(204)
	e.mail("ada@example.com", "account was deleted")
	ada.do("GET", "/v1/me", nil).fails(401, "unauthorized")
	if len(erased) != 1 || erased[0] != adaOrg {
		t.Fatalf("erased %v", erased)
	}
	// The data erasure failed, so it is tried again until it works, then the key goes too.
	if _, err := e.s.cfg.Keys.DataKey(t.Context(), adaOrg); err != nil {
		t.Fatalf("the key went before the data: %v", err)
	}
	broken = false
	if err := e.s.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.cfg.Keys.DataKey(t.Context(), adaOrg); !errors.Is(err, keys.ErrDestroyed) {
		t.Fatalf("key still there: %v", err)
	}
	// A request that was running during the deletion may have written since, so there is a second pass.
	erased = nil
	for range 2 {
		e.pass(eraseAgain)
		if err := e.s.cleanup(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(erased) != 1 || e.count(`SELECT count(*) FROM org_deletions`) != 0 {
		t.Errorf("erased %v again, and the deletion must not stay queued", erased)
	}
	orgs := bob.do("GET", "/v1/me", nil).is(200).json()["orgs"].([]any)
	if len(orgs) != 1 || orgs[0].(obj)["id"] != bobOrg {
		t.Errorf("bob's orgs: %v", orgs)
	}
	if !strings.Contains(bob.actions(), "account.delete") {
		t.Error("the remaining org does not know")
	}
	for _, table := range []string{"sessions", "devices", "members"} {
		if n := e.count(`SELECT count(*) FROM `+table+` WHERE user_id=?`, adaID); n != 0 {
			t.Errorf("%d rows left in %s", n, table)
		}
	}
}

func TestDeletionsWaitForAHandler(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.OnOrgDeleted = nil })
	c, _, _ := e.user("ada@example.com")
	c.do("DELETE", "/v1/me", obj{"password": password}).is(204)
	if err := e.s.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.count(`SELECT count(*) FROM org_deletions`) != 1 {
		t.Error("the deletion was dropped although nobody erased the data")
	}
}
