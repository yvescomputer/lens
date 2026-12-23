package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fixture struct {
	t        *testing.T
	srv      *httptest.Server
	mux      *http.ServeMux
	app      *app
	out, err syncBuffer
	env      map[string]string
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func setup(t *testing.T) *fixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	f := &fixture{t: t, mux: http.NewServeMux()}
	f.srv = httptest.NewServer(f.mux)
	t.Cleanup(f.srv.Close)
	f.env = map[string]string{"LENS_URL": f.srv.URL, "LENS_TOKEN": "lens_test"}
	f.app = &app{in: strings.NewReader(""), out: &f.out, err: &f.err, width: 100, getenv: func(k string) string { return f.env[k] }}
	bw, rb, dg, pu := batchWait, retryBase, drainGrace, pollUnit
	batchWait, retryBase, drainGrace, pollUnit = 20*time.Millisecond, time.Millisecond, 200*time.Millisecond, time.Millisecond
	t.Cleanup(func() { batchWait, retryBase, drainGrace, pollUnit = bw, rb, dg, pu })
	return f
}

func (f *fixture) run(want int, args ...string) {
	f.t.Helper()
	if got := f.app.run(f.t.Context(), args); got != want {
		f.t.Fatalf("lens %s: exit %d, want %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), got, want, f.out.String(), f.err.String())
	}
}

func (f *fixture) contains(got string, want ...string) {
	f.t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			f.t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); io.WriteString(w, body) }
}

func TestExitCodes(t *testing.T) {
	f := setup(t)
	status := 200
	f.mux.HandleFunc("GET /v1/datasets", func(w http.ResponseWriter, _ *http.Request) {
		reply(status, `{"error":{"code":"x","message":"nope","hint":"try y"}}`)(w, nil)
	})
	for s, want := range map[int]int{401: 3, 403: 3, 404: 4, 400: 4, 409: 4, 429: 5, 507: 5, 500: 1} {
		status = s
		f.run(want, "datasets")
	}
	f.contains(f.err.String(), `{"error":{"code":"x","message":"nope","hint":"try y"}}`)
	f.mux.HandleFunc("POST /v1/datasets", reply(403, `{"error":{"code":"dataset_limit","message":"20 datasets"}}`))
	f.run(5, "datasets", "create", "x")
	f.run(2, "nonsense")
	f.run(2, "query")
	f.run(2, "tail", "web", "--level", "loud")
	f.run(2, "datasets", "--bogus")
	f.run(0, "help")
	f.run(0, "tail", "--help")
	f.run(0, "version")
	f.srv.Close()
	f.run(1, "datasets")
	f.env["LENS_TOKEN"] = ""
	f.run(3, "datasets")
}

const queryAnswer = `{"dataset":"web","start":"2026-01-02T03:00:00Z","end":"2026-01-02T04:00:00Z",
"columns":[{"name":"_time","type":"datetime"},{"name":"message","type":"string"},{"name":"n","type":"long"},{"name":"span_id","type":"string"}],
"rows":[["2026-01-02T03:04:05.678Z","bad \u001b[31mred\nline",9007199254740993,null]],"truncated":true,"stats":{"elapsed_ms":4,"rows_scanned":1,"bytes_scanned":2000,"segments":1}}`

