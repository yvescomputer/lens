//go:build e2e

// Package test runs a real lensd and uses it the way people, apps and agents do: over HTTPS,
// with mails read from the server's log. Run it with "make e2e".
package test

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

const (
	email    = "ada@example.com"
	password = "correct horse battery staple 42"
	// secretText is in many events. It must not be readable in any file.
	secretText = "zebra-quartz-lantern"
)

// server is one lensd process and everything it logged.
type server struct {
	t      *testing.T
	bin    string
	env    []string
	origin string
	ca     *x509.CertPool
	http   *http.Client
	cmd    *exec.Cmd
	done   chan struct{}

	mu   sync.Mutex
	logs []map[string]any
	raw  bytes.Buffer
}

func newServer(t *testing.T, dir, rootKey string) *server {
	t.Helper()
	bin := os.Getenv("LENSD")
	if bin == "" {
		t.Fatal("set LENSD to the server binary, or run make e2e")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	_, port, _ := net.SplitHostPort(addr)
	s := &server{t: t, bin: bin, origin: "https://localhost:" + port, ca: x509.NewCertPool()}
	cert, key := certificate(t, s.ca)
	s.env = []string{"LENS_DATA=" + dir, "LENS_ROOT_KEY_FILE=" + rootKey, "LENS_LISTEN=" + addr, "LENS_ORIGIN=" + s.origin, "LENS_TLS_CERT=" + cert, "LENS_TLS_KEY=" + key,
		"LENS_MAIL_MODE=log", "LENS_QUERY_MEMORY_MB=512", "LENS_QUERY_THREADS=2", "TMPDIR=" + os.Getenv("TMPDIR")}
	s.http = &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: s.ca}, ForceAttemptHTTP2: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(func() {
		if s.cmd != nil {
			_ = s.cmd.Process.Kill()
			<-s.done
		}
		if t.Failed() {
			s.mu.Lock()
			defer s.mu.Unlock()
			b := s.raw.Bytes()
			t.Logf("last server log lines:\n%s", b[max(0, len(b)-6000):])
		}
	})
	return s
}

func certificate(t *testing.T, pool *x509.CertPool) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := x509.MarshalPKCS8PrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	pool.AppendCertsFromPEM(certPEM)
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: k}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func (s *server) start() {
	s.t.Helper()
	s.cmd = exec.Command(s.bin, "serve")
	s.cmd.Env = s.env
	stderr, err := s.cmd.StderrPipe()
	if err != nil {
		s.t.Fatal(err)
	}
	if err := s.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	done := make(chan struct{})
	s.done = done
	cmd := s.cmd
	go func() {
		defer close(done)
		for sc := bufio.NewReader(stderr); ; {
			line, err := sc.ReadBytes('\n')
			var entry map[string]any
			s.mu.Lock()
			s.raw.Write(line)
			if json.Unmarshal(line, &entry) == nil {
				s.logs = append(s.logs, entry)
			}
			s.mu.Unlock()
			if err != nil {
				break
			}
		}
		_ = cmd.Wait()
	}()
	deadline := time.Now().Add(60 * time.Second)
	for {
		if res, err := s.http.Get(s.origin + "/healthz"); err == nil {
			_ = res.Body.Close()
			if res.StatusCode == 200 {
				return
			}
		}
		select {
		case <-done:
			s.t.Fatalf("lensd ended at start:\n%s", s.raw.String())
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			s.t.Fatal("lensd does not become healthy")
		}
	}
}

func (s *server) stop(sig os.Signal) {
	s.t.Helper()
	_ = s.cmd.Process.Signal(sig)
	select {
	case <-s.done:
	case <-time.After(60 * time.Second):
		s.t.Fatalf("lensd ignores %v", sig)
	}
	if sig == syscall.SIGTERM && s.cmd.ProcessState.ExitCode() != 0 {
		s.t.Fatalf("exit code %d after SIGTERM", s.cmd.ProcessState.ExitCode())
	}
	s.cmd = nil
}

// run executes another lensd command with the server's settings.
func (s *server) run(stdin io.Reader, args ...string) (string, error) {
	cmd := exec.Command(s.bin, args...)
	cmd.Env, cmd.Stdin = s.env, stdin
	var errs bytes.Buffer
	cmd.Stderr = &errs
	out, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("%w: %s", err, errs.String())
	}
	return string(out), err
}

// mail waits for a mail whose subject matches and returns its log entry.
func (s *server) mail(subject string) map[string]any {
	s.t.Helper()
	re := regexp.MustCompile(subject)
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		s.mu.Lock()
		for i, l := range s.logs {
			if v, _ := l["subject"].(string); v != "" && re.MatchString(v) && l["to"] != nil {
				s.logs = slices.Delete(s.logs, i, i+1)
				s.mu.Unlock()
				return l
			}
		}
		s.mu.Unlock()
	}
	s.t.Fatalf("no mail with subject %q", subject)
	return nil
}

