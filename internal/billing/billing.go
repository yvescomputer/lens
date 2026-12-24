// Package billing sells the paid plans of a hosted Lens through Stripe.
//
// Rules that hold everywhere in this package:
//
//   - Stripe owns the truth about subscriptions. Webhooks carry no state here: each one only makes
//     Lens read the subscription again, so late, repeated or missing webhooks do no harm.
//   - Card data never reaches Lens. Paying, changing the card and cancelling happen at Stripe.
//   - Extra usage is off until an owner sets a monthly limit, and never costs more than that limit.
//   - A month that was paid for keeps its allowance until it ends, whatever happens to the plan.
package billing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
	"github.com/yvescomputer/lens/internal/store"
)

// Plan is something Lens sells.
type Plan struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	PriceCents    int64  `json:"price_cents"` // per month
	IngestBytes   int64  `json:"ingest_bytes_month"`
	RetentionDays int    `json:"retention_days"`
	Datasets      int    `json:"datasets"`
	ExtraCents    int64  `json:"extra_cents_per_gb"`
}

var Plans = []Plan{
	{ID: "pro", Name: "Pro", PriceCents: 1499, IngestBytes: 100e9, RetentionDays: 90, Datasets: 200, ExtraCents: 15},
	{ID: "ultra", Name: "Ultra", PriceCents: 9999, IngestBytes: 1000e9, RetentionDays: 90, Datasets: 1000, ExtraCents: 10},
}

func planByID(id string) *Plan {
	for i := range Plans {
		if Plans[i].ID == id {
			return &Plans[i]
		}
	}
	return nil
}

func (p *Plan) lookupKey() string { return "lens_" + p.ID + "_monthly" }

const (
	minCharge     = 50          // cents. Stripe refuses less, so less is free
	maxExtraCents = 5_000_00    // the highest limit an owner can set without asking
	graceDays     = 30          // logs older than the free retention stay this long after a plan ends
	month         = "2006-01"   // as in the usage table
	metaOrg       = "lens_org"  // on subscriptions and customers
	metaPlan      = "lens_plan" // on prices
	metaApp       = "lens"      // on the portal configuration
	checkoutLife  = 2 * time.Hour
)

type Deps struct {
	DB            *store.DB
	Identity      core.Identity
	Stripe        *Stripe // nil = nothing is for sale here
	WebhookSecret string
	Origin        string
	// Usage returns the bytes an org has sent in a month such as 2026-12.
	Usage func(ctx context.Context, orgID, period string) (int64, error)
	// Changed is called when the limits of an org may be different now.
	Changed func(orgID string)
	Now     func() time.Time
}

type Service struct {
	Deps
	syncing sync.Mutex // one read of Stripe at a time, so an older answer never overwrites a newer one
	mu      sync.Mutex
	prices  map[string]string // plan id to price id
	portal  string
}

func New(d Deps) (*Service, error) {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Changed == nil {
		d.Changed = func(string) {}
	}
	return &Service{Deps: d}, d.DB.Migrate(context.Background(), "billing", schema)
}

var schema = []string{`
CREATE TABLE billing_accounts (
  org_id TEXT PRIMARY KEY,
  customer_id TEXT NOT NULL UNIQUE,
  subscription_id TEXT NOT NULL DEFAULT '',
  plan TEXT NOT NULL DEFAULT '',           -- the last paid plan, also after it ended
  status TEXT NOT NULL DEFAULT '',         -- of the subscription, in Stripe's words
  payment_method TEXT NOT NULL DEFAULT '',
  period_end INTEGER NOT NULL DEFAULT 0,
  ends INTEGER NOT NULL DEFAULT 0,         -- 1 = does not renew
  ended_at INTEGER NOT NULL DEFAULT 0,
  extra_cents INTEGER NOT NULL DEFAULT 0,  -- the owner's monthly limit for extra usage, 0 = off
  checkout_id TEXT NOT NULL DEFAULT ''
);
CREATE TABLE billing_months (              -- one row for each month an org had a paid plan
  org_id TEXT NOT NULL,
  period TEXT NOT NULL,
  included_bytes INTEGER NOT NULL,         -- the most any plan of this month included
  extra_cents INTEGER NOT NULL,            -- the highest limit of this month
  cents_per_gb INTEGER NOT NULL,
  invoice_id TEXT NOT NULL DEFAULT '',
  item_added INTEGER NOT NULL DEFAULT 0,
  charged_cents INTEGER,                   -- NULL = the month is not settled
  PRIMARY KEY (org_id, period)
);
`}

