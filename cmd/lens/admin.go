package main

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type monitorFlags struct {
	name, query, window, interval, when, email, webhook string
	repeat                                              bool
}

func (f *monitorFlags) flags(fs *flag.FlagSet) {
	fs.StringVar(&f.name, "name", "", "`name`, for create")
	fs.StringVar(&f.query, "query", "", "`LQL` whose last value is checked, for create")
	fs.StringVar(&f.when, "when", "> 0", "`condition` that fires, like '> 10' or '== 0', for create")
	fs.StringVar(&f.window, "window", "5m", "`time` each check looks back, for create")
	fs.StringVar(&f.interval, "interval", "1m", "`time` between checks, for create")
	fs.StringVar(&f.email, "email", "", "comma separated member `addresses` to notify, or me, for create")
	fs.StringVar(&f.webhook, "webhook", "", "https `address` to notify, for create")
	fs.BoolVar(&f.repeat, "repeat", false, "notify again every 24 h while it keeps firing, for create")
}

type monitor struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Query         string     `json:"query"`
	Window        string     `json:"window"`
	Interval      string     `json:"interval"`
	Op            string     `json:"op"`
	Threshold     float64    `json:"threshold"`
	Notify        notify     `json:"notify"`
	Enabled       bool       `json:"enabled"`
	State         string     `json:"state"`
	LastValue     *float64   `json:"last_value"`
	LastCheckedAt *time.Time `json:"last_checked_at"`
	LastError     string     `json:"last_error,omitempty"`
	WebhookSecret string     `json:"webhook_secret,omitempty"`
}

type notify struct {
	Emails  []string `json:"emails"`
	Webhook string   `json:"webhook,omitempty"`
	Repeat  bool     `json:"repeat"`
}

var condition = regexp.MustCompile(`^\s*(>=|<=|==|>|<)\s*(-?[0-9.]+)\s*$`)

func runMonitors(a *app, ctx context.Context, args []string) error {
	var f monitorFlags
	fs := flag.NewFlagSet("monitors", flag.ContinueOnError)
	f.flags(fs)
	pos, err := a.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		pos = []string{"list"}
	}
	one := "/v1/monitors/" + url.PathEscape(pos[len(pos)-1])
	switch verb := pos[0]; {
	case verb == "list" && len(pos) == 1:
		var res struct {
			Items []monitor `json:"items"`
		}
		if err := a.call(ctx, "GET", "/v1/monitors", nil, &res); err != nil {
			return err
		}
		if a.json {
			writeJSON(a.out, res)
			return nil
		}
		rows := make([][]string, len(res.Items))
		for i, m := range res.Items {
			state, value := m.State, "-"
			if !m.Enabled {
				state = "paused"
			}
			if m.LastValue != nil {
				value = number(*m.LastValue)
			}
			rows[i] = []string{m.ID, state, value, m.Op + " " + number(m.Threshold), local(m.LastCheckedAt), printable(m.Name)}
		}
		a.table([]string{"id", "state", "value", "fires when", "checked", "name"}, rows)
		return nil
	case verb == "show" && len(pos) == 2:
		var m monitor
		if err := a.call(ctx, "GET", one, nil, &m); err != nil {
			return err
		}
		return a.done(m, fmt.Sprintf("%s\n  state     %s\n  fires     when the value is %s %s\n  window    %s, checked every %s\n  notify    %s\n  query     %s%s",
			printable(m.Name), m.State, m.Op, number(m.Threshold), m.Window, m.Interval,
			strings.TrimSpace(strings.Join(m.Notify.Emails, ", ")+" "+m.Notify.Webhook), printable(m.Query), lastError(m)))
	case verb == "create" && len(pos) == 1:
		c := condition.FindStringSubmatch(f.when)
		if f.name == "" || f.query == "" || c == nil {
			return usagef("monitors create needs --name, --query and --when like '> 10'")
		}
		threshold, err := strconv.ParseFloat(c[2], 64)
		if err != nil {
			return usagef("%q is not a number", c[2])
		}
		n := notify{Emails: []string{}, Webhook: f.webhook, Repeat: f.repeat}
		if f.email != "" {
			for _, e := range strings.Split(f.email, ",") {
				n.Emails = append(n.Emails, strings.TrimSpace(e))
			}
		}
		var m monitor
		if err := a.call(ctx, "POST", "/v1/monitors", map[string]any{"name": f.name, "query": f.query, "window": f.window,
			"interval": f.interval, "op": c[1], "threshold": threshold, "notify": n}, &m); err != nil {
			return a.pointAt(f.query, err)
		}
		s := "Created " + m.ID + ". Try it with lens monitors test " + m.ID
		if m.WebhookSecret != "" {
			s += "\nWebhook secret, to verify X-Lens-Signature: " + m.WebhookSecret
		}
		return a.done(m, s)
	case verb == "test" && len(pos) == 2:
		var t struct {
			Value     *float64 `json:"value"`
			Threshold float64  `json:"threshold"`
			Op        string   `json:"op"`
			State     string   `json:"state"`
			Error     string   `json:"error,omitempty"`
		}
		if err := a.call(ctx, "POST", one+"/test", nil, &t); err != nil {
			return err
		}
		value := "no value"
		if t.Value != nil {
			value = number(*t.Value)
		}
		s := fmt.Sprintf("%s: the value is %s, it fires when %s %s", t.State, value, t.Op, number(t.Threshold))
		if t.Error != "" {
			s += "\n" + printable(t.Error)
		}
		return a.done(t, s)
	case (verb == "pause" || verb == "resume") && len(pos) == 2:
		var m monitor
		if err := a.call(ctx, "PATCH", one, map[string]any{"enabled": verb == "resume"}, &m); err != nil {
			return err
		}
		return a.done(m, map[string]string{"pause": "Paused ", "resume": "Resumed "}[verb]+printable(m.Name)+".")
	case verb == "delete" && len(pos) == 2:
		if err := a.call(ctx, "DELETE", one, nil, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"deleted": pos[1]}, "Deleted "+pos[1]+".")
	}
	return usagef("use lens monitors list, create, or show, test, pause, resume, delete with a monitor id")
}

