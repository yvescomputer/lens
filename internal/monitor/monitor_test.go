package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/store"
)

type fakeEngine struct {
	core.Engine
	mu      sync.Mutex
	rows    [][]any
	err     error
	last    core.QueryRequest
	queries int
	hook    func()
}

func (e *fakeEngine) Query(ctx context.Context, req core.QueryRequest) (*core.QueryResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.last = req
	e.queries++
	if e.hook != nil {
		e.hook()
	}
	if _, err := req.Resolve(ctx, "web"); err != nil {
		return nil, err
	}
	return &core.QueryResult{Rows: e.rows, Warnings: []string{"No event has the field a."}}, e.err
}

func (e *fakeEngine) set(rows [][]any, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rows, e.err = rows, err
}

type fakeIdentity struct {
	core.Identity
	mu      sync.Mutex
	members []string
	mails   []core.Mail
	err     error
}

func (f *fakeIdentity) SendMail(_ context.Context, m core.Mail) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mails = append(f.mails, m)
	return f.err
}
func (f *fakeIdentity) OrgEmails(context.Context, string) ([]string, error) { return f.members, nil }
func (f *fakeIdentity) MemberEmail(context.Context, string, string) (string, error) {
	return "", nil
}

type sealer struct{}

func (sealer) Seal(c string, b []byte) ([]byte, error) { return append([]byte(c+"|"), b...), nil }
func (sealer) Open(c string, b []byte) ([]byte, error) {
	if s, ok := strings.CutPrefix(string(b), c+"|"); ok {
		return []byte(s), nil
	}
	return nil, errors.New("wrong context")
}

type rig struct {
	*Service
	t        *testing.T
	engine   *fakeEngine
	identity *fakeIdentity
	clock    time.Time
	hits     []*http.Request
	bodies   [][]byte
	status   []int // answers of the webhook, the last one repeats
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newRig(t *testing.T) *rig {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	g := &rig{t: t, engine: &fakeEngine{rows: [][]any{{int64(0)}}}, identity: &fakeIdentity{members: []string{"ada@example.com", "bob@example.com"}},
		clock: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC), status: []int{200}}
	g.Service, err = New(Deps{DB: db, Engine: g.engine, Identity: g.identity, Sealer: sealer{}, SecretKey: []byte("key"), Origin: "https://lens.example.com",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return g.clock },
		Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			body, _ := io.ReadAll(r.Body)
			g.hits, g.bodies = append(g.hits, r), append(g.bodies, body)
			w := httptest.NewRecorder()
			w.WriteHeader(g.status[min(len(g.hits), len(g.status))-1])
			return w.Result(), nil
		})})
	if err != nil {
		t.Fatal(err)
	}
	g.retryWait = time.Millisecond
	g.SetResolver(func(org string) core.Resolver {
		return func(_ context.Context, name string) (core.DatasetRef, error) {
			return core.DatasetRef{OrgID: org, ID: "ds_1", Name: name}, nil
		}
	})
	return g
}

func (g *rig) create(change func(*Input)) *Monitor {
	g.t.Helper()
	in := Input{Name: "errors", Query: "['web'] | where level == \"error\"", Threshold: 10, Notify: Notify{Emails: []string{"ada@example.com"}, Webhook: "https://hooks.example.com/secret-path"}}
	if change != nil {
		change(&in)
	}
	m, err := g.Create(context.Background(), "org_a", "web", in)
	if err != nil {
		g.t.Fatal(err)
	}
	return m
}

// step moves the clock past the next check, runs the scheduler and returns the monitor.
func (g *rig) step(id string, after time.Duration, value any) *Monitor {
	g.t.Helper()
	g.clock = g.clock.Add(after)
	g.engine.set([][]any{{value}}, nil)
	if err := g.runDue(context.Background()); err != nil {
		g.t.Fatal(err)
	}
	m, err := g.Get(context.Background(), "org_a", id)
	if err != nil {
		g.t.Fatal(err)
	}
	return m
}

// runDue starts what is due and waits for it.
func (g *rig) runDue(ctx context.Context) error {
	err := g.startDue(ctx)
	g.running.Wait()
	return err
}

