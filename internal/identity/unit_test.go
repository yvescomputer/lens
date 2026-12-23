package identity

import (
	"context"
	"encoding/base64"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"
)

func TestTOTPVectors(t *testing.T) {
	secret := []byte("12345678901234567890") // RFC 6238, appendix B, last six digits
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130"} {
		if got := totpCode(secret, at/totpPeriod); got != want {
			t.Errorf("at %d: %s, want %s", at, got, want)
		}
	}
	now := time.Unix(1234567890, 0)
	at := now.Unix() / totpPeriod
	for d := int64(-3); d <= 3; d++ {
		step, ok := totpStep(secret, totpCode(secret, at+d), now)
		if want := d >= -1 && d <= 1; ok != want || (ok && step != at+d) {
			t.Errorf("drift %d: %v", d, ok)
		}
	}
}

// Vectors from the AWS Signature Version 4 test suite.
func TestSigV4Vectors(t *testing.T) {
	cred := awsCredentials{accessKey: "AKIDEXAMPLE", secretKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"}
	at := time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)
	for _, v := range []struct{ method, url, contentType, body, signature string }{
		{"GET", "https://example.amazonaws.com/", "", "", "5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"},
		{"GET", "https://example.amazonaws.com/?Param2=value2&Param1=value1", "", "", "b97d918cfa904a5beff61c982a1b6f458b799221646efd99d3219ec94cdf2500"},
		{"POST", "https://example.amazonaws.com/", "application/x-www-form-urlencoded", "Param1=value1", "ff11897932ad3f4e8b18135d722051e5ac45fc38421b1da7b9d196a0fe09473a"},
	} {
		r, err := http.NewRequest(v.method, v.url, strings.NewReader(v.body))
		if err != nil {
			t.Fatal(err)
		}
		if v.contentType != "" {
			r.Header.Set("Content-Type", v.contentType)
		}
		signV4(r, []byte(v.body), cred, "us-east-1", "service", at)
		if h := r.Header.Get("Authorization"); !strings.HasSuffix(h, "Signature="+v.signature) || !strings.HasPrefix(h, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=") {
			t.Errorf("%s %s: %s", v.method, v.url, h)
		}
	}
}

func TestPasswordHash(t *testing.T) {
	h := newHasher([]byte("pepper"), defaultArgon)
	enc, err := h.hash(t.Context(), password)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Errorf("parameters: %s", enc)
	}
	if ok, old, err := h.verify(t.Context(), enc, password); !ok || old || err != nil {
		t.Error("the right password was refused")
	}
	for name, x := range map[string][2]string{"wrong": {enc, password2}, "empty hash": {"", password}, "damaged": {enc[:20], password}} {
		if ok, _, _ := h.verify(t.Context(), x[0], x[1]); ok {
			t.Errorf("%s was accepted", name)
		}
	}
	// Without the pepper a stolen database cannot even be attacked.
	if ok, _, _ := newHasher([]byte("other"), defaultArgon).verify(t.Context(), enc, password); ok {
		t.Error("works without the pepper")
	}
	p, salt, key, _ := parseHash(enc)
	if string(argon2.IDKey([]byte(password), salt, p.time, p.memoryKiB, p.threads, 32)) == string(key) {
		t.Error("the pepper is not used")
	}
	cheap := newHasher([]byte("pepper"), argonParams{memoryKiB: 64, time: 1, threads: 1})
	if ok, old, _ := cheap.verify(t.Context(), enc, password); !ok || !old {
		t.Error("a hash with other parameters must verify and be marked for an update")
	}
}

func TestOldHashIsUpgradedAtLogin(t *testing.T) {
	e := newEnv(t)
	_, id, _ := e.user("ada@example.com")
	e.s.passwords.params = argonParams{memoryKiB: 128, time: 1, threads: 1}
	c := e.browser()
	c.do("POST", "/v1/auth/login", obj{"email": "ada@example.com", "password": password}).is(200)
	var enc string
	if err := e.s.db.QueryRow(`SELECT password_hash FROM users WHERE id=?`, id).Scan(&enc); err != nil || !strings.Contains(enc, "m=128") {
		t.Errorf("%s %v", enc, err)
	}
	c.do("GET", "/v1/me", nil).is(200)
}