func TestQueryWarnings(t *testing.T) {
	f := setup(t)
	f.mux.HandleFunc("POST /v1/query", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"dataset":"web","columns":[{"name":"a","type":"string"}],"rows":[[null]],"warnings":["No event has the field \u001b[31mhtp"],"stats":{}}`)
	})
	f.run(0, "query", "['web']")
	f.contains(f.out.String(), `"warnings":["No event`)
	f.run(0, "query", "['web']", "--ndjson")
	f.contains(f.err.String(), "warning: No event has the field")
	if strings.Contains(f.err.String(), "\x1b[31m") {
		t.Errorf("escape codes reach the terminal: %q", f.err.String())
	}
}

func TestQuery(t *testing.T) {
	f := setup(t)
	var in map[string]any
	f.mux.HandleFunc("POST /v1/query", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer lens_test" || r.Header.Get("X-Lens-Org") != "org_1" {
			t.Errorf("headers: %v", r.Header)
		}
		json.NewDecoder(r.Body).Decode(&in)
		io.WriteString(w, queryAnswer)
	})
	f.run(0, "query", "['web']", "--since", "15m", "--limit=5", "--org", "org_1")
	if in["query"] != "['web']" || in["start"] != "now-15m" || in["end"] != "now" || in["limit"] != 5.0 {
		t.Errorf("request: %v", in)
	}
	f.contains(f.out.String(), "9007199254740993", `"truncated":true`)

	f.out.b.Reset()
	f.app.in = strings.NewReader("['web'] | take 1")
	f.run(0, "query", "-", "--ndjson", "--org", "org_1")
	if in["query"] != "['web'] | take 1" {
		t.Errorf("stdin query: %v", in)
	}
	if got := f.out.String(); got != `{"_time":"2026-01-02T03:04:05.678Z","message":"bad \u001b[31mred\nline","n":9007199254740993,"span_id":null}`+"\n" {
		t.Errorf("ndjson: %s", got)
	}

	f.out.b.Reset()
	f.app.outTTY = true
	f.run(0, "query", "['web']", "--org", "org_1")
	f.contains(f.out.String(), `bad \x1b[31mred\nline`)
	if strings.Contains(f.out.String(), "span_id") {
		t.Error("empty column was printed")
	}
	if strings.Contains(f.out.String(), "\x1b[31m") {
		t.Error("escape sequence from a log reached the terminal")
	}
	f.contains(f.err.String(), "More rows matched")
}

// The first thing people run. The message has to be readable next to ids and attributes.
func TestWholeEventsShowTheirMessage(t *testing.T) {
	f := setup(t)
	const message = "charge failed for ord_06e3a958: provider timed out"
	f.mux.HandleFunc("POST /v1/query", reply(200, `{"columns":[{"name":"_time","type":"datetime"},{"name":"_id","type":"string"},{"name":"level","type":"string"},{"name":"service","type":"string"},{"name":"message","type":"string"},{"name":"trace_id","type":"string"},{"name":"span_id","type":"string"},{"name":"attrs","type":"dynamic"}],
		"rows":[["2026-01-02T03:04:05.678Z","06ha5vzys1ps40m2hvehfdae1c","error","payments","`+message+`","4ed0a8aec81cfa87da8d6dbd1503ad45","6de3688e32519607",{"duration_ms":3000,"region":"eu-west"}]]}`))
	f.app.outTTY = true
	f.run(0, "query", "['web']")
	f.contains(f.out.String(), "error  payments  "+message)
	f.contains(f.err.String(), "--json has them")
	f.app.json = true
	f.run(0, "query", "['web']", "--json")
	f.contains(f.out.String(), "4ed0a8aec81cfa87da8d6dbd1503ad45")
}

func TestQueryErrorPointsAtTheMistake(t *testing.T) {
	f := setup(t)
	f.mux.HandleFunc("POST /v1/query", reply(400, `{"error":{"code":"syntax","message":"unknown operator wher","hint":"did you mean where?","position":10}}`))
	f.app.outTTY = true
	f.run(4, "query", "['web'] | wher x")
	f.contains(f.err.String(), "  ['web'] | wher x\n            ^\n", "hint:  did you mean where?")
}

