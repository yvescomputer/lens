package identity

import (
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

// team makes an org with one person per role.
func (e *env) team() (org string, ids map[string]string, by map[string]*client) {
	e.Helper()
	ids, by = map[string]string{}, map[string]*client{}
	for _, role := range []string{core.RoleOwner, core.RoleAdmin, core.RoleMember} {
		c, id, own := e.user(role + "@example.com")
		if role == core.RoleOwner {
			org = own
		} else {
			e.join(org, id, role)
		}
		c.org = org
		ids[role], by[role] = id, c
	}
	return org, ids, by
}

func TestRoles(t *testing.T) {
	e := newEnv(t)
	org, ids, by := e.team()
	owner, admin, member := by["owner"], by["admin"], by["member"]
	outsider, outsiderID, _ := e.user("eve@example.com")

	if n := len(member.do("GET", "/v1/members", nil).is(200).items()); n != 3 {
		t.Errorf("%d members", n)
	}
	outsider.org = org
	outsider.do("GET", "/v1/members", nil).fails(403, "forbidden")
	outsider.do("GET", "/v1/me", nil).fails(403, "forbidden")
	outsider.org = ""
	outsider.do("PATCH", "/v1/members/"+ids["member"], obj{"role": "owner"}).fails(404, "not_found")
	outsider.do("DELETE", "/v1/members/"+ids["owner"], nil).fails(404, "not_found")
	outsider.do("PATCH", "/v1/orgs/"+org, obj{"name": "Mine"}).fails(403, "forbidden")

	for _, c := range []*client{member} {
		c.do("PATCH", "/v1/members/"+ids["member"], obj{"role": "owner"}).fails(403, "forbidden")
		c.do("DELETE", "/v1/members/"+ids["admin"], nil).fails(403, "forbidden")
		c.do("GET", "/v1/invites", nil).fails(403, "forbidden")
		c.do("POST", "/v1/invites", obj{"email": "x@example.com", "role": "member"}).fails(403, "forbidden")
		c.do("GET", "/v1/audit", nil).fails(403, "forbidden")
		c.do("PATCH", "/v1/orgs/"+org, obj{"name": "Mine"}).fails(403, "forbidden")
	}
	// Admins manage people, but not owners, and cannot make themselves one.
	admin.do("PATCH", "/v1/members/"+ids["admin"], obj{"role": "owner"}).fails(403, "forbidden")
	admin.do("PATCH", "/v1/members/"+ids["owner"], obj{"role": "member"}).fails(403, "forbidden")
	admin.do("DELETE", "/v1/members/"+ids["owner"], nil).fails(403, "forbidden")
	admin.do("POST", "/v1/invites", obj{"email": "x@example.com", "role": "owner"}).fails(403, "forbidden")
	admin.do("PATCH", "/v1/members/"+ids["member"], obj{"role": "admin"}).is(200)
	admin.do("PATCH", "/v1/members/"+ids["member"], obj{"role": "member"}).is(200)
	admin.do("PATCH", "/v1/members/"+outsiderID, obj{"role": "member"}).fails(404, "not_found")
	admin.do("PATCH", "/v1/members/"+ids["member"], obj{"role": "root"}).fails(400, "invalid_role")
	admin.do("PATCH", "/v1/orgs/"+org, obj{"name": "Analytical Engines"}).is(200)

	// The last owner cannot leave or step down.
	owner.do("DELETE", "/v1/members/"+ids["owner"], nil).fails(409, "last_owner")
	owner.do("PATCH", "/v1/members/"+ids["owner"], obj{"role": "admin"}).fails(409, "last_owner")
	owner.do("PATCH", "/v1/members/"+ids["admin"], obj{"role": "owner"}).is(200)
	owner.do("DELETE", "/v1/members/"+ids["owner"], nil).is(204)
	owner.do("GET", "/v1/members", nil).fails(403, "forbidden")
	owner.org = ""
	if orgs := owner.do("GET", "/v1/me", nil).is(200).json()["orgs"].([]any); len(orgs) != 1 {
		t.Errorf("someone who left has no org to work in: %v", orgs)
	}
	member.do("DELETE", "/v1/members/"+ids["member"], nil).is(204) // anybody may leave
	for _, want := range []string{"member.role_change", "member.remove", "org.rename"} {
		if !strings.Contains(admin.actions(), want) {
			t.Errorf("no %s in the audit log", want)
		}
	}
}

func TestTwoOwnersCannotBothLeave(t *testing.T) {
	e := newEnv(t)
	for range 10 {
		org, ids, by := func() (string, map[string]string, map[string]*client) {
			a, aID, org := e.user("a" + freshIP() + "@example.com")
			b, bID, _ := e.user("b" + freshIP() + "@example.com")
			e.join(org, bID, core.RoleOwner)
			a.org, b.org = org, org
			return org, map[string]string{"a": aID, "b": bID}, map[string]*client{"a": a, "b": b}
		}()
		var wg sync.WaitGroup
		for k, c := range by {
			wg.Go(func() { c.do("DELETE", "/v1/members/"+ids[k], nil) })
		}
		wg.Wait()
		if n := e.count(`SELECT count(*) FROM members WHERE org_id=? AND role='owner'`, org); n != 1 {
			t.Fatalf("%d owners left", n)
		}
	}
}

func TestInvites(t *testing.T) {
	e := newEnv(t)
	org, ids, by := e.team()
	admin := by["admin"]
	guest, _, _ := e.user("guest@example.com")
	eve, _, _ := e.user("eve@example.com")
	invite := func(c *client, role string) string {
		t.Helper()
		c.do("POST", "/v1/invites", obj{"email": "guest@example.com", "role": role}).is(201)
		u, err := url.Parse(e.mail("guest@example.com", "You are invited").URL)
		if err != nil || u.Path != "/invite" {
			t.Fatalf("%v %v", u, err)
		}
		return u.Query().Get("token")
	}
	admin.do("POST", "/v1/invites", obj{"email": "member@example.com", "role": "admin"}).fails(409, "already_member")
	old, token := invite(admin, "member"), invite(admin, "admin")
	if strings.Contains(admin.do("GET", "/v1/invites", nil).is(200).body, token) {
		t.Error("the list shows the token")
	}
	guest.do("POST", "/v1/invites/accept", obj{"token": old}).fails(400, "invalid_token") // replaced
	eve.do("POST", "/v1/invites/accept", obj{"token": token}).fails(403, "wrong_account") // forwarded
	guest.do("POST", "/v1/invites/accept", obj{"token": token}).is(200)
	guest.do("POST", "/v1/invites/accept", obj{"token": token}).fails(400, "invalid_token")
	guest.org = org
	guest.do("GET", "/v1/audit", nil).is(200)
	guest.do("DELETE", "/v1/members/"+guest.do("GET", "/v1/me", nil).json()["user"].(obj)["id"].(string), nil).is(204)

	// An invite is worth nothing once its sender lost the right to send it.
	token = invite(admin, "admin")
	by["owner"].do("PATCH", "/v1/members/"+ids["admin"], obj{"role": "member"}).is(200)
	guest.org = ""
	guest.do("POST", "/v1/invites/accept", obj{"token": token}).fails(400, "invalid_token")

	token = invite(by["owner"], "member")
	id := by["owner"].do("GET", "/v1/invites", nil).items()[0]["id"].(string)
	eve.do("DELETE", "/v1/invites/"+id, nil).fails(404, "not_found")
	by["owner"].do("DELETE", "/v1/invites/"+id, nil).is(204)
	guest.do("POST", "/v1/invites/accept", obj{"token": token}).fails(400, "invalid_token")
	token = invite(by["owner"], "member")
	e.pass(inviteLifetime + time.Second)
	guest.do("POST", "/v1/invites/accept", obj{"token": token}).fails(400, "invalid_token")
}

func (e *env) principal(token, org string) (*core.Principal, error) {
	r := newRequest("203.0.113.7:1", "")
	r.Header.Set("Authorization", "Bearer "+token)
	if org != "" {
		r.Header.Set("X-Lens-Org", org)
	}
	return e.s.Authenticate(r)
}

func TestAPITokens(t *testing.T) {
	e := newEnv(t)
	org, ids, by := e.team()
	owner, admin, member := by["owner"], by["admin"], by["member"]

	r := admin.do("POST", "/v1/tokens", obj{"name": "ci", "scopes": []string{"manage", "ingest"}, "datasets": []string{"web", "web", "api"}, "expires_in_days": 7}).is(201)
	token, id := r.str("token"), r.str("id")
	if !strings.HasPrefix(token, "lens_") || len(token) != 48 || !strings.HasPrefix(token, r.str("prefix")) || r.str("created_by") != "admin@example.com" {
		t.Fatalf("%s", r.body)
	}
	if m := e.mail("admin@example.com", "New Lens API token"); strings.Contains(strings.Join(m.Body, " "), token) {
		t.Error("the mail contains the token")
	}
	p, err := e.principal(token, org)
	if err != nil || p.Kind != "token" || p.OrgID != org || p.Name != "ci" || strings.Join(p.Scopes, " ") != "ingest manage" || strings.Join(p.Datasets, " ") != "api web" {
		t.Fatalf("%+v %v", p, err)
	}
	list := owner.do("GET", "/v1/tokens", nil).is(200)
	if strings.Contains(list.body, token) || list.items()[0]["last_used_at"] == nil {
		t.Errorf("list: %s", list.body)
	}
	if len(member.do("GET", "/v1/tokens", nil).is(200).items()) != 0 {
		t.Error("members see tokens of others")
	}
	if e.count(`SELECT count(*) FROM api_tokens WHERE hash=?`, []byte(token)) != 0 || e.count(`SELECT count(*) FROM audit WHERE meta LIKE ?`, "%"+token+"%") != 0 {
		t.Error("the token is stored in the clear")
	}

	// No token opens account routes, whatever its scopes.
	api := e.app()
	api.token = token
	for _, path := range []string{"/v1/me", "/v1/tokens", "/v1/members", "/v1/audit", "/v1/invites", "/v1/me/sessions", "/v1/oauth/grants"} {
		api.do("GET", path, nil).fails(403, "session_required")
	}
	api.do("POST", "/v1/tokens", obj{"name": "more", "scopes": []string{"query"}}).fails(403, "session_required")

	for _, bad := range []obj{
		{"name": "", "scopes": []string{"query"}}, {"name": "x"}, {"name": "x", "scopes": []string{"admin"}},
		{"name": "x", "scopes": []string{"query"}, "datasets": []string{"../x"}}, {"name": "x", "scopes": []string{"query"}, "expires_in_days": 0},
	} {
		owner.do("POST", "/v1/tokens", bad).is(400)
	}
	member.do("POST", "/v1/tokens", obj{"name": "x", "scopes": []string{"manage"}}).fails(403, "forbidden")
	member.do("DELETE", "/v1/tokens/"+id, nil).fails(404, "not_found")
	if _, err := e.principal(token, "org_other"); err == nil {
		t.Error("the token acts for another org")
	}

	// The token follows its creator down and out.
	owner.do("PATCH", "/v1/members/"+ids["admin"], obj{"role": "member"}).is(200)
	if p, err := e.principal(token, ""); err != nil || p.Has(core.ScopeManage) || !p.Has(core.ScopeIngest) {
		t.Errorf("after a demotion: %+v %v", p, err)
	}
	owner.do("DELETE", "/v1/members/"+ids["admin"], nil).is(204)
	if _, err := e.principal(token, ""); err == nil {
		t.Error("the token outlived its creator's membership")
	}

	short := owner.do("POST", "/v1/tokens", obj{"name": "short", "scopes": []string{"query"}, "expires_in_days": 1}).is(201)
	gone := owner.do("POST", "/v1/tokens", obj{"name": "gone", "scopes": []string{"query"}}).is(201)
	owner.do("DELETE", "/v1/tokens/"+gone.str("id"), nil).is(204)
	if _, err := e.principal(gone.str("token"), ""); err == nil {
		t.Error("a deleted token works")
	}
	if _, err := e.principal(short.str("token"), ""); err != nil {
		t.Error(err)
	}
	e.pass(24*time.Hour + time.Second)
	if _, err := e.principal(short.str("token"), ""); err == nil {
		t.Error("an expired token works")
	}
}

func TestAuthenticateRefusesNonsense(t *testing.T) {
	e := newEnv(t)
	c, _, _ := e.user("ada@example.com")
	for _, h := range []string{"Basic YTpi", "Bearer", "Bearer ", "Bearer x", "Bearer lens_x", "Bearer lenss_x", "Bearer lenso_x", "lens_x"} {
		b := c.copy()
		b.headers = map[string]string{"Authorization": h}
		// A bad bearer token must not fall back to the cookie.
		b.do("GET", "/v1/me", nil).fails(401, "unauthorized")
	}
	a := e.app()
	a.token = a.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password, "client": "cli"}).str("session_token")
	a.headers = map[string]string{"Authorization": "bearer  " + a.token}
	a.do("GET", "/v1/me", nil).is(200) // the scheme is case-insensitive
}

