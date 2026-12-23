package identity

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/keys"
	"github.com/yvescomputer/lens/internal/store"
)

const (
	testOrigin = "https://lens.example.com"
	password   = "plum orbit candle wharf"
	password2  = "gravel tulip monsoon desk"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

type env struct {
	*testing.T
	s   *Service
	mux *http.ServeMux

	mu    sync.Mutex
	now   time.Time
	sent  []core.Mail
	erase func(org string) error
}

func newEnv(t *testing.T, change ...func(*Config)) *env {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	key := filepath.Join(dir, "root.key")
	if err := keys.Generate(key); err != nil {
		t.Fatal(err)
	}
	ring, err := keys.Open(key, db)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{T: t, mux: http.NewServeMux(), now: time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)}
	cfg := Config{DB: db, Keys: ring, Origin: testOrigin, MailMode: "log", Now: e.clock,
		OnOrgDeleted: func(_ context.Context, org string) error {
			if e.erase != nil {
				return e.erase(org)
			}
			return nil
		}}
	for _, f := range change {
		f(&cfg)
	}
	// The mail and cleanup loops stay off: tests run them by hand.
	if e.s, err = newService(cfg, argonParams{memoryKiB: 64, time: 1, threads: 1}, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.s.Close)
	e.s.transport = func(_ context.Context, m core.Mail) error {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.sent = append(e.sent, m)
		return nil
	}
	e.s.Routes(e.mux)
	return e
}

func (e *env) clock() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *env) pass(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.now.Add(d)
}

