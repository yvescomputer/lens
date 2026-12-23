package billing

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	stripeAPI     = "https://api.stripe.com"
	stripeVersion = "2026-12-16.endive"
)

// Stripe is the small part of the Stripe API that Lens needs.
type Stripe struct {
	Key     string // a restricted key is enough, see docs/site/self-hosting.md
	BaseURL string // for tests, "" = Stripe
	Client  *http.Client
}

// StripeError is an answer of Stripe that is not a success.
type StripeError struct {
	Status  int
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *StripeError) Error() string {
	return fmt.Sprintf("stripe answered %d %s %s: %s", e.Status, e.Type, e.Code, e.Message)
}

// call sends one request. idempotency makes a repeated POST return the first answer.
func (s *Stripe) call(ctx context.Context, method, path string, form url.Values, idempotency string, out any) error {
	base := s.BaseURL
	if base == "" {
		base = stripeAPI
	}
	var body io.Reader
	target := base + path
	if method == http.MethodPost {
		body = strings.NewReader(form.Encode())
	} else if len(form) > 0 {
		target += "?" + form.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.Key)
	req.Header.Set("Stripe-Version", stripeVersion)
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if idempotency != "" {
		req.Header.Set("Idempotency-Key", idempotency)
	}
	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("stripe: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("stripe: %w", err)
	}
	if res.StatusCode/100 != 2 {
		e := struct{ Error *StripeError }{&StripeError{}}
		_ = json.Unmarshal(b, &e)
		if e.Error == nil {
			e.Error = &StripeError{}
		}
		e.Error.Status = res.StatusCode
		return e.Error
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

// form builds a request body from pairs of names and values.
func form(pairs ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		v.Add(pairs[i], pairs[i+1])
	}
	return v
}

const signatureAge = 5 * time.Minute

// signed checks a Stripe-Signature header: t=<unix time>,v1=<hex HMAC of "t.body">, where v1 can
// repeat while a secret is being replaced.
func signed(header string, body []byte, secret string, now time.Time) bool {
	var at string
	var sums []string
	for part := range strings.SplitSeq(header, ",") {
		switch k, v, _ := strings.Cut(strings.TrimSpace(part), "="); k {
		case "t":
			at = v
		case "v1":
			sums = append(sums, v)
		}
	}
	sec, err := strconv.ParseInt(at, 10, 64)
	if err != nil || secret == "" || now.Sub(time.Unix(sec, 0)).Abs() > signatureAge {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(at + "."))
	mac.Write(body)
	want := mac.Sum(nil)
	for _, s := range sums {
		if got, err := hex.DecodeString(s); err == nil && hmac.Equal(got, want) {
			return true
		}
	}
	return false
}