type account struct {
	org, customer, subscription, plan, status, paymentMethod, checkout string
	periodEnd, endedAt, extra                                          int64
	ends                                                               bool
}

// live is true while the plan counts. Stripe retries a failed payment for some weeks; in that
// time the plan stays and extra usage is off.
func (a *account) live() bool {
	switch a.status {
	case "active", "trialing", "past_due":
		return planByID(a.plan) != nil
	}
	return false
}

const accountColumns = `org_id, customer_id, subscription_id, plan, status, payment_method, checkout_id, period_end, ended_at, extra_cents, ends`

func (a *account) fields() []any {
	return []any{&a.org, &a.customer, &a.subscription, &a.plan, &a.status, &a.paymentMethod, &a.checkout, &a.periodEnd, &a.endedAt, &a.extra, &a.ends}
}

// account returns nil when the org never had to do with billing.
func (s *Service) account(ctx context.Context, where string, arg string) (*account, error) {
	var a account
	err := s.DB.QueryRowContext(ctx, `SELECT `+accountColumns+` FROM billing_accounts WHERE `+where+`=?`, arg).Scan(a.fields()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &a, err
}

type monthRow struct{ included, extra, rate int64 }

func (s *Service) month(ctx context.Context, orgID, period string) (*monthRow, error) {
	var m monthRow
	err := s.DB.QueryRowContext(ctx, `SELECT included_bytes, extra_cents, cents_per_gb FROM billing_months WHERE org_id=? AND period=?`, orgID, period).Scan(&m.included, &m.extra, &m.rate)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &m, err
}

func (s *Service) period() string { return s.Now().UTC().Format(month) }

// Limits returns what the org has paid for, or nil for the free plan.
func (s *Service) Limits(ctx context.Context, orgID string) (*core.Plan, error) {
	a, err := s.account(ctx, "org_id", orgID)
	if err != nil || a == nil {
		return nil, err
	}
	m, err := s.month(ctx, orgID, s.period())
	if err != nil {
		return nil, err
	}
	if !a.live() {
		if m == nil && s.Now().UnixMilli() > a.endedAt+graceDays*24*time.Hour.Milliseconds() || planByID(a.plan) == nil {
			return nil, nil
		}
		// The rest of a month that was paid for, and then some time to take older logs elsewhere.
		out := &core.Plan{Name: "free", RetentionDays: planByID(a.plan).RetentionDays}
		if m != nil {
			out.IngestBytes, out.Datasets = m.included, planByID(a.plan).Datasets
		}
		return out, nil
	}
	p := planByID(a.plan)
	want := monthRow{included: p.IngestBytes, rate: p.ExtraCents}
	if a.status != "past_due" {
		want.extra = a.extra
	}
	allowed := want.extra
	if m != nil {
		want.included, want.extra = max(want.included, m.included), max(want.extra, m.extra)
	}
	if m == nil || *m != want {
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO billing_months (org_id, period, included_bytes, extra_cents, cents_per_gb) VALUES (?,?,?,?,?)
			ON CONFLICT (org_id, period) DO UPDATE SET included_bytes=max(included_bytes,excluded.included_bytes), extra_cents=max(extra_cents,excluded.extra_cents), cents_per_gb=excluded.cents_per_gb
			WHERE charged_cents IS NULL`, orgID, s.period(), want.included, want.extra, want.rate); err != nil {
			return nil, err
		}
	}
	return &core.Plan{Name: p.ID, IngestBytes: want.included + allowed*1e9/p.ExtraCents, RetentionDays: p.RetentionDays, Datasets: p.Datasets}, nil
}

// cost is the price of what a month used above its allowance, in whole cents and rounded down.
func (m *monthRow) cost(used int64) int64 {
	over := used - m.included
	if over <= 0 {
		return 0
	}
	return min(int64(float64(over)/1e9*float64(m.rate)), m.extra)
}

// ---- Stripe ----

type list[T any] struct {
	Data []T `json:"data"`
}

type subscription struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	Created       int64  `json:"created"`
	CancelAt      *int64 `json:"cancel_at"`
	CancelAtEnd   bool   `json:"cancel_at_period_end"`
	EndedAt       *int64 `json:"ended_at"`
	PaymentMethod string `json:"default_payment_method"`
	Items         list[struct {
		ID        string `json:"id"`
		PeriodEnd int64  `json:"current_period_end"`
		Price     struct {
			ID       string            `json:"id"`
			Metadata map[string]string `json:"metadata"`
		} `json:"price"`
	}] `json:"items"`
}

func (s *subscription) plan() string {
	for _, it := range s.Items.Data {
		if p := it.Price.Metadata[metaPlan]; planByID(p) != nil {
			return p
		}
	}
	return ""
}

// sync copies the state of the org's subscription from Stripe.
func (s *Service) sync(ctx context.Context, r *http.Request, orgID string) error {
	s.syncing.Lock()
	defer s.syncing.Unlock()
	a, err := s.account(ctx, "org_id", orgID)
	if err != nil || a == nil {
		return err
	}
	var all list[subscription]
	if err := s.Stripe.call(ctx, "GET", "/v1/subscriptions", form("customer", a.customer, "status", "all", "limit", "100"), "", &all); err != nil {
		return err
	}
	var best *subscription // the newest one that counts, or else the newest one
	var bestLive bool
	for i := range all.Data {
		sub := &all.Data[i]
		if sub.plan() == "" || sub.Status == "incomplete" || sub.Status == "incomplete_expired" {
			continue
		}
		live := (&account{plan: sub.plan(), status: sub.Status}).live()
		if live && bestLive {
			slog.ErrorContext(ctx, "an org has two subscriptions, cancel one in Stripe", "org", orgID)
		}
		if best == nil || live && !bestLive || live == bestLive && sub.Created > best.Created {
			best, bestLive = sub, live
		}
	}
	if best == nil {
		return nil
	}
	next := *a
	next.subscription, next.plan, next.status, next.paymentMethod = best.ID, best.plan(), best.Status, best.PaymentMethod
	next.ends, next.endedAt = best.CancelAtEnd || best.CancelAt != nil, 0
	next.periodEnd = best.Items.Data[0].PeriodEnd * 1000
	if best.CancelAt != nil {
		next.periodEnd = *best.CancelAt * 1000
	}
	if !next.live() {
		next.endedAt = s.Now().UnixMilli()
		if best.EndedAt != nil {
			next.endedAt = *best.EndedAt * 1000
		} else if a.endedAt != 0 {
			next.endedAt = a.endedAt
		}
	}
	if next == *a {
		return nil
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE billing_accounts SET subscription_id=?, plan=?, status=?, payment_method=?, period_end=?, ends=?, ended_at=? WHERE org_id=?`,
		next.subscription, next.plan, next.status, next.paymentMethod, next.periodEnd, next.ends, next.endedAt, orgID); err != nil {
		return err
	}
	if _, err := s.Limits(ctx, orgID); err != nil { // opens the month
		return err
	}
	s.Changed(orgID)
	if a.live() && !next.live() {
		s.sayGoodbye(ctx, &next)
	}
	if next.plan != a.plan || next.status != a.status || next.ends != a.ends {
		s.Identity.Audit(ctx, &core.Principal{Kind: "system", Name: "Stripe", OrgID: orgID}, r, "billing.update", next.plan, map[string]any{"status": next.status, "ends": next.ends})
	}
	return nil
}

// sayGoodbye tells the org what happens to its logs, since some of them are deleted later.
func (s *Service) sayGoodbye(ctx context.Context, a *account) {
	to, err := s.Identity.OrgEmails(ctx, a.org)
	until := time.UnixMilli(a.endedAt).UTC().AddDate(0, 0, graceDays).Format("2 January 2006")
	for _, address := range to {
		err = errors.Join(err, s.Identity.SendMail(ctx, core.Mail{
			To: address, Subject: "Your Lens plan has ended", Heading: "Lens " + planByID(a.plan).Name + " has ended",
			Body: []string{
				"Your organisation is on the free plan now. Your logs, dashboards and monitors are still there.",
				"Until " + until + " nothing is deleted. After that, Lens keeps logs for as long as the free plan allows.",
				"To keep everything, choose a plan again before that day.",
			},
			Button: "Open your plan", URL: s.Origin + "/app/settings/plan",
		}))
	}
	if err != nil {
		slog.ErrorContext(ctx, "could not send the mail about an ended plan", "org", a.org, "error", err)
	}
}

func (s *Service) price(ctx context.Context, p *Plan) (string, error) {
	s.mu.Lock()
	id := s.prices[p.ID]
	s.mu.Unlock()
	if id != "" {
		return id, nil
	}
	var found list[struct {
		ID       string            `json:"id"`
		Amount   int64             `json:"unit_amount"`
		Currency string            `json:"currency"`
		Metadata map[string]string `json:"metadata"`
	}]
	if err := s.Stripe.call(ctx, "GET", "/v1/prices", form("lookup_keys[]", p.lookupKey(), "active", "true"), "", &found); err != nil {
		return "", err
	}
	// The page shows our number and Stripe charges its own, so they must be the same.
	if len(found.Data) != 1 || found.Data[0].Amount != p.PriceCents || found.Data[0].Currency != "usd" || found.Data[0].Metadata[metaPlan] != p.ID {
		return "", fmt.Errorf("billing: the Stripe price %s is missing or different; run lensd stripe-setup", p.lookupKey())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.prices == nil {
		s.prices = map[string]string{}
	}
	s.prices[p.ID] = found.Data[0].ID
	return found.Data[0].ID, nil
}

func (s *Service) portalConfig(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.portal != "" {
		return s.portal, nil
	}
	id, err := findPortal(ctx, s.Stripe)
	if err == nil && id == "" {
		err = errors.New("billing: the customer portal is not set up; run lensd stripe-setup")
	}
	s.portal = id
	return id, err
}

// findPortal looks for the configuration of Lens, since the Stripe account may have others.
func findPortal(ctx context.Context, stripe *Stripe) (string, error) {
	var all list[struct {
		ID       string            `json:"id"`
		Metadata map[string]string `json:"metadata"`
	}]
	if err := stripe.call(ctx, "GET", "/v1/billing_portal/configurations", form("active", "true", "limit", "100"), "", &all); err != nil {
		return "", err
	}
	for _, c := range all.Data {
		if c.Metadata["app"] == metaApp {
			return c.ID, nil
		}
	}
	return "", nil
}

// ---- jobs ----

// Run settles past months and reads every subscription again now and then, in case a webhook
// got lost.
func (s *Service) Run(ctx context.Context) {
	if s.Stripe == nil {
		return
	}
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if err := errors.Join(s.syncAll(ctx), s.settle(ctx, "")); err != nil && ctx.Err() == nil {
			slog.Error("billing", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Service) orgs(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *Service) syncAll(ctx context.Context) error {
	ids, err := s.orgs(ctx, `SELECT org_id FROM billing_accounts`)
	for _, id := range ids {
		if e := s.sync(ctx, nil, id); e != nil {
			err = errors.Join(err, fmt.Errorf("org %s: %w", id, e))
		}
	}
	return err
}

// settle charges the extra usage of months that are over. For the one org named in final, which
// is being deleted, the running month counts as over too.
func (s *Service) settle(ctx context.Context, final string) error {
	type due struct {
		org, period, invoice string
		added                bool
		m                    monthRow
	}
	// An hour of delay lets the last counts of a month arrive.
	rows, err := s.DB.QueryContext(ctx, `SELECT org_id, period, invoice_id, item_added, included_bytes, extra_cents, cents_per_gb FROM billing_months
		WHERE charged_cents IS NULL AND (period<? AND ?='' OR org_id=?)`, s.Now().UTC().Add(-time.Hour).Format(month), final, final)
	if err != nil {
		return err
	}
	var open []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.org, &d.period, &d.invoice, &d.added, &d.m.included, &d.m.extra, &d.m.rate); err != nil {
			rows.Close()
			return err
		}
		open = append(open, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, d := range open {
		if err := func() error {
			used, err := s.Usage(ctx, d.org, d.period)
			if err != nil {
				return err
			}
			cents := d.m.cost(used)
			if cents < minCharge {
				cents = 0
			} else if err := s.charge(ctx, d.org, d.period, d.invoice, d.added, cents, used-d.m.included, d.m.rate); err != nil {
				return err
			}
			_, err = s.DB.ExecContext(ctx, `UPDATE billing_months SET charged_cents=? WHERE org_id=? AND period=?`, cents, d.org, d.period)
			return err
		}(); err != nil {
			errs = append(errs, fmt.Errorf("settle %s of org %s: %w", d.period, d.org, err))
		}
	}
	return errors.Join(errs...)
}

// charge writes one invoice for the extra usage of a month and has Stripe collect it. Each step is
// remembered and carries an idempotency key, so a crash in between never charges twice.
func (s *Service) charge(ctx context.Context, orgID, period, invoice string, added bool, cents, bytes, rate int64) error {
	a, err := s.account(ctx, "org_id", orgID)
	if err != nil || a == nil {
		return err
	}
	key := "lens-extra-" + orgID + "-" + period
	save := func(set string, arg any) error {
		_, err := s.DB.ExecContext(ctx, `UPDATE billing_months SET `+set+`=? WHERE org_id=? AND period=?`, arg, orgID, period)
		return err
	}
	if invoice == "" {
		f := form("customer", a.customer, "collection_method", "charge_automatically", "auto_advance", "false", "pending_invoice_items_behavior", "exclude",
			"metadata["+metaOrg+"]", orgID, "metadata[period]", period)
		if a.paymentMethod != "" {
			f.Set("default_payment_method", a.paymentMethod)
		}
		var made struct{ ID string }
		if err := s.Stripe.call(ctx, "POST", "/v1/invoices", f, key+"-invoice", &made); err != nil {
			return err
		}
		if err := save("invoice_id", made.ID); err != nil {
			return err
		}
		invoice = made.ID
	}
	if !added {
		start, err := time.Parse(month, period)
		if err != nil {
			return err
		}
		if err := s.Stripe.call(ctx, "POST", "/v1/invoiceitems", form("customer", a.customer, "invoice", invoice, "quantity", "1",
			"price_data[currency]", "usd", "price_data[product]", extraProduct, "price_data[unit_amount]", strconv.FormatInt(cents, 10),
			"description", fmt.Sprintf("Lens extra usage in %s: %.2f GB at $%.2f per GB", start.Format("January 2006"), float64(bytes)/1e9, float64(rate)/100),
		), key+"-item", nil); err != nil {
			return err
		}
		if err := save("item_added", 1); err != nil {
			return err
		}
	}
	err = s.Stripe.call(ctx, "POST", "/v1/invoices/"+url.PathEscape(invoice)+"/finalize", form("auto_advance", "true"), key+"-finalize", nil)
	return err
}

// DeleteOrg charges what is open and ends the subscription at once. It is safe to repeat.
func (s *Service) DeleteOrg(ctx context.Context, orgID string) error {
	a, err := s.account(ctx, "org_id", orgID)
	if err != nil || a == nil {
		return err
	}
	if s.Stripe == nil {
		return errors.New("billing: an org with a Stripe customer is waiting to be deleted, but LENS_STRIPE_KEY is not set")
	}
	if err := s.settle(ctx, orgID); err != nil {
		return err
	}
	if err := s.sync(ctx, nil, orgID); err != nil {
		return err
	}
	if a, err = s.account(ctx, "org_id", orgID); err != nil {
		return err
	}
	if a.checkout != "" { // or somebody could still pay for an org that is gone
		if err := s.expire(ctx, a.checkout); err != nil {
			return err
		}
	}
	if a.live() || a.status == "unpaid" || a.status == "paused" {
		if err := s.Stripe.call(ctx, "DELETE", "/v1/subscriptions/"+url.PathEscape(a.subscription), nil, "", nil); err != nil {
			return err
		}
	}
	return s.DB.Tx(ctx, func(tx *sql.Tx) error {
		for _, table := range []string{"billing_accounts", "billing_months"} {
			if _, err := tx.Exec(`DELETE FROM `+table+` WHERE org_id=?`, orgID); err != nil {
				return err
			}
		}
		return nil
	})
}

// expire closes a checkout page. One that is finished or expired already is fine.
func (s *Service) expire(ctx context.Context, id string) error {
	err := s.Stripe.call(ctx, "POST", "/v1/checkout/sessions/"+url.PathEscape(id)+"/expire", nil, "", nil)
	var e *StripeError
	if errors.As(err, &e) && (e.Status == 400 || e.Status == 404) {
		return nil
	}
	return err
}

// ---- routes ----

func (s *Service) Routes(mux *http.ServeMux) {
	route := func(pattern string, owner bool, h func(http.ResponseWriter, *http.Request, *core.Principal) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			p, err := s.Identity.Authenticate(r)
			switch {
			case err != nil:
			case p.Kind != "session":
				err = core.Errorf(403, "session_required", "API tokens and connected apps cannot use billing.", "Sign in in the web app.")
			case owner && p.Role != core.RoleOwner:
				err = core.Errorf(403, "forbidden", "Only an owner of the organisation can change its plan.", "Ask an owner.")
			case owner && s.Stripe == nil:
				err = core.Errorf(404, "not_for_sale", "This server has no paid plans.", "Its operator sets the limits.")
			default:
				err = h(w, r, p)
			}
			if err != nil {
				var e *StripeError
				if errors.As(err, &e) {
					slog.ErrorContext(r.Context(), "stripe", "route", r.Pattern, "error", err)
					err = core.Errorf(502, "payment_provider", "Stripe did not accept the request.", "Try again in a minute. Nothing was charged.")
				}
				httpx.Fail(w, r, err)
			}
		})
	}
	route("GET /v1/billing", false, s.get)
	route("POST /v1/billing/checkout", true, s.checkout)
	route("POST /v1/billing/plan", true, s.changePlan)
	route("POST /v1/billing/portal", true, s.openPortal)
	route("PUT /v1/billing/extra", true, s.setExtra)
	mux.HandleFunc("POST /v1/billing/webhook", s.webhook)
}

type extraJSON struct {
	LimitCents int64 `json:"limit_cents"` // per month, 0 = off
	UsedCents  int64 `json:"used_cents"`
}

type billingJSON struct {
	ForSale   bool       `json:"for_sale"`
	Plan      string     `json:"plan"`   // free, pro or ultra
	Status    string     `json:"status"` // of the subscription: active, past_due, canceled... or ""
	Ends      bool       `json:"ends"`   // true = does not renew
	PeriodEnd *time.Time `json:"period_end"`
	Customer  bool       `json:"has_invoices"`
	Extra     extraJSON  `json:"extra"`
	Plans     []Plan     `json:"plans"`
}

func (s *Service) get(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	ctx := r.Context()
	if s.Stripe != nil && r.URL.Query().Has("refresh") && p.Role == core.RoleOwner { // back from Stripe, maybe before the webhook
		if err := s.sync(ctx, r, p.OrgID); err != nil {
			return err
		}
	}
	return s.show(ctx, w, p)
}

func (s *Service) show(ctx context.Context, w http.ResponseWriter, p *core.Principal) error {
	out := billingJSON{ForSale: s.Stripe != nil, Plan: "free", Plans: Plans}
	a, err := s.account(ctx, "org_id", p.OrgID)
	if err != nil {
		return err
	}
	if a != nil {
		out.Status, out.Ends, out.Customer, out.Extra.LimitCents = a.status, a.ends, a.subscription != "", a.extra
		if a.live() {
			end := time.UnixMilli(a.periodEnd).UTC()
			out.Plan, out.PeriodEnd = a.plan, &end
		}
		m, err := s.month(ctx, p.OrgID, s.period())
		if err != nil {
			return err
		}
		if m != nil {
			used, err := s.Usage(ctx, p.OrgID, s.period())
			if err != nil {
				return err
			}
			out.Extra.UsedCents = m.cost(used)
		}
	}
	httpx.JSON(w, 200, out)
	return nil
}

func readPlan(w http.ResponseWriter, r *http.Request) (*Plan, error) {
	var in struct{ Plan string }
	if err := httpx.Read(w, r, &in); err != nil {
		return nil, err
	}
	p := planByID(in.Plan)
	if p == nil {
		return nil, core.Errorf(400, "invalid_plan", "There is no such plan.", "Use pro or ultra.")
	}
	return p, nil
}

func (s *Service) checkout(w http.ResponseWriter, r *http.Request, who *core.Principal) error {
	ctx := r.Context()
	p, err := readPlan(w, r)
	if err != nil {
		return err
	}
	price, err := s.price(ctx, p)
	if err != nil {
		return err
	}
	a, err := s.account(ctx, "org_id", who.OrgID)
	if err != nil {
		return err
	}
	if a == nil {
		var made struct{ ID string }
		// The key makes two clicks at once end in one customer.
		if err := s.Stripe.call(ctx, "POST", "/v1/customers", form("email", who.Name, "metadata["+metaOrg+"]", who.OrgID, "metadata[app]", metaApp), "lens-customer-"+who.OrgID, &made); err != nil {
			return err
		}
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO billing_accounts (org_id, customer_id) VALUES (?,?) ON CONFLICT DO NOTHING`, who.OrgID, made.ID); err != nil {
			return err
		}
	} else if err := s.sync(ctx, r, who.OrgID); err != nil { // paid a moment ago in another tab?
		return err
	}
	if a, err = s.account(ctx, "org_id", who.OrgID); err != nil {
		return err
	}
	if a.live() {
		return core.Errorf(409, "already_subscribed", "This organisation already has a paid plan.", "Change the plan instead.")
	}
	if a.checkout != "" { // only one open page, or an org could pay twice
		if err := s.expire(ctx, a.checkout); err != nil {
			return err
		}
	}
	var page struct{ ID, URL string }
	back := s.Origin + "/app/settings/plan"
	if err := s.Stripe.call(ctx, "POST", "/v1/checkout/sessions", form(
		"mode", "subscription", "customer", a.customer, "client_reference_id", who.OrgID,
		"line_items[0][price]", price, "line_items[0][quantity]", "1",
		"success_url", back+"?paid="+p.ID, "cancel_url", back,
		"allow_promotion_codes", "true", "tax_id_collection[enabled]", "true",
		"customer_update[name]", "auto", "customer_update[address]", "auto",
		"branding_settings[display_name]", "Lens", "branding_settings[button_color]", "#0a0a0a",
		"branding_settings[icon][type]", "url", "branding_settings[icon][url]", s.Origin+"/icon-512.png",
		// Everyone pays the dollar price that the page and the terms name, not a converted one.
		"adaptive_pricing[enabled]", "false",
		// Stripe names the account here, and that is another product of the same company.
		"custom_text[submit][message]", "Lens and Shiori are products of Yves Computer Company LLC. Your statement shows LENS LOGS.",
		"expires_at", strconv.FormatInt(s.Now().Add(checkoutLife).Unix(), 10),
		"subscription_data[metadata]["+metaOrg+"]", who.OrgID,
	), "", &page); err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE billing_accounts SET checkout_id=? WHERE org_id=?`, page.ID, who.OrgID); err != nil {
		return err
	}
	s.Identity.Audit(ctx, who, r, "billing.checkout", p.ID, nil)
	httpx.JSON(w, 200, map[string]any{"url": page.URL})
	return nil
}

func (s *Service) subscribed(ctx context.Context, orgID string) (*account, error) {
	a, err := s.account(ctx, "org_id", orgID)
	if err == nil && (a == nil || !a.live()) {
		err = core.Errorf(409, "not_subscribed", "This organisation has no paid plan.", "Choose a plan first.")
	}
	return a, err
}

// changePlan switches between paid plans. Going up is paid at once and only happens when the
// payment works. Going down gives a credit for the next invoice.
func (s *Service) changePlan(w http.ResponseWriter, r *http.Request, who *core.Principal) error {
	ctx := r.Context()
	p, err := readPlan(w, r)
	if err != nil {
		return err
	}
	if err := s.sync(ctx, r, who.OrgID); err != nil {
		return err
	}
	a, err := s.subscribed(ctx, who.OrgID)
	if err != nil {
		return err
	}
	if a.plan == p.ID {
		return s.show(ctx, w, who)
	}
	if a.status == "past_due" {
		return core.Errorf(409, "payment_due", "The last payment did not work.", "Update the card first.")
	}
	price, err := s.price(ctx, p)
	if err != nil {
		return err
	}
	var sub subscription
	path := "/v1/subscriptions/" + url.PathEscape(a.subscription)
	if err := s.Stripe.call(ctx, "GET", path, nil, "", &sub); err != nil {
		return err
	}
	f := form("items[0][id]", sub.Items.Data[0].ID, "items[0][price]", price, "proration_behavior", "create_prorations")
	if p.PriceCents > planByID(a.plan).PriceCents {
		f.Set("proration_behavior", "always_invoice")
		f.Set("payment_behavior", "error_if_incomplete")
	}
	err = s.Stripe.call(ctx, "POST", path, f, "", nil)
	var e *StripeError
	if errors.As(err, &e) && e.Status == 402 {
		return core.Errorf(402, "payment_failed", "The payment did not work, so your plan is the same as before. "+e.Message, "Try another card under Card and invoices.")
	}
	if err != nil {
		return err
	}
	s.Identity.Audit(ctx, who, r, "billing.plan", p.ID, map[string]any{"from": a.plan})
	if err := s.sync(ctx, r, who.OrgID); err != nil {
		return err
	}
	return s.show(ctx, w, who)
}

func (s *Service) openPortal(w http.ResponseWriter, r *http.Request, who *core.Principal) error {
	ctx := r.Context()
	a, err := s.account(ctx, "org_id", who.OrgID)
	if err != nil {
		return err
	}
	if a == nil {
		return core.Errorf(409, "not_subscribed", "This organisation has no invoices yet.", "Choose a plan first.")
	}
	config, err := s.portalConfig(ctx)
	if err != nil {
		return err
	}
	var page struct{ URL string }
	if err := s.Stripe.call(ctx, "POST", "/v1/billing_portal/sessions", form("customer", a.customer, "configuration", config, "return_url", s.Origin+"/app/settings/plan?back"), "", &page); err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"url": page.URL})
	return nil
}

