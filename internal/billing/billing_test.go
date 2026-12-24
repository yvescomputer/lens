package billing

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/store"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

type obj = map[string]any

// fakeStripe keeps the few objects that Lens touches and remembers every write.
type fakeStripe struct {
	mu       sync.Mutex
	subs     []obj
	products map[string]bool
	prices   []obj
	portals  []obj
	hooks    []obj
	writes   []string // "POST /v1/invoices"
	forms    []map[string][]string
	keys     map[string]obj // answers by Idempotency-Key
	decline  bool
	broken   string // path that answers 500
	n        int
}

func (f *fakeStripe) subscribe(plan, status string, created int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs = append(f.subs, obj{"id": fmt.Sprintf("sub_%d", created), "status": status, "created": created, "default_payment_method": "pm_1",
		"items": obj{"data": []obj{{"id": "si_1", "current_period_end": 1_800_000_000, "price": obj{"id": "price_" + plan, "metadata": obj{"lens_plan": plan}}}}}})
}

func (f *fakeStripe) set(field string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs[len(f.subs)-1][field] = v
}

func (f *fakeStripe) count(write string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, w := range f.writes {
		if w == write {
			n++
		}
	}
	return n
}

func (f *fakeStripe) last(write string) map[string][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.writes) - 1; i >= 0; i-- {
		if f.writes[i] == write {
			return f.forms[i]
		}
	}
	return nil
}

func (f *fakeStripe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	answer := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Header.Get("Authorization") != "Bearer rk_test" || r.Header.Get("Stripe-Version") == "" {
		answer(401, obj{"error": obj{"message": "no key"}})
		return
	}
	if f.broken != "" && strings.HasPrefix(r.URL.Path, f.broken) {
		answer(500, obj{"error": obj{"message": "broken"}})
		return
	}
	_ = r.ParseForm()
	if r.Method != "GET" {
		if key := r.Header.Get("Idempotency-Key"); key != "" {
			if old := f.keys[key]; old != nil {
				answer(200, old)
				return
			}
		}
		f.writes, f.forms = append(f.writes, r.Method+" "+r.URL.Path), append(f.forms, r.PostForm)
	}
	f.n++
	made := func(prefix string) {
		o := obj{"id": fmt.Sprintf("%s_%d", prefix, f.n), "url": fmt.Sprintf("https://stripe.example/%s_%d", prefix, f.n), "secret": "whsec_new"}
		if key := r.Header.Get("Idempotency-Key"); key != "" {
			f.keys[key] = o
		}
		answer(200, o)
	}
	switch p := r.URL.Path; {
	case r.Method == "GET" && p == "/v1/subscriptions":
		answer(200, obj{"data": f.subs})
	case r.Method == "GET" && strings.HasPrefix(p, "/v1/subscriptions/"):
		answer(200, f.subs[len(f.subs)-1])
	case r.Method == "POST" && strings.HasPrefix(p, "/v1/subscriptions/"):
		if f.decline {
			answer(402, obj{"error": obj{"type": "card_error", "message": "Your card was declined."}})
			return
		}
		plan := strings.TrimPrefix(r.PostForm.Get("items[0][price]"), "price_")
		f.subs[len(f.subs)-1]["items"] = obj{"data": []obj{{"id": "si_1", "current_period_end": 1_800_000_000, "price": obj{"id": "price_" + plan, "metadata": obj{"lens_plan": plan}}}}}
		answer(200, f.subs[len(f.subs)-1])
	case r.Method == "DELETE" && strings.HasPrefix(p, "/v1/subscriptions/"):
		f.subs[len(f.subs)-1]["status"] = "canceled"
		answer(200, obj{})
	case r.Method == "GET" && p == "/v1/prices":
		found := []obj{}
		for _, x := range f.prices {
			if x["lookup_key"] == r.Form.Get("lookup_keys[]") {
				found = append(found, x)
			}
		}
		answer(200, obj{"data": found})
	case p == "/v1/prices":
		var cents int64
		_, _ = fmt.Sscan(r.PostForm.Get("unit_amount"), &cents)
		plan := r.PostForm.Get("metadata[lens_plan]")
		f.prices = append(f.prices, obj{"id": "price_" + plan, "unit_amount": cents, "currency": "usd", "lookup_key": r.PostForm.Get("lookup_key"), "metadata": obj{"lens_plan": plan}})
		answer(200, obj{"id": "price_" + plan})
	case r.Method == "GET" && strings.HasPrefix(p, "/v1/products/"):
		if !f.products[strings.TrimPrefix(p, "/v1/products/")] {
			answer(404, obj{"error": obj{"code": "resource_missing"}})
			return
		}
		answer(200, obj{})
	case p == "/v1/products":
		f.products[r.PostForm.Get("id")] = true
		answer(200, obj{})
	case r.Method == "GET" && p == "/v1/billing_portal/configurations":
		answer(200, obj{"data": append([]obj{{"id": "bpc_of_another_product", "metadata": obj{}}}, f.portals...)})
	case p == "/v1/billing_portal/configurations":
		f.portals = append(f.portals, obj{"id": "bpc_lens", "metadata": obj{"app": "lens"}})
		answer(200, obj{"id": "bpc_lens"})
	case r.Method == "GET" && p == "/v1/webhook_endpoints":
		answer(200, obj{"data": f.hooks})
	case p == "/v1/webhook_endpoints":
		f.hooks = append(f.hooks, obj{"id": "we_1", "url": r.PostForm.Get("url")})
		made("we")
	default:
		made(strings.Split(strings.TrimPrefix(p, "/v1/"), "/")[0])
	}
}