func TestTail(t *testing.T) {
	f := setup(t)
	calls := 0
	f.mux.HandleFunc("GET /v1/tail", func(w http.ResponseWriter, r *http.Request) {
		calls++
		if got := r.URL.Query().Get("filter"); got != `level in ("warn", "error", "fatal") and service == "api" and (x > 1)` {
			t.Errorf("filter: %s", got)
		}
		if calls == 2 {
			reply(404, `{"error":{"code":"dataset_not_found","message":"gone"}}`)(w, nil)
			return
		}
		big := strings.Repeat("a", 200<<10)
		fmt.Fprintf(w, ": hi\n\nevent: log\ndata: {\"_id\":\"1\",\"_time\":\"2026-01-02T03:04:05Z\",\"level\":\"error\",\"service\":\"api\",\"message\":\"boom\\u001b]0;x\",\"attrs\":{\"http\":{\"status\":500},\"q\":\"a b\"}}\n\n")
		fmt.Fprintf(w, "event: log\ndata: {\"_id\":\"2\",\"_time\":\"2026-01-02T03:04:05Z\",\"message\":\"%s\"}\n\n", big)
	})
	f.app.outTTY = true
	f.env["NO_COLOR"] = "1"
	f.run(4, "tail", "web", "--level", "warn", "--service", "api", "--where", "x > 1")
	f.contains(f.out.String(), `ERR api boom\x1b]0;x http.status=500 q="a b"`, strings.Repeat("a", 200<<10))
	f.contains(f.err.String(), "connection lost")
}

type sink struct {
	mu     sync.Mutex
	events []map[string]any
	posts  int
}

func (s *sink) handler(t *testing.T, before func(n int, w http.ResponseWriter) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.posts++
		if before != nil && before(s.posts, w) {
			return
		}
		z, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		n := 0
		for d := json.NewDecoder(z); ; n++ {
			var e map[string]any
			if d.Decode(&e) != nil {
				break
			}
			s.events = append(s.events, e)
		}
		fmt.Fprintf(w, `{"ingested":%d,"failed":0,"failures":[]}`, n)
	}
}

func TestIngest(t *testing.T) {
	f := setup(t)
	s := &sink{}
	f.mux.HandleFunc("POST /v1/ingest/web", s.handler(t, func(n int, w http.ResponseWriter) bool {
		if n == 1 {
			w.WriteHeader(503)
		}
		return n == 1
	}))
	f.app.in = strings.NewReader("plain text\r\n\n{\"msg\":\"json\",\"time\":1767323045,\"big\":9007199254740993,\"service\":\"own\"}\nno newline")
	f.run(0, "ingest", "web", "--service", "api", "--field", "env=test", "--tee")
	if len(s.events) != 3 {
		t.Fatalf("events: %v", s.events)
	}
	if e := s.events[0]; e["message"] != "plain text" || e["service"] != "api" || e["env"] != "test" || e["_time"] == nil || len(e["_id"].(string)) < 16 {
		t.Errorf("text line: %v", e)
	}
	if e := s.events[1]; e["service"] != "own" || e["_time"] != nil || e["msg"] != "json" {
		t.Errorf("json line: %v", e)
	}
	f.contains(f.out.String(), "plain text\n{\"msg\"", "no newline\n")
	f.contains(f.err.String(), "3 events sent to web")
}

func TestIngestSplitsBatches(t *testing.T) {
	f := setup(t)
	batchWait = time.Hour
	s := &sink{}
	f.mux.HandleFunc("POST /v1/ingest/web", s.handler(t, nil))
	f.app.in = strings.NewReader(strings.Repeat("x\n", 1201))
	f.run(0, "ingest", "web")
	if len(s.events) != 1201 || s.posts != 3 {
		t.Errorf("%d events in %d posts", len(s.events), s.posts)
	}
	f.contains(f.out.String(), `{"ingested":1201,"failed":0}`)
}

// A refused token must not kill the program that writes into the pipe.
func TestIngestKeepsReadingAfterRefusal(t *testing.T) {
	f := setup(t)
	f.mux.HandleFunc("POST /v1/ingest/web", reply(401, `{"error":{"code":"unauthorized","message":"bad token"}}`))
	r, w := io.Pipe()
	f.app.in = r
	wrote := make(chan error, 1)
	go func() {
		var err error
		for i := 0; i < 30000 && err == nil; i++ {
			_, err = io.WriteString(w, "line\n")
		}
		w.Close()
		wrote <- err
	}()
	f.run(3, "ingest", "web")
	if err := <-wrote; err != nil {
		t.Errorf("writer failed: %v", err)
	}
	if n := strings.Count(f.err.String(), "bad token"); n != 1 {
		t.Errorf("error printed %d times", n)
	}
	f.contains(f.out.String(), `"failed":30000`)
}

