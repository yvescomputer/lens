package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

var httpClient = &http.Client{
	// A redirect would resend the token somewhere else.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 90 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	},
}

func (a *app) request(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	r, err := http.NewRequestWithContext(ctx, method, a.url+path, body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("User-Agent", "lens-cli/"+buildVersion())
	r.Header.Set("Accept", "application/json")
	if a.token != "" {
		r.Header.Set("Authorization", "Bearer "+a.token)
	}
	if a.org != "" {
		r.Header.Set("X-Lens-Org", a.org)
	}
	return r, nil
}

// call sends in as JSON (when not nil) and decodes the answer into out (when not nil).
func (a *app) call(ctx context.Context, method, path string, in, out any) error {
	if a.token == "" {
		return errLogin()
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	r, err := a.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	res, err := httpClient.Do(r)
	if err != nil {
		return a.netError(err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return a.apiError(res)
	}
	if out == nil {
		return nil
	}
	d := json.NewDecoder(res.Body)
	d.UseNumber() // keep 64-bit integers exact
	if err := d.Decode(out); err != nil {
		return fmt.Errorf("%s sent an answer that is not the expected JSON: %w", a.url, err)
	}
	return nil
}

func errLogin() error {
	return core.Errorf(401, "unauthorized", "You are not logged in.", "Run lens login, or set LENS_TOKEN to an API token.")
}

func (a *app) netError(err error) error {
	if ue, ok := err.(*url.Error); ok {
		err = ue.Err
	}
	return fmt.Errorf("cannot reach %s: %w", a.url, err)
}

func (a *app) apiError(res *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var v struct {
		Error *core.Error `json:"error"`
	}
	if json.Unmarshal(b, &v) != nil || v.Error == nil || v.Error.Message == "" {
		return &core.Error{Status: res.StatusCode, Code: "http_" + fmt.Sprint(res.StatusCode),
			Message: fmt.Sprintf("%s answered %s", a.url, res.Status), Hint: "Check that the URL points at a Lens server."}
	}
	v.Error.Status = res.StatusCode
	if s := res.Header.Get("Retry-After"); s != "" && res.StatusCode == 429 {
		v.Error.Hint = strings.TrimSpace(v.Error.Hint + " Retry after " + s + " s.")
	}
	return v.Error
}