func (g *rig) subjects() []string {
	var out []string
	for _, m := range g.identity.mails {
		out = append(out, m.Subject)
	}
	return out
}

func code(err error) string {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func TestNotifiesOnChangeOnly(t *testing.T) {
	g := newRig(t)
	m := g.create(nil)
	if m.State != StatePending {
		t.Fatalf("new monitor is %s", m.State)
	}
	for _, s := range []struct {
		value int64
		state string
		mails int
	}{
		{3, StateOK, 0}, {11, StateFiring, 1}, {50, StateFiring, 1}, {12, StateFiring, 1}, {10, StateOK, 2}, {0, StateOK, 2},
	} {
		got := g.step(m.ID, time.Minute, s.value)
		if got.State != s.state || *got.LastValue != float64(s.value) || len(g.identity.mails) != s.mails || len(g.hits) != s.mails {
			t.Fatalf("value %d: state %s value %v, %d mails, %d webhooks", s.value, got.State, *got.LastValue, len(g.identity.mails), len(g.hits))
		}
	}
	if got := g.subjects(); !slices.Equal(got, []string{"Firing: errors", "Recovered: errors"}) {
		t.Error(got)
	}
	if url := g.identity.mails[0].URL; url != "https://lens.example.com/app/monitors/"+m.ID+"?org="+m.OrgID {
		t.Error(url)
	}
	h, err := g.History(context.Background(), m.ID)
	if err != nil || len(h) != 6 || !h[1].Notified || h[0].Notified || h[0].State != StateOK || !h[0].Time.After(h[1].Time) {
		t.Errorf("history %+v %v", h, err)
	}
}

func TestFlappingOpensOneAlert(t *testing.T) {
	g := newRig(t)
	m := g.create(nil)
	for range 5 { // up and down every minute
		g.step(m.ID, time.Minute, int64(20))
		g.step(m.ID, time.Minute, int64(0))
	}
	if got := g.subjects(); !slices.Equal(got, []string{"Firing: errors", "Recovered: errors"}) {
		t.Fatal(got)
	}
	// It still fires once the quiet period is over, so the alert is late and not lost.
	g.step(m.ID, time.Minute, int64(20))
	for range 10 {
		g.step(m.ID, time.Minute, int64(20))
	}
	if n := len(g.identity.mails); n != 3 {
		t.Errorf("%d mails: %v", n, g.subjects())
	}
}

func TestRepeat(t *testing.T) {
	for _, repeat := range []bool{false, true} {
		g := newRig(t)
		m := g.create(func(in *Input) { in.Notify.Repeat = repeat })
		for range 50 {
			g.step(m.ID, time.Hour, int64(20))
		}
		want := []string{"Firing: errors"}
		if repeat {
			want = append(want, "Still firing: errors", "Still firing: errors")
		}
		if got := g.subjects(); !slices.Equal(got, want) {
			t.Errorf("repeat %v: %v", repeat, got)
		}
	}
}

func TestErrorsNeitherAlertNorRecover(t *testing.T) {
	g := newRig(t)
	m := g.create(nil)
	g.step(m.ID, time.Minute, int64(20))
	g.clock = g.clock.Add(time.Minute)
	g.engine.set(nil, errors.New("disk path /secret broke"))
	_ = g.runDue(context.Background())
	got, _ := g.Get(context.Background(), "org_a", m.ID)
	if got.State != StateError || got.LastError != "The check failed on our side." || len(g.identity.mails) != 1 {
		t.Fatalf("%+v, %d mails", got, len(g.identity.mails))
	}
	if g.step(m.ID, time.Minute, int64(20)); len(g.identity.mails) != 1 {
		t.Error("told twice about one alert")
	}
	if g.step(m.ID, time.Minute, int64(0)); len(g.identity.mails) != 2 {
		t.Error("no recovery after an error in between")
	}
}

func TestEvaluate(t *testing.T) {
	g := newRig(t)
	m := &Monitor{Query: "['web'] | where level == \"error\"", Window: "5m", OrgID: "org_a"}
	ctx := context.Background()
	if _, _, err := g.evaluate(ctx, m); err != nil || !strings.HasSuffix(g.engine.last.Query, "| count") {
		t.Errorf("a plain query is counted: %q %v", g.engine.last.Query, err)
	}
	if got := g.engine.last; got.End.Sub(got.Start) != 5*time.Minute || !got.End.Equal(g.clock) {
		t.Errorf("window %v to %v", got.Start, got.End)
	}
	m.Query = "['web'] | summarize avg(x) by service"
	for _, c := range []struct {
		rows [][]any
		want *float64
	}{
		{[][]any{{"a", 1.0}, {"b", 2.5}}, new(2.5)}, // first number of the last row
		{nil, new(0.0)},
		{[][]any{{"a", nil}}, nil},
		{[][]any{{"a", json.Number("7")}}, new(7.0)},
	} {
		g.engine.set(c.rows, nil)
		got, _, err := g.evaluate(ctx, m)
		if err != nil || (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%v: got %v, want %v, %v", c.rows, got, c.want, err)
		}
	}
	if strings.Contains(g.engine.last.Query, "| count") {
		t.Error("an aggregated query must not be counted")
	}
}

func TestOperators(t *testing.T) {
	for op, want := range map[string][3]bool{">": {false, false, true}, ">=": {false, true, true}, "<": {true, false, false}, "<=": {true, true, false}, "==": {false, true, false}} {
		for i, v := range []float64{1, 2, 3} {
			if breached(v, op, 2) != want[i] {
				t.Errorf("%v %s 2", v, op)
			}
		}
	}
}

func TestWebhook(t *testing.T) {
	g := newRig(t)
	m := g.create(func(in *Input) { in.Notify.Emails = nil })
	g.status = []int{500, 429, 204}
	g.step(m.ID, time.Minute, int64(20))
	if len(g.hits) != 3 {
		t.Fatalf("%d tries", len(g.hits))
	}
	sig := g.hits[2].Header.Get("X-Lens-Signature")
	if sig != Sign(m.WebhookSecret, g.clock, g.bodies[2]) || !strings.HasPrefix(m.WebhookSecret, "whsec_") || string(g.bodies[0]) != string(g.bodies[2]) {
		t.Errorf("signature %q", sig)
	}
	var p payload
	if err := json.Unmarshal(g.bodies[0], &p); err != nil || p.Type != "monitor.firing" || *p.Value != 20 || p.Monitor.ID != m.ID || p.ID == "" || p.Text != "Firing: errors (value 20, threshold > 10)" {
		t.Errorf("%+v %v", p, err)
	}
	for _, status := range []int{400, 302} { // neither is tried again or followed
		g.hits, g.bodies, g.status = nil, nil, []int{status}
		m := g.create(func(in *Input) { in.Notify.Emails = nil })
		g.step(m.ID, time.Minute, int64(20))
		h, _ := g.History(context.Background(), m.ID)
		if len(g.hits) != 1 || !strings.HasPrefix(h[0].Error, "Notification failed: the webhook answered") || strings.Contains(h[0].Error, "secret-path") {
			t.Errorf("%d: %d tries, %+v", status, len(g.hits), h[0])
		}
	}
}

func TestWebhookStaysPublic(t *testing.T) {
	inside := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("reached a private address") }))
	defer inside.Close()
	g := newRig(t)
	g.client.Transport = safeTransport()
	for _, url := range []string{inside.URL, strings.Replace(inside.URL, "127.0.0.1", "localhost", 1), strings.Replace(inside.URL, "127.0.0.1", "[::ffff:127.0.0.1]", 1), "https://169.254.169.254/latest/meta-data", "https://[::1]:1/", "https://0.0.0.0:1/"} {
		m := &Monitor{ID: "mon_1", Notify: Notify{Webhook: url}}
		if err := g.sendWebhook(context.Background(), m, kindTest, nil); !errors.Is(err, errNotPublic) {
			t.Errorf("%s: %v", url, err)
		}
	}
	// 127.0.0.1 as one number. Some resolvers accept it and the address check stops it, others say there is no such host.
	number := strings.Replace(inside.URL, "127.0.0.1", "2130706433", 1)
	if err := g.sendWebhook(context.Background(), &Monitor{ID: "mon_1", Notify: Notify{Webhook: number}}, kindTest, nil); err == nil {
		t.Errorf("%s was accepted", number)
	}
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700:4700::1111": true, "10.1.2.3": false, "100.64.0.1": false, "172.31.0.1": false, "192.168.1.1": false, "::ffff:10.0.0.1": false,
		"fe80::1": false, "fc00::1": false, "ff02::1": false, "64:ff9b::a00:1": false, "2002:a00:1::": false, "2001:0:1::": false, "::": false, "255.255.255.255": false,
	} {
		if public(netip.MustParseAddr(addr)) != want {
			t.Errorf("public(%s) != %v", addr, want)
		}
	}
}