type fakeIdentity struct {
	mu     sync.Mutex
	audits []string
	mails  []core.Mail
}

func (*fakeIdentity) Authenticate(r *http.Request) (*core.Principal, error) {
	who := r.Header.Get("Authorization")
	switch who {
	case "owner":
		return &core.Principal{Kind: "session", Name: "ada@example.com", OrgID: "org_a", Role: core.RoleOwner}, nil
	case "admin":
		return &core.Principal{Kind: "session", OrgID: "org_a", Role: core.RoleAdmin}, nil
	case "token":
		return &core.Principal{Kind: "token", OrgID: "org_a", Role: core.RoleOwner, Scopes: []string{core.ScopeManage}}, nil
	}
	return nil, core.Errorf(401, "unauthorized", "No.", "")
}
func (*fakeIdentity) Routes(*http.ServeMux) {}
func (f *fakeIdentity) Audit(_ context.Context, p *core.Principal, _ *http.Request, action, target string, _ map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audits = append(f.audits, action+" "+target)
}
func (f *fakeIdentity) SendMail(_ context.Context, m core.Mail) error {
	f.mails = append(f.mails, m)
	return nil
}
func (*fakeIdentity) MemberEmail(context.Context, string, string) (string, error) { return "", nil }
func (*fakeIdentity) OrgEmails(context.Context, string) ([]string, error) {
	return []string{"ada@example.com"}, nil
}

type env struct {
	*testing.T
	s       *Service
	stripe  *fakeStripe
	id      *fakeIdentity
	mux     *http.ServeMux
	now     time.Time
	used    map[string]int64 // by period
	changed int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	e := &env{T: t, stripe: &fakeStripe{products: map[string]bool{}, keys: map[string]obj{}}, id: &fakeIdentity{}, mux: http.NewServeMux(),
		now: time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC), used: map[string]int64{}}
	srv := httptest.NewServer(e.stripe)
	t.Cleanup(srv.Close)
	stripe := &Stripe{Key: "rk_test", BaseURL: srv.URL}
	if err := Setup(t.Context(), stripe, "https://lens.example.com", io.Discard); err != nil {
		t.Fatal(err)
	}
	e.s, err = New(Deps{DB: db, Identity: e.id, Stripe: stripe, WebhookSecret: "whsec_1", Origin: "https://lens.example.com",
		Usage:   func(_ context.Context, _, period string) (int64, error) { return e.used[period], nil },
		Changed: func(string) { e.changed++ }, Now: func() time.Time { return e.now }})
	if err != nil {
		t.Fatal(err)
	}
	e.s.Routes(e.mux)
	return e
}