func TestIngestFlushesOnInterrupt(t *testing.T) {
	f := setup(t)
	batchWait = time.Hour
	s := &sink{}
	f.mux.HandleFunc("POST /v1/ingest/web", s.handler(t, nil))
	r, w := io.Pipe()
	defer w.Close()
	f.app.in = r
	ctx, cancel := context.WithCancel(t.Context())
	go func() { io.WriteString(w, "last words\n"); cancel() }()
	if code := f.app.run(ctx, []string{"ingest", "web"}); code != exitSignal {
		t.Errorf("exit %d", code)
	}
	if len(s.events) != 1 {
		t.Errorf("events: %v", s.events)
	}
}

func TestLogin(t *testing.T) {
	f := setup(t)
	delete(f.env, "LENS_TOKEN")
	f.mux.HandleFunc("POST /oauth/device", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("client_id") != clientID {
			t.Errorf("client_id %q", r.FormValue("client_id"))
		}
		fmt.Fprintf(w, `{"device_code":"dc","user_code":"ABCD-EFGH","verification_uri":"%s/device","verification_uri_complete":"%s/device?code=ABCD-EFGH","interval":1,"expires_in":600}`, f.srv.URL, f.srv.URL)
	})
	polls := 0
	f.mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		polls++
		switch polls {
		case 1:
			reply(400, `{"error":"authorization_pending"}`)(w, nil)
		case 2:
			reply(400, `{"error":"slow_down"}`)(w, nil)
		default:
			if r.FormValue("device_code") != "dc" || r.FormValue("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" {
				t.Errorf("form %v", r.Form)
			}
			reply(200, `{"access_token":"lenss_secret","token_type":"Bearer"}`)(w, nil)
		}
	})
	f.mux.HandleFunc("GET /v1/me", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer lenss_secret" {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, `{"user":{"id":"usr_1","email":"ada@example.com","name":"Ada"},"orgs":[{"id":"org_1","name":"Ada","role":"owner"}]}`)
	})
	f.mux.HandleFunc("POST /v1/auth/logout", reply(204, ""))
	f.run(0, "login")
	f.contains(f.err.String(), "ABCD-EFGH")
	path, _ := credentialsPath()
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file: %v %v", st, err)
	}
	if strings.Contains(f.out.String()+f.err.String(), "lenss_secret") {
		t.Error("the token was printed")
	}
	f.run(0, "whoami")
	f.contains(f.out.String(), "ada@example.com", "org_1")

	// The saved token belongs to one server and must not travel to another.
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("another server was asked with %q", r.Header.Get("Authorization"))
	}))
	defer other.Close()
	f.env["LENS_URL"] = other.URL
	f.run(3, "whoami")
	f.env["LENS_URL"] = ""
	f.run(0, "whoami")
	f.run(0, "logout")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("credentials survived logout")
	}
}

func TestLoginRefused(t *testing.T) {
	f := setup(t)
	f.mux.HandleFunc("POST /oauth/device", reply(200, `{"device_code":"dc","user_code":"A","verification_uri":"x","interval":1,"expires_in":600}`))
	f.mux.HandleFunc("POST /oauth/token", reply(400, `{"error":"access_denied"}`))
	f.run(3, "login", "--no-browser")
}

func TestPlainHTTPIsRefused(t *testing.T) {
	f := setup(t)
	f.run(2, "whoami", "--url", "http://lens.example.com")
	f.run(2, "whoami", "--url", "https://user:pw@lens.example.com")
}