func TestAuditPaging(t *testing.T) {
	e := newEnv(t)
	c, _, org := e.user("ada@example.com")
	eve, _, _ := e.user("eve@example.com")
	p := &core.Principal{Kind: "token", Name: "ci", OrgID: org}
	for i := range 7 {
		e.pass(time.Second)
		e.s.Audit(t.Context(), p, newRequest("203.0.113.7:1", ""), "dataset.create", "d"+itoa(i), map[string]any{"n": i})
	}
	var got []string
	before := ""
	for {
		items := c.do("GET", "/v1/audit?limit=3&before="+before, nil).is(200).items()
		if len(items) == 0 {
			break
		}
		for _, i := range items {
			got = append(got, i["target"].(string))
			before = i["id"].(string)
		}
	}
	if s := strings.Join(got, " "); !strings.HasPrefix(s, "d6 d5 d4 d3 d2 d1 d0") || len(got) != 9 { // plus account.create and auth.login
		t.Errorf("got %s", s)
	}
	at := e.clock().Add(-3 * time.Second).Format(time.RFC3339)
	if first := c.do("GET", "/v1/audit?before="+url.QueryEscape(at), nil).is(200).items()[0]; first["target"] != "d2" || first["actor"] != "ci" || first["ip"] != "203.0.113.7" {
		t.Errorf("%v", first)
	}
	if strings.Contains(eve.do("GET", "/v1/audit", nil).is(200).body, "dataset.create") {
		t.Error("another org sees the entries")
	}
	c.do("GET", "/v1/audit?limit=0", nil).fails(400, "invalid_limit")
	e.pass(auditRetention + time.Hour)
	if err := e.s.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM audit`); n != 0 {
		t.Errorf("%d old entries left", n)
	}
}