func (e *env) do(who, method, path, body string, status int) obj {
	e.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", who)
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, r)
	if w.Code != status {
		e.Fatalf("%s %s %s: %d %s, want %d", who, method, path, w.Code, w.Body, status)
	}
	var out obj
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		e.Fatal(err)
	}
	return out
}

func (e *env) hook(body, secret string, at time.Time, status int) {
	e.Helper()
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.%s", at.Unix(), body)
	r := httptest.NewRequest("POST", "/v1/billing/webhook", strings.NewReader(body))
	r.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s,v1=%s", at.Unix(), strings.Repeat("00", 32), hex.EncodeToString(mac.Sum(nil))))
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, r)
	if w.Code != status {
		e.Fatalf("webhook: %d %s, want %d", w.Code, w.Body, status)
	}
}

func (e *env) limits() *core.Plan {
	e.Helper()
	p, err := e.s.Limits(e.Context(), "org_a")
	if err != nil {
		e.Fatal(err)
	}
	return p
}

// buy goes through checkout and has Stripe report the subscription.
func (e *env) buy(plan string) {
	e.Helper()
	e.do("owner", "POST", "/v1/billing/checkout", `{"plan":"`+plan+`"}`, 200)
	e.stripe.subscribe(plan, "active", e.now.Unix())
	a, err := e.s.account(e.Context(), "org_id", "org_a")
	if err != nil {
		e.Fatal(err)
	}
	e.hook(`{"type":"customer.subscription.created","data":{"object":{"customer":"`+a.customer+`"}}}`, "whsec_1", e.now, 200)
}

func (e *env) settle() {
	e.Helper()
	if err := e.s.settle(e.Context(), ""); err != nil {
		e.Fatal(err)
	}
}

func TestBuying(t *testing.T) {
	e := newEnv(t)
	if e.limits() != nil {
		t.Fatal("a new org is on the free plan")
	}
	if got := e.do("admin", "GET", "/v1/billing", "", 200); got["plan"] != "free" || got["for_sale"] != true || len(got["plans"].([]any)) != 2 {
		t.Errorf("%v", got)
	}
	e.do("admin", "POST", "/v1/billing/checkout", `{"plan":"pro"}`, 403)
	e.do("token", "GET", "/v1/billing", "", 403)
	e.do("owner", "POST", "/v1/billing/checkout", `{"plan":"gold"}`, 400)
	got := e.do("owner", "POST", "/v1/billing/checkout", `{"plan":"pro"}`, 200)
	if !strings.HasPrefix(got["url"].(string), "https://stripe.example/") {
		t.Errorf("%v", got)
	}
	if f := e.stripe.last("POST /v1/checkout/sessions"); f["line_items[0][price]"][0] != "price_pro" || f["mode"][0] != "subscription" || f["adaptive_pricing[enabled]"][0] != "false" {
		t.Errorf("%v", f)
	}
	if e.limits() != nil {
		t.Fatal("opening the page is not paying")
	}
	// A second page closes the first, and the customer stays the same.
	e.buy("pro")
	if e.stripe.count("POST /v1/customers") != 1 {
		t.Errorf("%v", e.stripe.writes)
	}
	expired := 0
	for _, w := range e.stripe.writes {
		if strings.HasSuffix(w, "/expire") {
			expired++
		}
	}
	if expired != 1 {
		t.Errorf("%v", e.stripe.writes)
	}
	if l := e.limits(); l == nil || l.Name != "pro" || l.IngestBytes != 100e9 || l.RetentionDays != 90 || e.changed == 0 {
		t.Errorf("%+v", l)
	}
	e.do("owner", "POST", "/v1/billing/checkout", `{"plan":"ultra"}`, 409)
	if url := e.do("owner", "POST", "/v1/billing/portal", "", 200)["url"]; url == "" || e.stripe.last("POST /v1/billing_portal/sessions")["configuration"][0] != "bpc_lens" {
		t.Errorf("%v", url)
	}
}