// caller is one credential: a browser with cookies or a program with a token.
type caller struct {
	s       *server
	token   string
	cookies map[string]string
}

type answer struct {
	status int
	header http.Header
	body   []byte
}

func (a answer) json(t *testing.T) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(a.body, &v); err != nil {
		t.Fatalf("not JSON: %s", a.body)
	}
	return v
}

func (a answer) code() string {
	var v struct{ Error struct{ Code string } }
	_ = json.Unmarshal(a.body, &v)
	return v.Error.Code
}

func (c *caller) send(method, path string, body []byte, headers ...string) answer {
	c.s.t.Helper()
	req, err := http.NewRequest(method, c.s.origin+path, bytes.NewReader(body))
	if err != nil {
		c.s.t.Fatal(err)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	} else if c.cookies != nil {
		req.Header.Set("Origin", c.s.origin)
		for k, v := range c.cookies {
			req.AddCookie(&http.Cookie{Name: k, Value: v})
		}
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := c.s.http.Do(req)
	if err != nil {
		c.s.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		c.s.t.Fatal(err)
	}
	if c.cookies != nil {
		for _, k := range res.Cookies() {
			if k.MaxAge < 0 {
				delete(c.cookies, k.Name)
			} else {
				c.cookies[k.Name] = k.Value
			}
		}
	}
	return answer{res.StatusCode, res.Header, b}
}

// ok sends JSON and expects the status.
func (c *caller) ok(status int, method, path string, body any) map[string]any {
	c.s.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	a := c.send(method, path, b)
	if a.status != status {
		c.s.t.Fatalf("%s %s: %d %s", method, path, a.status, a.body)
	}
	if len(a.body) == 0 {
		return nil
	}
	return a.json(c.s.t)
}

func (c *caller) fails(status int, code, method, path string, body any) {
	c.s.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	if a := c.send(method, path, b); a.status != status || a.code() != code {
		c.s.t.Errorf("%s %s: got %d %s, want %d %s", method, path, a.status, a.body, status, code)
	}
}

func (c *caller) query(lql string) [][]any {
	c.s.t.Helper()
	res := c.ok(200, "POST", "/v1/query", obj{"query": lql, "start": "now-1d", "end": "now+1h"})
	var rows [][]any
	for _, r := range res["rows"].([]any) {
		rows = append(rows, r.([]any))
	}
	return rows
}

// count is the number of events a query matches, checked for duplicates.
func (c *caller) count(dataset string) int {
	c.s.t.Helper()
	r := c.query("['" + dataset + "'] | summarize n = count(), ids = dcount(_id)")[0]
	if r[0] != r[1] {
		c.s.t.Errorf("%s has %v events but %v ids", dataset, r[0], r[1])
	}
	return int(r[0].(float64))
}

type obj = map[string]any

func items(v map[string]any) []any { return v["items"].([]any) }

func totp(t *testing.T, secret string, at time.Time) string {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	m := hmac.New(sha1.New, key)
	_ = binary.Write(m, binary.BigEndian, at.Unix()/30)
	h := m.Sum(nil)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(h[h[19]&15:])&0x7fffffff%1_000_000)
}

