package identity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func newSES(t *testing.T, fn roundTrip) *env {
	e := newEnv(t, func(c *Config) {
		c.MailMode, c.MailFrom, c.AWSRegion, c.SESConfigurationSet = "ses", "Lens <lens@example.com>", "eu-west-1", "lens"
		c.AWSAccessKeyID, c.AWSSecretAccessKey = "AKIDEXAMPLE", "secret-key"
		c.HTTPClient = &http.Client{Transport: fn}
	})
	e.s.transport = e.s.ses
	return e
}

func (e *env) queued() int { return e.count(`SELECT count(*) FROM mail_queue`) }

func TestSES(t *testing.T) {
	var got *http.Request
	var body []byte
	e := newSES(t, func(r *http.Request) (*http.Response, error) {
		got = r
		body, _ = io.ReadAll(r.Body)
		return answer(200, `{"MessageId":"1"}`), nil
	})
	m := core.Mail{To: "ada@example.com", Subject: "482913 is\r\nBcc: x", Heading: "Hello <b>", Body: []string{"One & two"}, Code: "482913", Button: "Go", URL: testOrigin + "/verify?email=a&code=1"}
	if err := e.s.SendMail(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	e.mails()
	if got == nil || got.URL.String() != "https://email.eu-west-1.amazonaws.com/v2/email/outbound-emails" || !strings.Contains(got.Header.Get("Authorization"), "/eu-west-1/ses/aws4_request") {
		t.Fatalf("%+v", got)
	}
	var req struct {
		FromEmailAddress, ConfigurationSetName string
		Destination                            struct{ ToAddresses []string }
		Content                                struct {
			Simple struct {
				Subject struct{ Data, Charset string }
				Body    struct {
					Text, Html struct{ Data, Charset string }
				}
			}
		}
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil {
		t.Fatal(err)
	}
	s := req.Content.Simple
	if req.FromEmailAddress != "Lens <lens@example.com>" || req.ConfigurationSetName != "lens" || req.Destination.ToAddresses[0] != "ada@example.com" {
		t.Errorf("%+v", req)
	}
	if strings.ContainsAny(s.Subject.Data, "\r\n") {
		t.Error("line break in the subject")
	}
	for _, want := range []string{"Hello <b>", "One & two", "482913", testOrigin + "/verify?email=a&code=1"} {
		if !strings.Contains(s.Body.Text.Data, want) {
			t.Errorf("text part without %q: %s", want, s.Body.Text.Data)
		}
	}
	if !strings.Contains(s.Body.Html.Data, "Hello &lt;b&gt;") || strings.Contains(s.Body.Html.Data, "Hello <b>") || !strings.Contains(s.Body.Html.Data, "482913") {
		t.Error("the HTML part is wrong or not escaped")
	}
	if strings.Contains(s.Body.Html.Data, "<img") || strings.Contains(s.Body.Html.Data, "url(") {
		t.Error("the mail loads something remote")
	}
	if e.queued() != 0 {
		t.Error("the mail is still queued")
	}
}

func TestMailRetries(t *testing.T) {
	tries, status := 0, 500
	e := newSES(t, func(*http.Request) (*http.Response, error) {
		tries++
		if status == 0 {
			return nil, errors.New("connection reset")
		}
		return answer(status, "no"), nil
	})
	send := func() {
		t.Helper()
		if err := e.s.SendMail(t.Context(), core.Mail{To: "ada@example.com", Subject: "s", Heading: "h"}); err != nil {
			t.Fatal(err)
		}
	}
	send()
	e.mails()
	e.mails() // not due yet
	if tries != 1 || e.queued() != 1 {
		t.Fatalf("%d tries, %d queued", tries, e.queued())
	}
	for _, s := range []int{429, 403, 0, 200} {
		status = s
		e.pass(time.Hour)
		e.mails()
	}
	if tries != 5 || e.queued() != 0 {
		t.Fatalf("%d tries, %d queued", tries, e.queued())
	}
	status = 400 // SES will never take it
	send()
	e.mails()
	if tries != 6 || e.queued() != 0 {
		t.Errorf("%d tries, %d queued", tries, e.queued())
	}
	status = 500
	send()
	e.pass(mailLifetime + time.Second)
	e.mails()
	if tries != 6 || e.queued() != 0 {
		t.Errorf("a mail that is a day old was sent: %d tries, %d queued", tries, e.queued())
	}
}

func TestQueuedMailIsEncrypted(t *testing.T) {
	e := newEnv(t)
	e.browser().do("POST", "/v1/auth/signup", signupBody("ada@example.com")).is(202)
	e.s.bg.Wait()
	var sealed []byte
	if err := e.s.db.QueryRow(`SELECT sealed FROM mail_queue`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("ada@example.com")) || bytes.Contains(sealed, []byte("Lens")) {
		t.Error("readable mail in the database")
	}
}

func TestMailLinksStayOnHTTPS(t *testing.T) {
	e := newEnv(t)
	for _, u := range []string{"javascript:alert(1)", "http://evil.example/", testOrigin[:len(testOrigin)-1]} {
		err := e.s.SendMail(t.Context(), core.Mail{To: "ada@example.com", Subject: "s", URL: u})
		if strings.HasPrefix(u, "https://") != (err == nil) {
			t.Errorf("%s: %v", u, err)
		}
	}
	if err := e.s.SendMail(t.Context(), core.Mail{To: "ada@example.com, eve@example.com"}); err == nil {
		t.Error("two recipients in one address")
	}
}

func TestLogMode(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	defer slog.SetDefault(old)
	if err := logMail(context.Background(), core.Mail{To: "ada@example.com", Subject: "482913 is your Lens code", Code: "482913"}); err != nil || !strings.Contains(buf.String(), `"code":"482913"`) {
		t.Errorf("%s %v", buf.String(), err)
	}
}

// The loops that New starts deliver without help.
func TestWorkers(t *testing.T) {
	e := newEnv(t)
	cfg := e.s.cfg
	cfg.Now = nil
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SendMail(t.Context(), core.Mail{To: "ada@example.com", Subject: "s"}); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		if e.queued() == 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Error("the mail was not delivered")
}

// LENS_MAIL_PREVIEW=dir writes sample mails for a look in a browser.
func TestMailPreview(t *testing.T) {
	dir := os.Getenv("LENS_MAIL_PREVIEW")
	if dir == "" {
		t.Skip("LENS_MAIL_PREVIEW is not set")
	}
	e := newEnv(t)
	for name, m := range map[string]core.Mail{
		"code.html": {Subject: "482913 is your Lens code", Heading: "Confirm your email address", Body: []string{"Enter this code to finish signing up for Lens. It works for 15 minutes."},
			Code: "482913", Button: "Confirm address", URL: testOrigin + "/verify?code=482913&email=ada%40example.com", Footer: "If you did not sign up, ignore this mail and do not share the code. No account is created without it."},
		"alert.html": {Subject: "New sign-in to Lens", Heading: "New sign-in to your account", Body: []string{"Someone signed in to your Lens account from a device we have not seen before.",
			"Time: 1 March 2027, 12:00 UTC", "App: Browser, Firefox on Linux", "IP address: 203.0.113.7"}, Button: "Review sessions", URL: testOrigin + "/app/settings/security"},
		// A long word must break, or the whole mail is wider than a phone.
		"long.html": {Subject: "Firing: Checkout", Heading: "Checkout is firing", Body: []string{`Query: where path == "/v1/organizations/checkout/payment_intents/confirm?idempotency_key=1"`},
			Button: "Open the monitor", URL: testOrigin + "/app/monitors/mon_1"},
	} {
		_, html, err := e.s.render(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/"+name, []byte(html), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