func TestWebhookSignature(t *testing.T) {
	e := newEnv(t)
	body := `{"data":{"object":{"customer":"cus_of_another_product"}}}`
	e.hook(body, "whsec_1", e.now, 200)
	e.hook(body, "wrong", e.now, 400)
	e.hook(body, "whsec_1", e.now.Add(-6*time.Minute), 400)
	e.hook(body, "whsec_1", e.now.Add(6*time.Minute), 400)
	if signed("t=1,v1=", []byte("x"), "", time.Unix(1, 0)) {
		t.Error("an empty secret signs nothing")
	}
}

func TestLostWebhook(t *testing.T) {
	e := newEnv(t)
	e.do("owner", "POST", "/v1/billing/checkout", `{"plan":"pro"}`, 200)
	e.stripe.subscribe("pro", "active", 1)
	if got := e.do("owner", "GET", "/v1/billing?refresh", "", 200); got["plan"] != "pro" {
		t.Errorf("%v", got)
	}
	e.stripe.set("status", "canceled")
	if err := e.s.syncAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := e.do("owner", "GET", "/v1/billing", "", 200); got["plan"] != "free" {
		t.Errorf("%v", got)
	}
}

func TestChangingPlans(t *testing.T) {
	e := newEnv(t)
	e.do("owner", "POST", "/v1/billing/plan", `{"plan":"ultra"}`, 409)
	e.buy("pro")
	e.stripe.decline = true
	e.do("owner", "POST", "/v1/billing/plan", `{"plan":"ultra"}`, 402)
	if e.limits().Name != "pro" {
		t.Error("a declined card changes nothing")
	}
	e.stripe.decline = false
	if got := e.do("owner", "POST", "/v1/billing/plan", `{"plan":"ultra"}`, 200); got["plan"] != "ultra" || e.limits().IngestBytes != 1000e9 {
		t.Errorf("%v", got)
	}
	if f := e.stripe.forms[len(e.stripe.forms)-1]; f["proration_behavior"][0] != "always_invoice" || f["payment_behavior"][0] != "error_if_incomplete" {
		t.Errorf("%v", f)
	}
	// Going down keeps the larger allowance until the month is over.
	e.do("owner", "POST", "/v1/billing/plan", `{"plan":"pro"}`, 200)
	if l := e.limits(); l.Name != "pro" || l.IngestBytes != 1000e9 {
		t.Errorf("%+v", l)
	}
	e.now = e.now.AddDate(0, 1, 0)
	if l := e.limits(); l.IngestBytes != 100e9 {
		t.Errorf("%+v", l)
	}
}