func TestLens(t *testing.T) {
	dir := t.TempDir()
	data, rootKey := filepath.Join(dir, "data"), filepath.Join(dir, "root.key")
	s := newServer(t, data, rootKey)
	if _, err := s.run(nil, "serve"); err == nil {
		t.Fatal("the server started without a root key")
	}
	if _, err := s.run(nil, "keygen", rootKey); err != nil {
		t.Fatal(err)
	}
	s.start()
	browser := &caller{s: s, cookies: map[string]string{}}
	var recovery []any
	app, reader, manager := &caller{s: s}, &caller{s: s}, &caller{s: s}
	total := 0 // events in "web"

	step := func(name string, f func(t *testing.T)) {
		t.Helper()
		start := time.Now()
		old := s.t
		defer func() { s.t = old }()
		if !t.Run(name, func(t *testing.T) { s.t = t; f(t) }) {
			t.FailNow()
		}
		t.Logf("%-22s %v", name, time.Since(start).Round(time.Millisecond))
	}

	step("transport", func(t *testing.T) {
		res, err := s.http.Get(s.origin + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.TLS.Version != tls.VersionTLS13 || res.TLS.CurveID != tls.X25519MLKEM768 {
			t.Errorf("TLS %x with %v", res.TLS.Version, res.TLS.CurveID)
		}
		if out, err := s.run(nil, "healthcheck"); err != nil {
			t.Error(out, err)
		}
		if _, err := s.run(nil, "serve"); err == nil || !strings.Contains(err.Error(), "another lensd") {
			t.Errorf("a second server on the same data: %v", err)
		}
	})

	step("public pages", func(t *testing.T) {
		nobody := &caller{s: s}
		for path, want := range map[string]string{"/llms.txt": s.origin + "/mcp", "/llms-full.txt": "LQL", "/skill.md": "lens", "/openapi.json": `"openapi"`, "/robots.txt": "Disallow", "/docs/quickstart.md": "# "} {
			if a := nobody.send("GET", path, nil); a.status != 200 || !strings.Contains(string(a.body), want) || a.header.Get("Content-Security-Policy") == "" || a.header.Get("X-Request-Id") == "" {
				t.Errorf("%s: %d %v %.200s", path, a.status, a.header, a.body)
			}
		}
		a := nobody.send("GET", "/docs/quickstart", nil, "Accept", "text/markdown")
		if a.status != 200 || !strings.HasPrefix(a.header.Get("Content-Type"), "text/markdown") {
			t.Errorf("markdown docs: %d %s", a.status, a.header.Get("Content-Type"))
		}
		// CI may run this without a web build; then the pages say so.
		if a := nobody.send("GET", "/app", nil); a.status == 200 && !strings.Contains(string(a.body), `id="root"`) || a.status != 200 && a.status != 503 {
			t.Errorf("/app: %d %.200s", a.status, a.body)
		}
		nobody.fails(401, "unauthorized", "GET", "/v1/datasets", nil)
		nobody.fails(404, "route_not_found", "GET", "/v1/nothing", nil)
	})

	step("sign up", func(t *testing.T) {
		browser.fails(400, "weak_password", "POST", "/v1/auth/signup", obj{"email": email, "password": "password1234", "name": "Ada"})
		browser.ok(202, "POST", "/v1/auth/signup", obj{"email": email, "password": password, "name": "Ada"})
		code := s.mail(`^\d{6} is your Lens code$`)["code"].(string)
		wrong := "000000"
		if code == wrong {
			wrong = "111111"
		}
		browser.fails(400, "invalid_code", "POST", "/v1/auth/verify-email", obj{"email": email, "code": wrong})
		out := browser.ok(200, "POST", "/v1/auth/verify-email", obj{"email": email, "code": code})
		if out["status"] != "ok" || out["session_token"] != nil || browser.cookies["__Host-lens"] == "" || len(out["orgs"].([]any)) != 1 {
			t.Fatalf("%v %v", out, browser.cookies)
		}
		if a := browser.send("POST", "/v1/tokens", []byte(`{"name":"x","scopes":["query"]}`), "Origin", "https://evil.example.com"); a.status != 403 {
			t.Errorf("a write from another origin: %d", a.status)
		}
	})

	step("two-factor", func(t *testing.T) {
		setup := browser.ok(200, "POST", "/v1/me/2fa/setup", obj{"password": password})
		out := browser.ok(200, "POST", "/v1/me/2fa/enable", obj{"code": totp(t, setup["secret"].(string), time.Now())})
		recovery = out["recovery_codes"].([]any)
		if len(recovery) != 10 {
			t.Fatalf("%v", out)
		}
		browser.ok(204, "POST", "/v1/auth/logout", nil)
		browser.fails(401, "unauthorized", "GET", "/v1/me", nil)
		browser.fails(401, "invalid_credentials", "POST", "/v1/auth/login", obj{"email": email, "password": password + "x"})
		out = browser.ok(200, "POST", "/v1/auth/login", obj{"email": email, "password": password})
		if out["status"] != "2fa_required" || browser.cookies["__Host-lens"] != "" {
			t.Fatalf("%v", out)
		}
		login := obj{"challenge": out["challenge"], "code": recovery[0]}
		browser.ok(200, "POST", "/v1/auth/login/2fa", login)
		if me := browser.ok(200, "GET", "/v1/me", nil); me["user"].(obj)["two_factor"] != true {
			t.Errorf("%v", me)
		}
		again := &caller{s: s, cookies: map[string]string{}}
		out = again.ok(200, "POST", "/v1/auth/login", obj{"email": email, "password": password})
		login["challenge"] = out["challenge"]
		again.fails(401, "invalid_code", "POST", "/v1/auth/login/2fa", login) // used once already
	})

	step("tokens", func(t *testing.T) {
		create := func(name string, scopes ...string) string {
			out := browser.ok(201, "POST", "/v1/tokens", obj{"name": name, "scopes": scopes})
			token := out["token"].(string)
			if !regexp.MustCompile(`^lens_[A-Za-z0-9_-]{43}$`).MatchString(token) {
				t.Fatalf("token %q", token)
			}
			return token
		}
		app.token, reader.token, manager.token = create("app", "ingest"), create("reader", "query"), create("agent", "query", "manage")
		app.fails(403, "missing_scope", "POST", "/v1/query", obj{"query": "['web']"})
		reader.fails(403, "missing_scope", "POST", "/v1/ingest/web", obj{"message": "x"})
		reader.fails(403, "missing_scope", "POST", "/v1/datasets", obj{"name": "x"})
		manager.fails(403, "session_required", "POST", "/v1/tokens", obj{"name": "x", "scopes": []string{"query"}})
	})

	now := time.Now().UTC()
	step("ingest", func(t *testing.T) {
		send := func(path string, body []byte, want int, headers ...string) {
			t.Helper()
			a := app.send("POST", path, body, headers...)
			if a.status != 200 || want >= 0 && a.json(t)["ingested"] != float64(want) {
				t.Fatalf("%s: %d %s", path, a.status, a.body)
			}
			total += max(want, 0)
		}
		send("/v1/ingest/web", []byte(`{"level":"info","service":"api","message":"one object `+secretText+`","http":{"status":200}}`), 1)
		send("/v1/ingest/web", []byte(`[{"level":"warn","msg":"in an array","user":{"id":7}},{"severity":"ERROR","message":"payment failed","service":"api","http":{"status":502},"duration_ms":1234.5}]`), 2)
		send("/v1/ingest/web", []byte("{\"message\":\"line 1\"}\n{\"message\":\"line 2\"}\n"), 2, "Content-Type", "application/x-ndjson")
		var zipped bytes.Buffer
		z := gzip.NewWriter(&zipped)
		for i := range 500 {
			fmt.Fprintf(z, `{"_time":%q,"level":%q,"service":"worker","message":"job %d done for user u%d","duration_ms":%d,"trace_id":"trace-%d"}`+"\n",
				now.Add(-time.Duration(i)*time.Second).Format(time.RFC3339Nano), []string{"info", "info", "info", "error"}[i%4], i, i%17, i%100, i/10)
		}
		_ = z.Close()
		send("/v1/ingest/web", zipped.Bytes(), 500, "Content-Encoding", "gzip")
		enc, _ := zstd.NewWriter(nil)
		send("/v1/datasets/web/ingest", enc.EncodeAll([]byte(`[{"message":"from an Axiom client"}]`), nil), 1, "Content-Encoding", "zstd")

		str := func(v string) *commonpb.AnyValue {
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}
		}
		resource := &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{Key: "service.name", Value: str("otel-app")}, {Key: "host.name", Value: str("h1")}}}
		traceID, spanID := bytes.Repeat([]byte{0xab}, 16), bytes.Repeat([]byte{0xcd}, 8)
		logs, _ := proto.Marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: resource, ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{
			{TimeUnixNano: uint64(now.UnixNano()), SeverityNumber: 17, Body: str("otel protobuf log"), TraceId: traceID, SpanId: spanID}}}}}}})
		send("/v1/logs", logs, -1, "Content-Type", "application/x-protobuf", "X-Lens-Dataset", "web")
		spans, _ := proto.Marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{Resource: resource, ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
			{TraceId: traceID, SpanId: spanID, Name: "GET /pay", StartTimeUnixNano: uint64(now.Add(-time.Second).UnixNano()), EndTimeUnixNano: uint64(now.UnixNano()), Status: &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}}}}}}}})
		send("/v1/traces", spans, -1, "Content-Type", "application/x-protobuf", "X-Lens-Dataset", "web")
		hexID := hex.EncodeToString(traceID)
		send("/v1/logs", fmt.Appendf(nil, `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"otel-app"}}]},"scopeLogs":[{"logRecords":[{"timeUnixNano":"%d","severityNumber":9,"body":{"stringValue":"otel json log"},"traceId":"%s"}]}]}]}`, now.UnixNano(), hexID), -1, "X-Lens-Dataset", "web")
		send("/v1/traces", fmt.Appendf(nil, `{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"%s","spanId":"0102030405060708","name":"db","startTimeUnixNano":"%d","endTimeUnixNano":"%d"}]}]}]}`, hexID, now.UnixNano(), now.UnixNano()+5e6), -1, "X-Axiom-Dataset", "web")
		total += 4
		send("/v1/logs", []byte(`{}`), -1) // dataset "default"

		if a := app.send("POST", "/v1/ingest/web", []byte("not json")); a.status != 400 || a.code() != "invalid_json" {
			t.Errorf("%d %s", a.status, a.body)
		}
	})

	var traced string
	step("query", func(t *testing.T) {
		if n := reader.count("web"); n != total {
			t.Fatalf("%d events, want %d", n, total)
		}
		for lql, want := range map[string]any{
			`['web'] | where level == "error" and service == "worker" | count`:                                   125.0,
			`['web'] | where http.status >= 500 | count`:                                                         1.0,
			`['web'] | where message has "payment" | project http.status`:                                        502.0,
			`['web'] | where service == "worker" | summarize max(duration_ms)`:                                   99.0,
			`['web'] | where kind == "span" and status == "error" | project duration_ms`:                         1000.0,
			`['web'] | where ['resource.host.name'] == "h1" | count`:                                             2.0,
			`['web'] | where user.id == 7 | project message`:                                                     "in an array",
			`['web'] | where level == "error" | summarize n = count() by service | top 1 by n | project service`: "worker",
		} {
			if rows := reader.query(lql); len(rows) != 1 || rows[0][0] != want {
				t.Errorf("%s\n got %v, want %v", lql, rows, want)
			}
		}
		a := reader.send("POST", "/v1/query", []byte(`{"query":"['web'] | summarize n = count() by level | sort by n","format":"markdown"}`))
		if !strings.HasPrefix(string(a.body), "| level | n |\n|---|---|\n| info |") {
			t.Errorf("%s", a.body)
		}
		a = reader.send("POST", "/v1/query", []byte(`{"query":"['web'] | wher level == 1"}`))
		if e := a.json(t)["error"].(obj); a.status != 400 || e["position"] == nil || !strings.Contains(fmt.Sprint(e["hint"], e["message"]), "where") {
			t.Errorf("%d %s", a.status, a.body)
		}
		reader.fails(404, "dataset_not_found", "POST", "/v1/query", obj{"query": "['wbe']"})

		fields := map[string]string{}
		for _, f := range items(reader.ok(200, "GET", "/v1/datasets/web/fields", nil)) {
			fields[f.(obj)["name"].(string)] = f.(obj)["type"].(string)
		}
		if fields["http.status"] != "long" || fields["duration_ms"] == "" || fields["user.id"] != "long" {
			t.Errorf("fields %v", fields)
		}
		found := reader.ok(200, "POST", "/v1/patterns", obj{"dataset": "web", "filter": `service == "worker"`})["patterns"].([]any)
		if len(found) == 0 || found[0].(obj)["count"] != 500.0 || !strings.Contains(found[0].(obj)["template"].(string), "<") {
			t.Errorf("patterns %v", found)
		}
		if out := reader.ok(200, "POST", "/v1/compare", obj{"dataset": "web", "start": "now-2m", "baseline_start": "now-9m", "baseline_end": "now-2m"}); out["matched"].(float64) == 0 || out["baseline_matched"].(float64) == 0 {
			t.Errorf("compare %v", out)
		}
		trace := items(reader.ok(200, "GET", "/v1/datasets/web/traces/trace-3", nil))
		if len(trace) != 10 {
			t.Fatalf("a trace of %d events", len(trace))
		}
		for i := 1; i < len(trace); i++ {
			if trace[i-1].(obj)["_time"].(string) > trace[i].(obj)["_time"].(string) {
				t.Error("the trace is not in time order")
			}
		}
		if e := trace[0].(obj); e["message"] == nil || e["attrs"].(obj)["duration_ms"] == nil || e["trace_id"] != "trace-3" {
			t.Errorf("%v", e)
		}
		traced = trace[5].(obj)["_id"].(string)
		around := items(reader.ok(200, "GET", "/v1/datasets/web/events/"+traced+"/surrounding?before=3&after=2", nil))
		if len(around) != 6 || around[3].(obj)["_id"] != traced {
			t.Errorf("%d surrounding events", len(around))
		}
	})

	step("tail", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", s.origin+"/v1/tail?dataset=web&filter="+url.QueryEscape(`level == "error"`), nil)
		req.Header.Set("Authorization", "Bearer "+reader.token)
		res, err := s.http.Do(req)
		if err != nil || res.StatusCode != 200 {
			t.Fatal(res, err)
		}
		defer res.Body.Close()
		sc := bufio.NewScanner(res.Body)
		sc.Scan() // ": connected"
		sent := time.Now()
		app.ok(200, "POST", "/v1/ingest/web", []obj{{"level": "info", "message": "not this"}, {"level": "error", "message": "tail me"}})
		total += 2
		for sc.Scan() {
			if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				if !strings.Contains(d, `"tail me"`) {
					t.Errorf("tail got %s", d)
				}
				t.Logf("tail latency %v", time.Since(sent).Round(time.Millisecond))
				return
			}
		}
		t.Fatal("the tail ended", sc.Err())
	})

	step("saved and dashboards", func(t *testing.T) {
		saved := manager.ok(201, "POST", "/v1/saved", obj{"name": "Errors", "query": `['web'] | where level == "error"`, "range": "6h"})
		if list := items(reader.ok(200, "GET", "/v1/saved", nil)); len(list) != 1 || list[0].(obj)["id"] != saved["id"] {
			t.Errorf("%v", list)
		}
		d := manager.ok(201, "POST", "/v1/dashboards", obj{"name": "Main", "panels": []obj{{"title": "By level", "query": "['web'] | summarize count() by bin_auto(_time), level", "viz": "bar"}}})
		manager.ok(200, "PATCH", "/v1/dashboards/"+d["id"].(string), obj{"name": "Overview"})
		if got := reader.ok(200, "GET", "/v1/dashboards/"+d["id"].(string), nil); got["name"] != "Overview" || len(got["panels"].([]any)) != 1 {
			t.Errorf("%v", got)
		}
	})

	var monitorID string
	step("monitor", func(t *testing.T) {
		m := manager.ok(201, "POST", "/v1/monitors", obj{"name": "Worker errors", "query": `['web'] | where level == "error" and service == "worker"`, "window": "10m", "threshold": 50,
			"notify": obj{"emails": []string{email}}})
		monitorID = m["id"].(string)
		mail := s.mail("^Firing: Worker errors$")
		if mail["to"] != email || !strings.Contains(fmt.Sprint(mail["body"]), "The monitor fires when the value is > 50") {
			t.Errorf("%v", mail)
		}
		got := reader.ok(200, "GET", "/v1/monitors/"+monitorID, nil)
		if got["state"] != "firing" || got["last_value"].(float64) < 100 {
			t.Errorf("%v", got)
		}
		if h := items(reader.ok(200, "GET", "/v1/monitors/"+monitorID+"/history", nil)); len(h) == 0 || h[len(h)-1].(obj)["notified"] != true {
			t.Errorf("%v", h)
		}
		manager.fails(400, "invalid_emails", "POST", "/v1/monitors", obj{"name": "x", "query": "['web']", "notify": obj{"emails": []string{"stranger@example.com"}}})
		hook := manager.ok(201, "POST", "/v1/monitors", obj{"name": "inside", "query": "['web']", "threshold": 0, "enabled": false, "notify": obj{"webhook": s.origin + "/healthz"}})
		manager.fails(502, "notification_failed", "POST", "/v1/monitors/"+hook["id"].(string)+"/test?notify=true", nil)
	})

	step("mcp", func(t *testing.T) { useMCP(t, s, manager.token, false) })
	step("mcp with oauth", func(t *testing.T) { useMCP(t, s, connectApp(t, s, browser), true) })

	step("operator commands", func(t *testing.T) {
		if out, err := s.run(strings.NewReader("another good password 99\n"), "user", "create", "--email", "bob@example.com", "--name", "Bob", "--password-stdin"); err != nil || !strings.Contains(out, "usr_") {
			t.Fatal(out, err)
		}
		bob := &caller{s: s}
		out := bob.ok(200, "POST", "/v1/auth/login", obj{"email": "bob@example.com", "password": "another good password 99", "client": "cli"})
		bob.token = out["session_token"].(string)
		if list := items(bob.ok(200, "GET", "/v1/datasets", nil)); len(list) != 0 {
			t.Errorf("a new account sees %v", list)
		}
		bob.fails(404, "dataset_not_found", "POST", "/v1/query", obj{"query": "['web']"})
		bob.fails(404, "not_found", "GET", "/v1/monitors/"+monitorID, nil)
		if _, err := s.run(strings.NewReader("short"), "user", "create", "--email", "c@example.com", "--password-stdin"); err == nil {
			t.Error("a weak password was accepted")
		}

		bob.ok(200, "POST", "/v1/ingest/private", []obj{{"message": "soon gone"}})
		bob.ok(204, "DELETE", "/v1/me", obj{"password": "another good password 99"})
		bob.fails(401, "unauthorized", "GET", "/v1/me", nil)
	})

	usage := browser.ok(200, "GET", "/v1/usage", nil)
	step("restart", func(t *testing.T) {
		s.stop(syscall.SIGTERM)
		s.start()
		if n := reader.count("web"); n != total {
			t.Fatalf("%d events after a restart, want %d", n, total)
		}
		if u := browser.ok(200, "GET", "/v1/usage", nil); u["ingested_bytes"] != usage["ingested_bytes"] || u["ingested_events"] != usage["ingested_events"] {
			t.Errorf("usage %v, before %v", u, usage)
		}
		if m := reader.ok(200, "GET", "/v1/monitors/"+monitorID, nil); m["state"] != "firing" {
			t.Errorf("%v", m)
		}
	})

	step("kill during ingest", func(t *testing.T) {
		for round := range 3 {
			var mu sync.Mutex
			acked, sent := 0, 0
			var wg sync.WaitGroup
			for w := range 8 {
				wg.Go(func() {
					for i := 0; ; i++ {
						body := fmt.Appendf(nil, `[{"message":"r%d w%d i%d a"},{"message":"r%d w%d i%d b"}]`, round, w, i, round, w, i)
						req, _ := http.NewRequest("POST", s.origin+"/v1/ingest/crash", bytes.NewReader(body))
						req.Header.Set("Authorization", "Bearer "+app.token)
						mu.Lock()
						sent += 2
						mu.Unlock()
						res, err := s.http.Do(req)
						if err != nil {
							return
						}
						_, _ = io.Copy(io.Discard, res.Body)
						_ = res.Body.Close()
						if res.StatusCode == 200 {
							mu.Lock()
							acked += 2
							mu.Unlock()
						}
						if res.StatusCode == 429 {
							time.Sleep(20 * time.Millisecond)
						}
					}
				})
			}
			time.Sleep(700 * time.Millisecond)
			s.stop(syscall.SIGKILL)
			wg.Wait()
			s.http.CloseIdleConnections()
			s.start()
			n := int(reader.query(fmt.Sprintf(`['crash'] | where message startswith "r%d " | count`, round))[0][0].(float64))
			unique := int(reader.query(fmt.Sprintf(`['crash'] | where message startswith "r%d " | summarize dcount(message)`, round))[0][0].(float64))
			t.Logf("round %d: %d sent, %d acknowledged, %d found", round, sent, acked, n)
			if n < acked || n > sent || n != unique || acked == 0 {
				t.Errorf("round %d: sent %d, acknowledged %d, found %d, unique %d", round, sent, acked, n, unique)
			}
		}
		if n := reader.count("web"); n != total {
			t.Errorf("%d events in web, want %d", n, total)
		}
	})

	step("backup and restore", func(t *testing.T) {
		file := filepath.Join(dir, "lens.backup")
		app.send("POST", "/v1/ingest/busy", []byte(`{"message":"before"}`))
		stop := make(chan struct{})
		var writes sync.WaitGroup
		writes.Go(func() { // the server is in use meanwhile
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				case <-time.After(5 * time.Millisecond):
					app.send("POST", "/v1/ingest/busy", fmt.Appendf(nil, `{"message":"%d"}`, i))
				}
			}
		})
		out, err := s.run(nil, "backup", file)
		close(stop)
		writes.Wait()
		if err != nil {
			t.Fatal(out, err)
		}
		if _, err := s.run(nil, "backup", file); err == nil {
			t.Error("a backup replaced an existing file")
		}
		b, _ := os.ReadFile(file)
		if len(b) == 0 || bytes.Contains(b, []byte(secretText)) || bytes.Contains(b, []byte(email)) || bytes.Contains(b, []byte("SQLite format")) {
			t.Error("the backup is readable without the key")
		}
		if _, err := tar.NewReader(bytes.NewReader(b)).Next(); err == nil {
			t.Error("the backup is a plain tar file")
		}
		other := newServer(t, filepath.Join(dir, "restored"), rootKey)
		if out, err := other.run(nil, "restore", file); err != nil {
			t.Fatal(out, err)
		}
		if _, err := other.run(nil, "restore", file); err == nil {
			t.Error("a restore replaced existing data")
		}
		other.start()
		copied := &caller{s: other, token: reader.token}
		if n := copied.count("web"); n != total {
			t.Errorf("%d events in the restored server, want %d", n, total)
		}
		if a, b := copied.count("crash"), reader.count("crash"); a != b {
			t.Errorf("crash: %d restored, %d in the original", a, b)
		}
		inBackup, all := copied.count("busy"), reader.count("busy")
		if inBackup < 1 || inBackup > all {
			t.Errorf("busy: %d restored, %d in the original", inBackup, all)
		}
		t.Logf("%d of %d events written around the backup are in it", inBackup, all)
		other.stop(syscall.SIGTERM)
	})

	step("nothing readable on disk", func(t *testing.T) {
		s.stop(syscall.SIGTERM)
		files := 0
		err := filepath.WalkDir(data, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			files++
			b, err := os.ReadFile(path)
			for _, secret := range []string{secretText, password, app.token, reader.token, "whsec_", recovery[1].(string)} {
				if bytes.Contains(b, []byte(secret)) {
					t.Errorf("%s contains %q", path, secret)
				}
			}
			if info, _ := d.Info(); info.Mode().Perm()&0o077 != 0 {
				t.Errorf("%s has mode %v", path, info.Mode())
			}
			return err
		})
		if err != nil || files < 3 {
			t.Errorf("%d files, %v", files, err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, secret := range []string{secretText, password, app.token, reader.token, manager.token, browser.cookies["__Host-lens"], "payment failed"} {
			if secret == "" || strings.Contains(s.raw.String(), secret) {
				t.Errorf("the server's log contains %q", secret)
			}
		}
		for _, l := range s.logs {
			if l["level"] == "ERROR" {
				t.Errorf("logged an error: %v", l)
			}
		}
	})

	step("delete", func(t *testing.T) {
		s.start()
		manager.fails(400, "confirm_required", "DELETE", "/v1/datasets/web", nil)
		manager.ok(204, "DELETE", "/v1/datasets/web?confirm=web", nil)
		reader.fails(404, "dataset_not_found", "POST", "/v1/query", obj{"query": "['web']"})
		var actions []string
		for _, e := range items(browser.ok(200, "GET", "/v1/audit?limit=200", nil)) {
			actions = append(actions, e.(obj)["action"].(string))
		}
		for _, want := range []string{"account.create", "auth.2fa_enable", "auth.login", "token.create", "dataset.create", "dataset.delete", "monitor.create", "dashboard.update", "app.connect"} {
			if !slices.Contains(actions, want) {
				t.Errorf("the audit log has no %s: %v", want, actions)
			}
		}
		browser.ok(204, "DELETE", "/v1/me", obj{"password": password, "code": recovery[2]})
		reader.fails(401, "unauthorized", "GET", "/v1/datasets", nil)
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			left := 0
			_ = filepath.WalkDir(filepath.Join(data, "segments"), func(_ string, d fs.DirEntry, err error) error {
				if err == nil && d.Type().IsRegular() {
					left++
				}
				return nil
			})
			if left == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d segment files are left after the account is gone", left)
			}
		}
		s.stop(syscall.SIGTERM)
	})
}