func TestHasherCapsParallelRuns(t *testing.T) {
	h := newHasher(nil, argonParams{memoryKiB: 64, time: 1, threads: 1})
	var running, most atomic.Int32
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			_ = h.run(context.Background(), func() {
				n := running.Add(1)
				for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
				}
				time.Sleep(time.Millisecond)
				running.Add(-1)
			})
		})
	}
	wg.Wait()
	if got := int(most.Load()); got > cap(h.slots) || (got < 2 && runtime.GOMAXPROCS(0) > 1) {
		t.Errorf("%d at once, the cap is %d", got, cap(h.slots))
	}
	// A full queue answers at once instead of piling up.
	release := make(chan struct{})
	for range cap(h.queue) {
		wg.Go(func() { _ = h.run(context.Background(), func() { <-release }) })
	}
	for len(h.queue) < cap(h.queue) {
		runtime.Gosched()
	}
	if err := h.run(context.Background(), func() {}); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("got %v", err)
	}
	close(release)
	wg.Wait()
}

func TestCommonPasswords(t *testing.T) {
	if len(commonHashes)%5 != 0 || len(commonHashes) < 100_000 {
		t.Fatalf("the list has %d bytes", len(commonHashes))
	}
	for _, p := range []string{"passwordpassword", "qwertyuiopasdf", "1234567890123", "Password2026!!!", "123Welcome2026"} {
		if checkNewPassword(p, "") == nil {
			t.Errorf("%s was accepted", p)
		}
	}
	for _, p := range []string{password, password2, "Zürich träumt lila", "k7#Qw!z9Lp@2"} {
		if err := checkNewPassword(p, "ada@example.com"); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(0, 0)
	l := newLimiter(func() time.Time { return now })
	p := policy{free: 3, base: time.Second, max: 10 * time.Second, forget: time.Minute}
	take := func(key string) time.Duration {
		if _, err := l.take(limitKey{key, p}); err != nil {
			return err.(*throttled).wait
		}
		return 0
	}
	for range 3 {
		if take("a") != 0 {
			t.Fatal("free attempts must not wait")
		}
	}
	for _, want := range []time.Duration{1, 2, 4, 8, 10, 10} {
		// Attempts while waiting are refused but do not extend the wait.
		for range 5 {
			if got := take("a"); got != want*time.Second {
				t.Fatalf("wait %v, want %v", got, want*time.Second)
			}
		}
		if take("b"+want.String()) != 0 {
			t.Fatal("another key waits too")
		}
		now = now.Add(want * time.Second)
		if take("a") != 0 {
			t.Fatal("still refused after the wait")
		}
	}
	now = now.Add(time.Minute + time.Second)
	for range 3 {
		if take("a") != 0 {
			t.Fatal("the count was not forgotten")
		}
	}
	now = now.Add(time.Hour)
	l.sweep()
	if len(l.m) != 0 {
		t.Errorf("%d buckets left", len(l.m))
	}
	for range 100 {
		undo, err := l.take(limitKey{"c", p})
		if err != nil {
			t.Fatal("undone attempts count")
		}
		undo()
	}
}

func TestSecrets(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		s := newSecret(prefixAPIToken)
		raw, err := base64.RawURLEncoding.DecodeString(s[len(prefixAPIToken):])
		if err != nil || len(raw) != 32 || len(s) != 48 || seen[s] {
			t.Fatalf("%q %v", s, err)
		}
		seen[s] = true
	}
}

func TestConfigIsChecked(t *testing.T) {
	good := newEnv(t).s.cfg
	for name, change := range map[string]func(*Config){
		"plain http":     func(c *Config) { c.Origin = "http://lens.example.com" },
		"path in origin": func(c *Config) { c.Origin = "https://lens.example.com/x" },
		"sign-up mode":   func(c *Config) { c.Signups = "maybe" },
		"mail mode":      func(c *Config) { c.MailMode = "" },
		"no sender": func(c *Config) {
			c.MailMode = "ses"
			c.AWSRegion = "eu-west-1"
			c.AWSAccessKeyID = "a"
			c.AWSSecretAccessKey = "b"
		},
		"region": func(c *Config) {
			c.MailMode = "ses"
			c.MailFrom = "lens@example.com"
			c.AWSRegion = "evil.example/"
			c.AWSAccessKeyID = "a"
			c.AWSSecretAccessKey = "b"
		},
		"proxy":       func(c *Config) { c.TrustedProxies = []string{"proxy.example.com"} },
		"no database": func(c *Config) { c.DB = nil },
	} {
		cfg := good
		change(&cfg)
		if s, err := New(cfg); err == nil {
			s.Close()
			t.Errorf("%s was accepted", name)
		}
	}
	good.Origin = "http://localhost:8080/"
	s, err := New(good)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}