func (s *Service) setExtra(w http.ResponseWriter, r *http.Request, who *core.Principal) error {
	ctx := r.Context()
	var in struct {
		Limit *int64 `json:"limit_cents"`
	}
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	if in.Limit == nil || *in.Limit != 0 && *in.Limit < 100 || *in.Limit < 0 || *in.Limit > maxExtraCents {
		return core.Errorf(400, "invalid_limit", "limit_cents must be 0, or from 100 to "+strconv.Itoa(maxExtraCents)+".", "0 turns extra usage off.")
	}
	a, err := s.subscribed(ctx, who.OrgID)
	if err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE billing_accounts SET extra_cents=? WHERE org_id=?`, *in.Limit, who.OrgID); err != nil {
		return err
	}
	s.Changed(who.OrgID)
	s.Identity.Audit(ctx, who, r, "billing.extra", a.plan, map[string]any{"limit_cents": *in.Limit})
	return s.show(ctx, w, who)
}

// webhook only says that something about a customer changed. Events of other products in the same
// Stripe account are none of our business and get a 200, or Stripe would send them again.
func (s *Service) webhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil || s.Stripe == nil || !signed(r.Header.Get("Stripe-Signature"), body, s.WebhookSecret, s.Now()) {
		httpx.Fail(w, r, core.Errorf(400, "invalid_signature", "The signature is not valid.", "Only Stripe may call this."))
		return
	}
	var event struct {
		Data struct {
			Object struct {
				Customer string `json:"customer"`
			} `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &event); err != nil {
		slog.WarnContext(r.Context(), "a Stripe event has no plain customer id", "error", err)
	} else if event.Data.Object.Customer != "" {
		a, err := s.account(r.Context(), "customer_id", event.Data.Object.Customer)
		if err == nil && a != nil {
			err = s.sync(r.Context(), r, a.org)
		}
		if err != nil {
			httpx.Fail(w, r, err) // Stripe tries again
			return
		}
	}
	httpx.JSON(w, 200, map[string]any{"received": true})
}