func TestMailRules(t *testing.T) {
	g := newRig(t)
	m := g.create(func(in *Input) { in.Notify.Emails = []string{"ada@example.com", "BOB@example.com", "bob@example.com"} })
	if !slices.Equal(m.Notify.Emails, []string{"ada@example.com", "bob@example.com"}) {
		t.Fatal(m.Notify.Emails)
	}
	g.identity.members = []string{"ada@example.com"} // bob left
	g.step(m.ID, time.Minute, int64(20))
	if len(g.identity.mails) != 1 || g.identity.mails[0].To != "ada@example.com" {
		t.Fatalf("%v", g.identity.mails)
	}
	for range mailsPerHour + 5 {
		_ = g.notify(context.Background(), m, kindTest, nil)
	}
	if n := len(g.identity.mails); n != mailsPerHour {
		t.Errorf("%d mails in an hour", n)
	}
	g.clock = g.clock.Add(time.Hour)
	if err := g.notify(context.Background(), m, kindTest, nil); err != nil {
		t.Errorf("the limit does not end: %v", err)
	}
}

func TestEditDuringCheckWins(t *testing.T) {
	g := newRig(t)
	m := g.create(nil)
	g.clock = g.clock.Add(time.Minute)
	due, err := g.load(context.Background(), `WHERE id=?`, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Update(context.Background(), "org_a", m.ID, "", Patch{Threshold: new(100.0)}); err != nil {
		t.Fatal(err)
	}
	g.engine.set([][]any{{int64(20)}}, nil)
	if send, err := g.run(context.Background(), due[0]); err != nil || send != nil {
		t.Fatal("notified", err)
	}
	got, _ := g.Get(context.Background(), "org_a", m.ID)
	if got.State != StatePending || len(g.identity.mails) != 0 {
		t.Errorf("an outdated check counted: %s, %d mails", got.State, len(g.identity.mails))
	}
}

func TestUpdate(t *testing.T) {
	g := newRig(t)
	m := g.create(nil)
	g.step(m.ID, time.Minute, int64(20))
	got, err := g.Update(context.Background(), "org_a", m.ID, "", Patch{Name: new("renamed")})
	if err != nil || got.State != StateFiring || got.Name != "renamed" {
		t.Fatalf("a new name must keep the state: %+v %v", got, err)
	}
	got, err = g.Update(context.Background(), "org_a", m.ID, "", Patch{Enabled: new(false)})
	if err != nil || got.State != StatePending || got.Enabled {
		t.Fatalf("%+v %v", got, err)
	}
	before := g.engine.queries
	if g.step(m.ID, time.Hour, int64(20)); g.engine.queries != before {
		t.Error("a disabled monitor was checked")
	}
	if got, err := g.Update(context.Background(), "org_b", m.ID, "", Patch{Name: new("x")}); got != nil || err != nil {
		t.Errorf("another org changed it: %v %v", got, err)
	}
}

func TestValidation(t *testing.T) {
	g := newRig(t)
	for want, change := range map[string]func(*Input){
		"invalid_name":      func(in *Input) { in.Name = " " },
		"invalid_window":    func(in *Input) { in.Window = "31d" },
		"invalid_interval":  func(in *Input) { in.Interval = "30s" },
		"invalid_op":        func(in *Input) { in.Op = "!=" },
		"invalid_emails":    func(in *Input) { in.Notify.Emails = []string{"stranger@example.com"} },
		"invalid_webhook":   func(in *Input) { in.Notify.Webhook = "http://example.com/x" },
		"dataset_not_found": func(*Input) { g.engine.set(nil, core.Errorf(404, "dataset_not_found", "x", "")) },
	} {
		in := Input{Name: "a", Query: "['web']"}
		change(&in)
		if _, err := g.Create(context.Background(), "org_a", "web", in); code(err) != want {
			t.Errorf("want %s, got %v", want, err)
		}
		g.engine.set([][]any{{int64(0)}}, nil)
	}
	for _, url := range []string{"https://user:pw@example.com/", "https:///x", "ftp://example.com", "https://example.com/#f", "javascript:alert(1)"} {
		if validWebhook(url) == nil {
			t.Errorf("%s accepted", url)
		}
	}
	for range maxPerOrg {
		g.create(nil)
	}
	if _, err := g.Create(context.Background(), "org_a", "web", Input{Name: "a", Query: "['web']"}); code(err) != "limit_reached" {
		t.Error(err)
	}
}

func TestNotifySettingsAreSealed(t *testing.T) {
	g := newRig(t)
	m := g.create(nil)
	var raw []byte
	if err := g.db.QueryRow(`SELECT notify FROM monitors WHERE id=?`, m.ID).Scan(&raw); err != nil || !strings.HasPrefix(string(raw), "monitor/"+m.ID+"/notify|") {
		t.Errorf("%q %v", raw, err)
	}
}

func TestNotificationTest(t *testing.T) {
	g := newRig(t)
	m := g.create(nil)
	res, err := g.TestNotify(context.Background(), m)
	if err != nil || res.State != StateOK || len(res.Warnings) != 1 || !slices.Equal(g.subjects(), []string{"Test: errors"}) {
		t.Fatalf("%+v %v %v", res, err, g.subjects())
	}
	if got, _ := g.Get(context.Background(), "org_a", m.ID); got.State != StatePending {
		t.Error("a test changed the state")
	}
	g.identity.err = errors.New("smtp password wrong")
	if _, err := g.TestNotify(context.Background(), m); code(err) != "notification_failed" || strings.Contains(err.Error(), "password") {
		t.Error(err)
	}
	m.Notify = Notify{}
	if _, err := g.TestNotify(context.Background(), m); code(err) != "invalid_notify" {
		t.Error(err)
	}
}

func TestJitterAndHistoryLimit(t *testing.T) {
	g := newRig(t)
	m := g.create(nil)
	seen := map[time.Time]bool{}
	for range 100 {
		next := g.nextCheck(m, g.clock)
		if d := next.Sub(g.clock); d <= 54*time.Second-1 || d > time.Minute {
			t.Fatal(d)
		}
		seen[next] = true
	}
	if len(seen) < 50 {
		t.Error("checks are not spread")
	}
	for i := range historyKept + 20 {
		if _, err := g.db.Exec(`INSERT INTO monitor_checks VALUES (?,?,?,?,?,?)`, m.ID, i, StateOK, 0, "", 0); err != nil {
			t.Fatal(err)
		}
	}
	g.step(m.ID, time.Minute, int64(1))
	var n int
	_ = g.db.QueryRow(`SELECT count(*) FROM monitor_checks`).Scan(&n)
	if n != historyKept+1 && n != historyKept {
		t.Errorf("%d checks kept", n)
	}
	if err := g.DeleteOrg(context.Background(), "org_a"); err != nil {
		t.Fatal(err)
	}
	if _ = g.db.QueryRow(`SELECT count(*) FROM monitor_checks`).Scan(&n); n != 0 {
		t.Errorf("%d checks left after the org is gone", n)
	}
}

func TestRunStops(t *testing.T) {
	g := newRig(t)
	g.create(nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run does not stop")
	}
}