type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

func useMCP(t *testing.T, s *server, token string, readOnly bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: s.origin + "/mcp", HTTPClient: &http.Client{Transport: bearer{token, s.http.Transport}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	for _, want := range []string{"overview", "query", "get_fields", "find_patterns", "compare_periods", "get_surrounding", "get_trace", "lql_reference"} {
		if !slices.Contains(names, want) {
			t.Errorf("no tool %s in %v", want, names)
		}
	}
	if slices.Contains(names, "delete_monitor") == readOnly {
		t.Errorf("read only: %v, tools: %v", readOnly, names)
	}
	call := func(name string, args obj) string {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		text := ""
		for _, c := range res.Content {
			if c, ok := c.(*mcp.TextContent); ok {
				text += c.Text
			}
		}
		if res.IsError {
			t.Fatalf("%s: %s", name, text)
		}
		return text
	}
	if text := call("overview", obj{}); !strings.Contains(text, "web") || !strings.Contains(text, "Worker errors") {
		t.Errorf("overview:\n%s", text)
	}
	if text := call("query", obj{"query": `['web'] | where message has "payment" | project message, http.status`}); !strings.Contains(text, "payment failed") || !strings.Contains(text, "502") {
		t.Errorf("query:\n%s", text)
	}
	if text := call("find_patterns", obj{"dataset": "web"}); !strings.Contains(text, "done for user") {
		t.Errorf("find_patterns:\n%s", text)
	}
	call("lql_reference", obj{})
}

// connectApp goes through OAuth like a new MCP client: discovery, registration, consent, PKCE.
func connectApp(t *testing.T, s *server, browser *caller) (accessToken string) {
	app := &caller{s: s}
	a := app.send("POST", "/mcp", []byte(`{}`))
	m := regexp.MustCompile(`resource_metadata="([^"]+)"`).FindStringSubmatch(a.header.Get("WWW-Authenticate"))
	if a.status != 401 || m == nil {
		t.Fatalf("%d %v", a.status, a.header)
	}
	meta := app.ok(200, "GET", strings.TrimPrefix(m[1], s.origin), nil)
	if meta["resource"] != s.origin+"/mcp" || meta["authorization_servers"].([]any)[0] != s.origin {
		t.Fatalf("%v", meta)
	}
	as := app.ok(200, "GET", "/.well-known/oauth-authorization-server", nil)
	local := func(key string) string { return strings.TrimPrefix(as[key].(string), s.origin) }
	const redirect = "http://127.0.0.1:7777/callback"
	client := app.ok(201, "POST", local("registration_endpoint"), obj{"client_name": "Test agent", "redirect_uris": []string{redirect}})["client_id"].(string)
	verifier := strings.Repeat("v3rifier", 6)
	sum := sha256.Sum256([]byte(verifier))
	ask := url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {redirect}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"scope": {"query"}, "state": {"st4te"}, "resource": {s.origin + "/mcp"}}
	a = app.send("GET", local("authorization_endpoint")+"?"+ask.Encode(), nil)
	consent, _ := url.Parse(a.header.Get("Location"))
	if a.status/100 != 3 || consent.Path != "/oauth/consent" {
		t.Fatalf("%d %v", a.status, a.header)
	}
	path := "/v1/oauth/requests/" + consent.Query().Get("request")
	if q := browser.ok(200, "GET", path, nil); q["client_name"] != "Test agent" || q["redirect_host"] == "" {
		t.Errorf("%v", q)
	}
	back, _ := url.Parse(browser.ok(200, "POST", path, obj{"approve": true, "scopes": []string{"query"}})["redirect_to"].(string))
	if !strings.HasPrefix(back.String(), redirect) || back.Query().Get("state") != "st4te" {
		t.Fatalf("%v", back)
	}
	token := func(v url.Values) answer {
		v.Set("client_id", client)
		return app.send("POST", local("token_endpoint"), []byte(v.Encode()), "Content-Type", "application/x-www-form-urlencoded")
	}
	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {back.Query().Get("code")}, "redirect_uri": {redirect}, "code_verifier": {verifier}}
	a = token(exchange)
	if a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	a = token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {a.json(t)["refresh_token"].(string)}})
	if a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	return a.json(t)["access_token"].(string)
}