func TestExtraUsage(t *testing.T) {
	e := newEnv(t)
	e.do("owner", "PUT", "/v1/billing/extra", `{"limit_cents":1500}`, 409)
	e.buy("pro")
	for _, bad := range []string{`{}`, `{"limit_cents":-1}`, `{"limit_cents":99}`, `{"limit_cents":500001}`} {
		e.do("owner", "PUT", "/v1/billing/extra", bad, 400)
	}
	e.do("admin", "PUT", "/v1/billing/extra", `{"limit_cents":1500}`, 403)
	e.do("owner", "PUT", "/v1/billing/extra", `{"limit_cents":1500}`, 200)
	if l := e.limits(); l.IngestBytes != 200e9 { // $15 buys 100 GB at $0.15
		t.Errorf("%+v", l)
	}
	e.used["2027-01"] = 140e9
	if got := e.do("owner", "GET", "/v1/billing", "", 200)["extra"].(obj); got["used_cents"] != 600.0 {
		t.Errorf("%v", got)
	}
	// Turning it off stops more, but what was used is still charged.
	e.do("owner", "PUT", "/v1/billing/extra", `{"limit_cents":0}`, 200)
	if l := e.limits(); l.IngestBytes != 100e9 {
		t.Errorf("%+v", l)
	}
	e.settle()
	e.now = time.Date(2027, 2, 1, 0, 30, 0, 0, time.UTC)
	e.settle()
	if e.stripe.count("POST /v1/invoices") != 0 {
		t.Fatal("the month is not over, or its last counts may be missing")
	}
	e.now = e.now.Add(time.Hour)

	// Stripe breaks in the middle: the next try goes on where this one stopped.
	e.stripe.broken = "/v1/invoiceitems"
	if err := e.s.settle(t.Context(), ""); err == nil {
		t.Fatal("no error")
	}
	e.stripe.broken = ""
	e.settle()
	e.settle()
	if e.stripe.count("POST /v1/invoices") != 1 || e.stripe.count("POST /v1/invoiceitems") != 1 {
		t.Errorf("%v", e.stripe.writes)
	}
	item, invoice := e.stripe.last("POST /v1/invoiceitems"), e.stripe.last("POST /v1/invoices")
	if item["price_data[unit_amount]"][0] != "600" || item["description"][0] != "Lens extra usage in January 2027: 40.00 GB at $0.15 per GB" || invoice["default_payment_method"][0] != "pm_1" {
		t.Errorf("%v %v", item, invoice)
	}
}

func TestExtraUsageNeverCostsMoreThanTheLimit(t *testing.T) {
	for _, c := range []struct{ used, included, extra, rate, want int64 }{
		{50e9, 100e9, 1000, 15, 0},
		{101e9, 100e9, 1000, 15, 15},
		{100e9 + 1, 100e9, 1000, 15, 0},
		{900e9, 100e9, 1000, 15, 1000},
		{900e9, 100e9, 0, 15, 0},
	} {
		if got := (&monthRow{c.included, c.extra, c.rate}).cost(c.used); got != c.want {
			t.Errorf("%+v: %d", c, got)
		}
	}
	// An org that had no limit before, such as one of the operator, owes nothing for that time.
	e := newEnv(t)
	e.used["2027-01"] = 5000e9
	e.buy("pro")
	e.now = e.now.AddDate(0, 1, 0)
	e.settle()
	if e.stripe.count("POST /v1/invoices") != 0 {
		t.Error("extra usage was never allowed")
	}
}

func TestSmallAmountsAreFree(t *testing.T) {
	e := newEnv(t)
	e.buy("pro")
	e.do("owner", "PUT", "/v1/billing/extra", `{"limit_cents":1500}`, 200)
	e.limits()
	e.used["2027-01"] = 103e9 // 45 cents
	e.now = e.now.AddDate(0, 1, 0)
	e.settle()
	if e.stripe.count("POST /v1/invoices") != 0 {
		t.Error("Stripe refuses charges below 50 cents")
	}
}

