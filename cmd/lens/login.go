package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

const clientID = "lens-cli"

var pollUnit = time.Second // shortened in tests

type loginFlags struct{ noBrowser bool }

func (f *loginFlags) flags(fs *flag.FlagSet) {
	fs.BoolVar(&f.noBrowser, "no-browser", false, "only print the address, for remote machines")
}

type me struct {
	User struct {
		ID    string `json:"id"`
		Email string `json:"email"`
		Name  string `json:"name"`
	} `json:"user"`
	Orgs []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Role string `json:"role"`
	} `json:"orgs"`
}

func runLogin(a *app, ctx context.Context, args []string) error {
	var f loginFlags
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	f.flags(fs)
	pos, err := a.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("login takes no arguments")
	}
	var dev struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
		URI        string `json:"verification_uri"`
		Complete   string `json:"verification_uri_complete"`
		Interval   int    `json:"interval"`
		ExpiresIn  int    `json:"expires_in"`
	}
	if err := a.form(ctx, "/oauth/device", url.Values{"client_id": {clientID}}, &dev); err != nil {
		return err
	}
	if dev.Complete == "" {
		dev.Complete = dev.URI
	}
	fmt.Fprintf(a.err, "Open this address and check that it shows the code %s\n\n  %s\n\n", a.style(a.errTTY, bold, dev.UserCode), dev.Complete)
	if !f.noBrowser && a.errTTY {
		openBrowser(dev.Complete)
	}
	fmt.Fprintln(a.err, "Waiting for your approval...")

	wait := time.Duration(max(dev.Interval, 1)) * pollUnit
	deadline := time.Now().Add(time.Duration(max(dev.ExpiresIn, 60)) * time.Second)
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	for tok.AccessToken == "" {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		if time.Now().After(deadline) {
			return errors.New("the code has expired. Run lens login again")
		}
		err := a.form(ctx, "/oauth/token", url.Values{
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"device_code": {dev.DeviceCode}, "client_id": {clientID}}, &tok)
		var oe *core.Error
		switch {
		case err == nil:
		case !errors.As(err, &oe):
			wait = min(wait*2, 30*pollUnit) // RFC 8628 3.5: back off after a network error
		case oe.Code == "authorization_pending":
		case oe.Code == "slow_down":
			wait += 5 * pollUnit
		case oe.Code == "expired_token":
			return errors.New("the code has expired. Run lens login again")
		case oe.Code == "access_denied":
			return core.Errorf(403, "access_denied", "The login was refused in the browser.", "Run lens login again if that was a mistake.")
		default:
			return err
		}
	}

	a.token = tok.AccessToken
	var who me
	if err := a.call(ctx, "GET", "/v1/me", nil, &who); err != nil {
		return err
	}
	path, err := saveCredentials(credentials{URL: a.url, Token: a.token, Email: who.User.Email})
	if err != nil {
		return err
	}
	return a.done(map[string]any{"url": a.url, "email": who.User.Email}, "Logged in as "+printable(who.User.Email)+". The token is in "+path+".")
}

// form posts to an OAuth endpoint. Those answer errors as {"error":"code"} (RFC 6749 5.2).
func (a *app) form(ctx context.Context, path string, v url.Values, out any) error {
	r, err := http.NewRequestWithContext(ctx, "POST", a.url+path, strings.NewReader(v.Encode()))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Accept", "application/json")
	r.Header.Set("User-Agent", "lens-cli/"+buildVersion())
	res, err := httpClient.Do(r)
	if err != nil {
		return a.netError(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return err
	}
	if res.StatusCode < 300 {
		return json.Unmarshal(b, out)
	}
	var oe struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if json.Unmarshal(b, &oe) == nil && oe.Error != "" {
		msg := oe.Description
		if msg == "" {
			msg = oe.Error
		}
		return &core.Error{Status: res.StatusCode, Code: oe.Error, Message: msg}
	}
	res.Body = io.NopCloser(strings.NewReader(string(b)))
	return a.apiError(res)
}

func openBrowser(u string) {
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	if cmd.Start() == nil {
		go cmd.Wait()
	}
}

func runLogout(a *app, ctx context.Context, args []string) error {
	if _, err := a.parse(flag.NewFlagSet("logout", flag.ContinueOnError), args); err != nil {
		return err
	}
	saved, err := readCredentials()
	if err != nil {
		return err
	}
	if saved.Token == "" {
		return a.done(map[string]any{"logged_out": false}, "You were not logged in.")
	}
	a.url, a.token = saved.URL, saved.Token
	revoke := a.call(ctx, "POST", "/v1/auth/logout", nil, nil)
	path, err := credentialsPath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	var e *core.Error
	if revoke != nil && !(errors.As(revoke, &e) && e.Status == 401) {
		return fmt.Errorf("the local token is deleted, but the server did not end the session: %w. End it in the web app under Sessions", revoke)
	}
	return a.done(map[string]any{"logged_out": true}, "Logged out.")
}

func runWhoami(a *app, ctx context.Context, args []string) error {
	if _, err := a.parse(flag.NewFlagSet("whoami", flag.ContinueOnError), args); err != nil {
		return err
	}
	if strings.HasPrefix(a.token, "lens_") {
		// An API token has no user behind it. Listing datasets proves that it works.
		var res struct {
			Items []dataset `json:"items"`
		}
		err := a.call(ctx, "GET", "/v1/datasets", nil, &res)
		var e *core.Error
		if errors.As(err, &e) && e.Status == 403 {
			return a.done(map[string]any{"url": a.url, "kind": "token"}, "An API token for "+a.url+" that cannot read, only send.")
		}
		if err != nil {
			return err
		}
		return a.done(map[string]any{"url": a.url, "kind": "token", "datasets": len(res.Items)},
			fmt.Sprintf("An API token for %s that sees %d datasets.", a.url, len(res.Items)))
	}
	var who me
	if err := a.call(ctx, "GET", "/v1/me", nil, &who); err != nil {
		return err
	}
	if a.json {
		writeJSON(a.out, map[string]any{"url": a.url, "kind": "session", "user": who.User, "orgs": who.Orgs})
		return nil
	}
	fmt.Fprintf(a.out, "%s on %s\n", printable(who.User.Email), a.url)
	for _, o := range who.Orgs {
		fmt.Fprintf(a.out, "  %s  %s (%s)\n", o.ID, printable(o.Name), o.Role)
	}
	return nil
}