func TestMCPInstall(t *testing.T) {
	f := setup(t)
	f.env["LENS_URL"] = "https://lens.example.com"
	for target, want := range map[string]string{
		"claude": "claude mcp add --transport http --scope user lens https://lens.example.com/mcp\n",
		"codex":  "codex mcp add lens --url https://lens.example.com/mcp\n",
		"vscode": `code --add-mcp '{"name":"lens","type":"http","url":"https://lens.example.com/mcp"}'` + "\n",
	} {
		f.out.b.Reset()
		f.run(0, "mcp", "install", target, "--print")
		if f.out.String() != want {
			t.Errorf("%s: %s", target, f.out.String())
		}
	}
	f.out.b.Reset()
	f.run(0, "mcp", "install", "claude", "--print", "--token-env", "LENS_TOKEN")
	f.contains(f.out.String(), `--header 'Authorization: Bearer ${LENS_TOKEN}'`)

	path := filepath.Join(os.Getenv("HOME"), ".cursor", "mcp.json")
	os.MkdirAll(filepath.Dir(path), 0o700)
	os.WriteFile(path, []byte(`{"other":1,"mcpServers":{"x":{"url":"https://x.example.com/?a=1&b=2"}}}`), 0o600)
	f.run(0, "mcp", "install", "cursor")
	b, _ := os.ReadFile(path)
	var got map[string]any
	json.Unmarshal(b, &got)
	servers := got["mcpServers"].(map[string]any)
	if got["other"] != 1.0 || servers["x"] == nil || servers["lens"].(map[string]any)["url"] != "https://lens.example.com/mcp" {
		t.Errorf("mcp.json: %s", b)
	}
	f.contains(string(b), "?a=1&b=2")
	os.WriteFile(path, []byte("{ // comment\n}"), 0o600)
	f.run(1, "mcp", "install", "cursor")
	if b, _ := os.ReadFile(path); string(b) != "{ // comment\n}" {
		t.Error("a file that could not be read was changed")
	}
	f.run(2, "mcp", "install", "emacs")
}

func TestMonitorsAndTokens(t *testing.T) {
	f := setup(t)
	var in map[string]any
	record := func(answer string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			in = nil
			json.NewDecoder(r.Body).Decode(&in)
			io.WriteString(w, answer)
		}
	}
	f.mux.HandleFunc("POST /v1/monitors", record(`{"id":"mon_1","name":"n","op":">=","threshold":2.5}`))
	f.run(0, "monitors", "create", "--name", "n", "--query", "['web'] | count", "--when", ">= 2.5", "--email", "a@example.com, b@example.com")
	if in["op"] != ">=" || in["threshold"] != 2.5 || len(in["notify"].(map[string]any)["emails"].([]any)) != 2 {
		t.Errorf("monitor: %v", in)
	}
	f.run(2, "monitors", "create", "--name", "n", "--query", "q", "--when", "lots")

	f.mux.HandleFunc("POST /v1/tokens", record(`{"id":"tok_1","token":"lens_new"}`))
	f.app.outTTY = true
	f.out.b.Reset()
	f.run(0, "token", "create", "--name", "ci", "--scopes", "ingest,query", "--datasets", "web", "--expires", "30")
	if in["expires_in_days"] != 30.0 || len(in["scopes"].([]any)) != 2 || f.out.String() != "lens_new\n" {
		t.Errorf("token: %v, printed %q", in, f.out.String())
	}
	f.run(2, "datasets", "delete", "web")
}

func TestCompletionScriptsParse(t *testing.T) {
	f := setup(t)
	for _, sh := range []string{"bash", "zsh", "fish"} {
		f.out.b.Reset()
		f.run(0, "completion", sh)
		f.contains(f.out.String(), "patterns", "level")
		bin, err := exec.LookPath(sh)
		if err != nil {
			t.Logf("%s is not installed, syntax not checked", sh)
			continue
		}
		cmd := exec.Command(bin, "-n")
		cmd.Stdin = strings.NewReader(f.out.String())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s -n: %v\n%s", sh, err, out)
		}
	}
}

func TestEveryCommandHasHelp(t *testing.T) {
	f := setup(t)
	for _, c := range commands {
		f.out.b.Reset()
		f.run(0, "help", c.name)
		f.contains(f.out.String(), "Usage: lens "+c.name, c.summary)
	}
}