func lastError(m monitor) string {
	if m.LastError == "" {
		return ""
	}
	return "\n  error     " + printable(m.LastError)
}

func number(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

type tokenFlags struct {
	name, scopes, datasets string
	expires                int
}

func (f *tokenFlags) flags(fs *flag.FlagSet) {
	fs.StringVar(&f.name, "name", "", "`name`, for create")
	fs.StringVar(&f.scopes, "scopes", "ingest", "comma separated `scopes`: ingest, query, manage")
	fs.StringVar(&f.datasets, "datasets", "", "comma separated `datasets` it is limited to (default all)")
	fs.IntVar(&f.expires, "expires", 0, "`days` until it stops working (default never)")
}

func runToken(a *app, ctx context.Context, args []string) error {
	var f tokenFlags
	fs := flag.NewFlagSet("token", flag.ContinueOnError)
	f.flags(fs)
	pos, err := a.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		pos = []string{"list"}
	}
	switch {
	case pos[0] == "list" && len(pos) == 1:
		var res struct {
			Items []struct {
				ID         string     `json:"id"`
				Name       string     `json:"name"`
				Prefix     string     `json:"prefix"`
				Scopes     []string   `json:"scopes"`
				Datasets   []string   `json:"datasets"`
				CreatedAt  time.Time  `json:"created_at"`
				LastUsedAt *time.Time `json:"last_used_at"`
				ExpiresAt  *time.Time `json:"expires_at"`
			} `json:"items"`
		}
		if err := a.call(ctx, "GET", "/v1/tokens", nil, &res); err != nil {
			return err
		}
		if a.json {
			writeJSON(a.out, res)
			return nil
		}
		rows := make([][]string, len(res.Items))
		for i, t := range res.Items {
			ds := "all"
			if len(t.Datasets) > 0 {
				ds = strings.Join(t.Datasets, ",")
			}
			rows[i] = []string{t.ID, printable(t.Name), t.Prefix, strings.Join(t.Scopes, ","), ds, local(t.LastUsedAt), local(t.ExpiresAt)}
		}
		a.table([]string{"id", "name", "starts with", "scopes", "datasets", "last used", "expires"}, rows)
		return nil
	case pos[0] == "create" && len(pos) == 1:
		if f.name == "" {
			return usagef("token create needs --name")
		}
		in := map[string]any{"name": f.name, "scopes": list(f.scopes)}
		if f.datasets != "" {
			in["datasets"] = list(f.datasets)
		}
		if f.expires > 0 {
			in["expires_in_days"] = f.expires
		}
		var t map[string]any
		if err := a.call(ctx, "POST", "/v1/tokens", in, &t); err != nil {
			return err
		}
		if a.json {
			writeJSON(a.out, t)
			return nil
		}
		fmt.Fprintln(a.out, t["token"])
		fmt.Fprintln(a.err, "Store it now. It is not shown again.")
		return nil
	case pos[0] == "revoke" && len(pos) == 2:
		if err := a.call(ctx, "DELETE", "/v1/tokens/"+url.PathEscape(pos[1]), nil, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"revoked": pos[1]}, "Revoked "+pos[1]+".")
	}
	return usagef("use lens token list, lens token create --name <name> or lens token revoke <id>")
}

func list(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
