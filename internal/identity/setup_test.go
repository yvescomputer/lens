package identity

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

func envFile(body string) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(body) {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok && !strings.HasPrefix(k, "#") {
			out[k] = v
		}
	}
	return out
}

func TestSetup(t *testing.T) {
	e := newEnv(t)
	ada, _, _ := e.user("ada@example.com")
	made := ada.do("POST", "/v1/setups", obj{"manage": true}).is(201)
	link := made.str("url")
	path := strings.TrimPrefix(link, testOrigin)
	code := strings.TrimPrefix(path, "/setup/")
	if !strings.Contains(made.str("prompt"), link) || made.json()["claimed_at"] != nil {
		t.Errorf("%s", made.body)
	}

	// Reading the instructions, twice, uses nothing up.
	agent := e.app()
	for range 2 {
		guide := agent.do("GET", path, nil).is(200)
		if left := regexp.MustCompile(`{{.*?}}`).FindString(guide.body); left != "" {
			t.Errorf("%s is not filled in", left)
		}
		if !strings.Contains(guide.body, code) || !strings.Contains(guide.body, "/v1/dashboards") || !strings.HasPrefix(guide.header.Get("Content-Type"), "text/markdown") || guide.header.Get("X-Robots-Tag") != "noindex" {
			t.Errorf("%v\n%s", guide.header, guide.body)
		}
	}

	agent.do("POST", "/v1/setups/claim", obj{"code": code, "app": "../..", "agent": "Claude Code"}).fails(400, "invalid_app")
	agent.do("POST", "/v1/setups/claim", obj{"code": "lenst_wrong", "app": "shop", "agent": "Claude Code"}).fails(410, "setup_gone")
	got := envFile(agent.do("POST", "/v1/setups/claim", obj{"code": code, "app": "My Shop!", "agent": "Claude Code"}).is(200).body)
	if got["LENS_DATASET"] != "my-shop" || got["LENS_URL"] != testOrigin {
		t.Errorf("%v", got)
	}
	agent.do("POST", "/v1/setups/claim", obj{"code": code, "app": "shop", "agent": "Claude Code"}).fails(410, "setup_gone")
	agent.do("GET", path, nil).is(404)

	// The tokens can do what the person was told and nothing else.
	app := e.app()
	app.token = got["LENS_TOKEN"]
	agent.token = got["LENS_AGENT_TOKEN"]
	agent.do("GET", "/v1/me", nil).fails(403, "session_required")
	for _, c := range []struct {
		who    *client
		scopes string
	}{{app, "ingest"}, {agent, "query manage"}} {
		p, err := e.s.Authenticate(bearerRequest(c.who.token))
		if err != nil || strings.Join(p.Scopes, " ") != c.scopes {
			t.Errorf("%+v %v", p, err)
		}
	}

	app.do("POST", "/v1/setups/steps", obj{"step": "look", "note": "x"}).fails(403, "forbidden")
	agent.do("POST", "/v1/setups/steps", obj{"step": "party"}).fails(400, "invalid_step")
	agent.do("POST", "/v1/setups/steps", obj{"step": "look", "note": "Next.js\n\x1b[31m " + strings.Repeat("x", 500)}).is(200)
	agent.do("POST", "/v1/setups/steps", obj{"step": "done", "questions": []obj{{"ask": "", "query": "x"}}}).fails(400, "invalid_question")
	agent.do("POST", "/v1/setups/steps", obj{"step": "done", "questions": []obj{{"ask": "Slowest routes?", "query": "['my-shop'] | count"}}}).is(200)
	list := ada.do("GET", "/v1/setups", nil).is(200).items()
	steps := list[0]["steps"].([]any)
	if note := steps[0].(obj)["note"].(string); len(steps) != 2 || !strings.HasPrefix(note, "Next.js [31m xxx") || len([]rune(note)) != maxSetupNote {
		t.Errorf("%v", steps)
	}
	if list[0]["agent"] != "Claude Code" || list[0]["app"] != "my-shop" || len(list[0]["questions"].([]any)) != 1 || list[0]["url"] != nil {
		t.Errorf("%v", list[0])
	}
	if n := e.count(`SELECT count(*) FROM audit WHERE action='setup.claim'`); n != 1 {
		t.Errorf("%d records", n)
	}

	// Another person sees nothing of it, and ending it takes both tokens back.
	bob, _, _ := e.user("bob@example.com")
	if len(bob.do("GET", "/v1/setups", nil).is(200).items()) != 0 {
		t.Error("a setup leaked")
	}
	id := made.str("id")
	bob.do("DELETE", "/v1/setups/"+id, nil).fails(404, "not_found")
	e.pass(3 * time.Hour)
	agent.do("POST", "/v1/setups/steps", obj{"step": "look"}).fails(401, "unauthorized")
	ada.do("DELETE", "/v1/setups/"+id, nil).is(204)
	if _, err := e.s.Authenticate(bearerRequest(app.token)); err == nil {
		t.Error("the token still works")
	}
}

func TestSetupLinkEnds(t *testing.T) {
	e := newEnv(t)
	ada, _, orgID := e.user("ada@example.com")
	path := func(r *result) string { return strings.TrimPrefix(r.str("url"), testOrigin) }
	first := ada.do("POST", "/v1/setups", obj{}).is(201)
	e.pass(time.Second)
	kept := ada.do("POST", "/v1/setups", obj{}).is(201)
	e.pass(time.Second)
	ada.do("POST", "/v1/setups", obj{}).is(201)
	ada.do("GET", path(first), nil).is(200)
	e.pass(time.Second)
	second := ada.do("POST", "/v1/setups", obj{}).is(201)
	ada.do("GET", path(first), nil).is(404)
	ada.do("GET", path(kept), nil).is(200)
	guide := ada.do("GET", path(second), nil).is(200)
	if strings.Contains(guide.body, "/v1/monitors") || strings.Contains(guide.body, "`watch`") {
		t.Error("the agent may not create monitors")
	}
	e.pass(setupLife)
	ada.do("GET", path(second), nil).is(404)
	e.app().do("POST", "/v1/setups/claim", obj{"code": strings.TrimPrefix(path(second), "/setup/"), "app": "shop", "agent": "Codex"}).fails(410, "setup_gone")
	if err := e.s.cleanSetups(t.Context()); err != nil || e.count(`SELECT count(*) FROM setups`) != 0 {
		t.Error("old links stay", err)
	}

	// A member cannot give out more than their role has.
	member, userID, _ := e.user("mia@example.com")
	e.join(orgID, userID, "member")
	member.org = orgID
	member.do("POST", "/v1/setups", obj{"manage": true}).fails(403, "forbidden")
	member.do("POST", "/v1/setups", obj{}).is(201)
}

func bearerRequest(token string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}