// mails returns what was sent since the last call.
func (e *env) mails() []core.Mail {
	e.Helper()
	e.s.bg.Wait()
	for {
		n, err := e.s.deliverDue(context.Background())
		if err != nil {
			e.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.sent
	e.sent = nil
	return out
}

// mail expects exactly one new mail with that subject to that address.
func (e *env) mail(to, subject string) core.Mail {
	e.Helper()
	all := e.mails()
	for _, m := range all {
		if m.To == to && strings.Contains(m.Subject, subject) {
			return m
		}
	}
	e.Fatalf("no mail %q to %s in %+v", subject, to, all)
	return core.Mail{}
}

func (e *env) count(query string, args ...any) (n int) {
	e.Helper()
	if err := e.s.db.QueryRow(query, args...).Scan(&n); err != nil {
		e.Fatal(err)
	}
	return n
}

// client is one browser or app with its own address and cookies.
type client struct {
	e       *env
	ip, ua  string
	origin  string // "" = send none
	token   string
	org     string
	cookies map[string]string
	headers map[string]string
}

var lastIP = struct {
	sync.Mutex
	n int
}{}

func freshIP() string {
	lastIP.Lock()
	defer lastIP.Unlock()
	lastIP.n++
	return "10.0." + itoa(lastIP.n/250%250) + "." + itoa(lastIP.n%250+1)
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func (e *env) browser() *client {
	return &client{e: e, ip: freshIP(), ua: "Mozilla/5.0 (X11; Linux x86_64) Firefox/150.0", origin: e.s.cfg.Origin, cookies: map[string]string{}}
}

func (e *env) app() *client {
	return &client{e: e, ip: freshIP(), ua: "lens-cli/1.0 Linux", cookies: map[string]string{}}
}

func (c *client) copy() *client {
	d := *c
	d.cookies = map[string]string{}
	for k, v := range c.cookies {
		d.cookies[k] = v
	}
	return &d
}

type obj = map[string]any

type result struct {
	t      *testing.T
	status int
	header http.Header
	body   string
}

func (c *client) send(method, target, contentType string, body io.Reader) *result {
	c.e.Helper()
	r := httptest.NewRequest(method, target, body)
	r.RemoteAddr = c.ip + ":4711"
	r.Header.Set("User-Agent", c.ua)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	if c.origin != "" && method != "GET" {
		r.Header.Set("Origin", c.origin)
	}
	if c.token != "" {
		r.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.org != "" {
		r.Header.Set("X-Lens-Org", c.org)
	}
	for k, v := range c.headers {
		r.Header.Set(k, v)
	}
	for k, v := range c.cookies {
		r.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	w := httptest.NewRecorder()
	c.e.mux.ServeHTTP(w, r)
	for _, k := range w.Result().Cookies() {
		if !k.Secure || !k.HttpOnly || k.SameSite != http.SameSiteLaxMode || k.Path != "/" || k.Domain != "" || !strings.HasPrefix(k.Name, "__Host-") {
			c.e.Errorf("cookie %s is not locked down: %+v", k.Name, k)
		}
		if k.MaxAge < 0 {
			delete(c.cookies, k.Name)
		} else {
			c.cookies[k.Name] = k.Value
		}
	}
	return &result{c.e.T, w.Code, w.Header(), w.Body.String()}
}

func (c *client) do(method, path string, body any) *result {
	c.e.Helper()
	if body == nil {
		return c.send(method, path, "", nil)
	}
	b, err := json.Marshal(body)
	if err != nil {
		c.e.Fatal(err)
	}
	return c.send(method, path, "application/json", bytes.NewReader(b))
}

func (c *client) form(path string, v url.Values) *result {
	c.e.Helper()
	return c.send("POST", path, "application/x-www-form-urlencoded", strings.NewReader(v.Encode()))
}

func (r *result) is(status int) *result {
	r.t.Helper()
	if r.status != status {
		r.t.Fatalf("got status %d, want %d: %s", r.status, status, r.body)
	}
	return r
}

// fails checks an API error.
func (r *result) fails(status int, code string) *result {
	r.t.Helper()
	r.is(status)
	if got, _ := r.json()["error"].(obj); got["code"] != code {
		r.t.Fatalf("got error %v, want %s", got, code)
	}
	return r
}

// oauthFails checks an RFC 6749 error.
func (r *result) oauthFails(code string) *result {
	r.t.Helper()
	r.is(400)
	if got := r.json()["error"]; got != code {
		r.t.Fatalf("got %s, want %s", r.body, code)
	}
	return r
}

func (r *result) json() obj {
	r.t.Helper()
	var o obj
	if err := json.Unmarshal([]byte(r.body), &o); err != nil {
		r.t.Fatalf("not JSON: %q", r.body)
	}
	return o
}

func (r *result) str(key string) string {
	r.t.Helper()
	s, ok := r.json()[key].(string)
	if !ok {
		r.t.Fatalf("no text %q in %s", key, r.body)
	}
	return s
}

func (r *result) items() []obj {
	r.t.Helper()
	list, ok := r.json()["items"].([]any)
	if !ok {
		r.t.Fatalf("no items in %s", r.body)
	}
	out := make([]obj, len(list))
	for i := range list {
		out[i] = list[i].(obj)
	}
	return out
}

func (e *env) user(email string) (c *client, userID, orgID string) {
	e.Helper()
	userID, orgID, err := e.s.CreateVerifiedUser(context.Background(), email, "", password)
	if err != nil {
		e.Fatal(err)
	}
	c = e.browser()
	c.do("POST", "/v1/auth/login", obj{"email": email, "password": password}).is(200)
	e.mails()
	return c, userID, orgID
}

// join adds an existing user to an org with a role.
func (e *env) join(orgID, userID, role string) {
	e.Helper()
	if _, err := e.s.db.Exec(`INSERT INTO members(org_id, user_id, role, created_at) VALUES(?,?,?,?)`, orgID, userID, role, e.s.nowMS()); err != nil {
		e.Fatal(err)
	}
}

func (e *env) totp(secret string) string {
	e.Helper()
	b, err := totpEncoding.DecodeString(secret)
	if err != nil {
		e.Fatal(err)
	}
	return totpCode(b, e.clock().Unix()/totpPeriod)
}

// enable2FA returns the TOTP secret and the recovery codes.
func (c *client) enable2FA() (string, []string) {
	c.e.Helper()
	secret := c.do("POST", "/v1/me/2fa/setup", obj{"password": password}).is(200).str("secret")
	r := c.do("POST", "/v1/me/2fa/enable", obj{"code": c.e.totp(secret)}).is(200)
	var codes []string
	for _, v := range r.json()["recovery_codes"].([]any) {
		codes = append(codes, v.(string))
	}
	c.e.pass(totpPeriod * time.Second)
	c.e.mails()
	return secret, codes
}

func (c *client) actions() string {
	c.e.Helper()
	var out []string
	for _, i := range c.do("GET", "/v1/audit?limit=500", nil).is(200).items() {
		out = append(out, i["action"].(string))
	}
	return strings.Join(out, " ")
}

var sixDigits = regexp.MustCompile(`^\d{6}$`)

func newRequest(remote, forwarded string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = remote
	if forwarded != "" {
		r.Header.Set("X-Forwarded-For", forwarded)
	}
	return r
}