func TestFailedPaymentAndEnd(t *testing.T) {
	e := newEnv(t)
	e.buy("pro")
	e.do("owner", "PUT", "/v1/billing/extra", `{"limit_cents":1500}`, 200)
	e.now = time.Date(2027, 2, 5, 0, 0, 0, 0, time.UTC)
	e.stripe.set("status", "past_due")
	if err := e.s.syncAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if l := e.limits(); l.Name != "pro" || l.IngestBytes != 100e9 {
		t.Errorf("no extra usage on credit: %+v", l)
	}
	e.stripe.set("status", "canceled")
	e.stripe.set("ended_at", e.now.Unix())
	if err := e.s.syncAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(e.id.mails) != 1 || !strings.Contains(strings.Join(e.id.mails[0].Body, " "), "Until 7 March 2027") {
		t.Errorf("%+v", e.id.mails)
	}
	if l := e.limits(); l.Name != "free" || l.IngestBytes != 100e9 || l.RetentionDays != 90 {
		t.Errorf("the rest of the month stays: %+v", l)
	}
	e.now = time.Date(2027, 3, 2, 0, 0, 0, 0, time.UTC)
	if l := e.limits(); l == nil || l.IngestBytes != 0 || l.RetentionDays != 90 {
		t.Errorf("only the retention is left: %+v", l)
	}
	e.now = time.Date(2027, 3, 8, 0, 0, 0, 0, time.UTC)
	if l := e.limits(); l != nil {
		t.Errorf("%+v", l)
	}
}

func TestDeletingAnOrg(t *testing.T) {
	e := newEnv(t)
	e.buy("ultra")
	e.do("owner", "PUT", "/v1/billing/extra", `{"limit_cents":2000}`, 200)
	e.limits()
	e.used["2027-01"] = 1100e9
	for range 2 {
		if err := e.s.DeleteOrg(t.Context(), "org_a"); err != nil {
			t.Fatal(err)
		}
	}
	if e.stripe.count("POST /v1/invoices") != 1 || e.stripe.last("POST /v1/invoiceitems")["price_data[unit_amount]"][0] != "1000" || e.stripe.subs[0]["status"] != "canceled" {
		t.Errorf("%v", e.stripe.writes)
	}
	if a, err := e.s.account(t.Context(), "org_id", "org_a"); a != nil || err != nil {
		t.Errorf("%v %v", a, err)
	}
}

func TestNotForSale(t *testing.T) {
	e := newEnv(t)
	e.s.Stripe = nil
	if got := e.do("owner", "GET", "/v1/billing", "", 200); got["for_sale"] != false {
		t.Errorf("%v", got)
	}
	e.do("owner", "POST", "/v1/billing/checkout", `{"plan":"pro"}`, 404)
	e.hook(`{}`, "whsec_1", e.now, 400)
	if err := e.s.DeleteOrg(t.Context(), "org_a"); err != nil {
		t.Error(err)
	}
}

func TestSetupCanRunAgain(t *testing.T) {
	e := newEnv(t)
	before := len(e.stripe.writes)
	var out bytes.Buffer
	if err := Setup(t.Context(), e.s.Stripe, "https://lens.example.com", &out); err != nil {
		t.Fatal(err)
	}
	if len(e.stripe.writes) != before || !strings.Contains(out.String(), "lens_pro exists") || strings.Contains(out.String(), "whsec") {
		t.Errorf("%v\n%s", e.stripe.writes[before:], &out)
	}
}

func TestSetupSharesWebhookVersions(t *testing.T) {
	e := newEnv(t)
	for _, test := range []struct {
		used []string
		want string
	}{
		{nil, stripeVersion},
		{[]string{"2026-01-28.clover", "2026-09-30.endive"}, stripeVersion},
		{[]string{"2026-01-28.clover", "2026-09-30.endive", "2026-02-25.clover", "2026-09-30.endive"}, "2026-09-30.endive"},
		{[]string{"2026-01-28.clover", stripeVersion, "2026-02-25.clover"}, stripeVersion},
	} {
		e.stripe.hooks = nil
		for i, v := range test.used {
			e.stripe.hooks = append(e.stripe.hooks, obj{"id": fmt.Sprint("we_other_", i), "url": "https://other.example.com", "api_version": v})
		}
		if err := Setup(t.Context(), e.s.Stripe, "https://lens.example.com", io.Discard); err != nil {
			t.Fatal(err)
		}
		if got := e.stripe.last("POST /v1/webhook_endpoints")["api_version"]; len(got) != 1 || got[0] != test.want {
			t.Errorf("versions %v in use: got %v, want %s", test.used, got, test.want)
		}
	}
}
