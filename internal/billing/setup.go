package billing

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
)

const (
	extraProduct = "lens_extra_usage"
	webhookPath  = "/v1/billing/webhook"
)

var webhookEvents = []string{
	"checkout.session.completed",
	"customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted",
}

// Setup creates what Lens sells in a Stripe account: the products, their prices, the customer
// portal and the webhook. Things that exist already are left alone, so it can be run again.
func Setup(ctx context.Context, stripe *Stripe, origin string, out io.Writer) error {
	product := func(id string, pairs ...string) error {
		err := stripe.call(ctx, "GET", "/v1/products/"+id, nil, "", nil)
		var e *StripeError
		if errors.As(err, &e) && e.Status == 404 {
			f := form(pairs...)
			f.Set("id", id)
			f.Set("metadata[app]", metaApp)
			f.Set("tax_code", "txcd_10103001") // software as a service, business use
			f.Set("url", origin)
			f.Set("statement_descriptor", "LENS LOGS")
			err = stripe.call(ctx, "POST", "/v1/products", f, "", nil)
			if err == nil {
				fmt.Fprintf(out, "product  %s created\n", id)
			}
			return err
		}
		if err == nil {
			fmt.Fprintf(out, "product  %s exists\n", id)
		}
		return err
	}
	for i := range Plans {
		p := &Plans[i]
		if err := product("lens_"+p.ID, "name", "Lens "+p.Name, "description", fmt.Sprintf("%d GB of logs a month, kept for %d days. Extra usage $%.2f per GB, only up to the limit you set.",
			p.IngestBytes/1e9, p.RetentionDays, float64(p.ExtraCents)/100)); err != nil {
			return err
		}
		s := &Service{Deps: Deps{Stripe: stripe}}
		if id, err := s.price(ctx, p); err == nil {
			fmt.Fprintf(out, "price    %s exists: %s\n", p.lookupKey(), id)
			continue
		} else if e := (*StripeError)(nil); errors.As(err, &e) {
			return err
		}
		var made struct{ ID string }
		// transfer_lookup_key moves the key when the price changed. Subscribers keep their old price.
		if err := stripe.call(ctx, "POST", "/v1/prices", form("product", "lens_"+p.ID, "currency", "usd", "unit_amount", strconv.FormatInt(p.PriceCents, 10),
			"recurring[interval]", "month", "lookup_key", p.lookupKey(), "transfer_lookup_key", "true", "nickname", "Lens "+p.Name+" monthly",
			"tax_behavior", "exclusive", "metadata["+metaPlan+"]", p.ID), "", &made); err != nil {
			return err
		}
		fmt.Fprintf(out, "price    %s created: %s\n", p.lookupKey(), made.ID)
	}
	if err := product(extraProduct, "name", "Lens extra usage", "description", "Logs above what the plan includes, charged at the start of the next month."); err != nil {
		return err
	}

	portal, err := findPortal(ctx, stripe)
	if err != nil {
		return err
	}
	if portal != "" {
		fmt.Fprintf(out, "portal   exists: %s\n", portal)
	} else {
		var made struct{ ID string }
		if err := stripe.call(ctx, "POST", "/v1/billing_portal/configurations", form("metadata[app]", metaApp, "name", "Lens",
			"business_profile[headline]", "Lens: your card, invoices and plan",
			"business_profile[terms_of_service_url]", origin+"/terms", "business_profile[privacy_policy_url]", origin+"/privacy",
			"features[invoice_history][enabled]", "true", "features[payment_method_update][enabled]", "true",
			"features[customer_update][enabled]", "true", "features[customer_update][allowed_updates][]", "address",
			"features[customer_update][allowed_updates][]", "email", "features[customer_update][allowed_updates][]", "name", "features[customer_update][allowed_updates][]", "tax_id",
			"features[subscription_cancel][enabled]", "true", "features[subscription_cancel][mode]", "at_period_end",
		), "", &made); err != nil {
			return err
		}
		fmt.Fprintf(out, "portal   created: %s\n", made.ID)
	}

	var hooks list[struct {
		ID, URL    string
		APIVersion string `json:"api_version"`
	}]
	if err := stripe.call(ctx, "GET", "/v1/webhook_endpoints", form("limit", "100"), "", &hooks); err != nil {
		return err
	}
	for _, h := range hooks.Data {
		if h.URL == origin+webhookPath {
			fmt.Fprintf(out, "webhook  exists: %s (its secret is in the Stripe dashboard)\n", h.ID)
			return nil
		}
	}
	// An account can use only three API versions for its webhooks. Lens takes nothing but the customer
	// from an event, so when other products use them all, the newest of theirs does as well.
	version, used := stripeVersion, map[string]bool{}
	for _, h := range hooks.Data {
		used[h.APIVersion] = true
	}
	delete(used, "")
	if len(used) >= 3 && !used[version] {
		version = slices.Max(slices.Collect(maps.Keys(used)))
	}
	f := form("url", origin+webhookPath, "api_version", version, "description", "Lens reads the subscription again")
	for _, e := range webhookEvents {
		f.Add("enabled_events[]", e)
	}
	var made struct{ ID, Secret string }
	if err := stripe.call(ctx, "POST", "/v1/webhook_endpoints", f, "", &made); err != nil {
		return err
	}
	fmt.Fprintf(out, "webhook  created: %s\n\nLENS_STRIPE_WEBHOOK_SECRET=%s\n", made.ID, made.Secret)
	return nil
}
