package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The guide for agents is made of shell commands. This runs them, in order, in a real repository
// against a real server, with only the example names replaced.
func TestSetupGuideWorks(t *testing.T) {
	for _, tool := range []string{"sh", "curl", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	var handler http.Handler
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(web.Close)
	t.Setenv("LENS_ORIGIN", web.URL)
	s := testServer(t)
	handler = s.handler
	const email, password = "ada@example.com", "plum orbit candle wharf"
	if err := func() error {
		_, _, err := s.users.CreateVerifiedUser(t.Context(), email, "Ada", password)
		return err
	}(); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, token, body string) map[string]any {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), method, web.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil || res.StatusCode >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, b)
		}
		return out
	}
	session := call("POST", "/v1/auth/login", "", `{"email":"`+email+`","password":"`+password+`","client":"cli"}`)["session_token"].(string)
	link := call("POST", "/v1/setups", session, `{"manage":true}`)["url"].(string)
	res, err := http.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	guide, _ := io.ReadAll(res.Body)
	res.Body.Close()

	repo := t.TempDir()
	sh := func(script string) string {
		t.Helper()
		c := exec.CommandContext(t.Context(), "sh", "-e", "-c", script)
		c.Dir = repo
		c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%s\n%s\n%v", script, out, err)
		}
		if strings.Contains(string(out), "lens_") {
			t.Fatalf("a token was printed:\n%s\n%s", script, out)
		}
		return string(out)
	}
	sh("git init -q .")
	blocks := regexp.MustCompile("(?s)```sh\n(.*?)```").FindAllStringSubmatch(string(guide), -1)
	if len(blocks) != 6 {
		t.Fatalf("%d blocks of commands", len(blocks))
	}
	for i, b := range blocks {
		out := sh(b[1])
		switch i {
		case 0:
			if info, err := os.Stat(filepath.Join(repo, ".lens.env")); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("%v %v", info, err)
			}
			if status := sh("git status --porcelain"); status != "" {
				t.Errorf("git sees the tokens: %s", status)
			}
			// Stands in for the app.
			sh(`. ./.lens.env && curl -fsS "$LENS_URL/v1/ingest/$LENS_DATASET" -H "Authorization: Bearer $LENS_TOKEN" -d '{"message":"request finished","route":"/pay","duration_ms":12}'`)
		case 2:
			if !strings.Contains(out, "request finished") {
				t.Errorf("the event is not in %s", out)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(repo, ".lens.env")); err == nil {
		t.Error("the tokens are still on disk")
	}
	setup := call("GET", "/v1/setups", session, "")["items"].([]any)[0].(map[string]any)
	if len(setup["steps"].([]any)) != 2 || len(setup["questions"].([]any)) != 1 {
		t.Errorf("%v", setup)
	}
	for _, path := range []string{"/v1/monitors", "/v1/dashboards"} {
		if len(call("GET", path, session, "")["items"].([]any)) != 1 {
			t.Errorf("nothing in %s", path)
		}
	}
	for _, q := range setup["questions"].([]any) {
		b, _ := json.Marshal(map[string]any{"query": q.(map[string]any)["query"]})
		call("POST", "/v1/query", session, string(b))
	}
}
