package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/monitor"
)

// show hides what a caller without the manage scope should not learn: the signing secret, and
// the webhook path, which for many chat services is itself a secret.
func show(p *core.Principal, m Monitor) Monitor {
	if p.Has(core.ScopeManage) {
		return m
	}
	m.WebhookSecret = ""
	if u, err := url.Parse(m.Notify.Webhook); err == nil && u.Host != "" {
		m.Notify.Webhook = "https://" + u.Host + "/[hidden]"
	}
	return m
}

// needMonitorEdit asks for both scopes: a monitor reads logs and sends what it finds to an address of
// the caller's choice, so the manage scope alone must not be enough.
func needMonitorEdit(p *core.Principal) error {
	if err := need(p, core.ScopeManage); err != nil {
		return err
	}
	return need(p, core.ScopeQuery)
}

func (a *API) monitor(ctx context.Context, p *core.Principal, scope, id string) (*Monitor, error) {
	if err := need(p, scope); err != nil {
		return nil, err
	}
	m, err := a.monitors.Get(ctx, p.OrgID, id)
	if err != nil {
		return nil, err
	}
	if m == nil || !p.CanUse(m.Dataset) {
		return nil, notFound("monitor")
	}
	return m, nil
}

func (a *API) ListMonitors(ctx context.Context, p *core.Principal) ([]Monitor, error) {
	if err := need(p, core.ScopeQuery); err != nil {
		return nil, err
	}
	list, err := a.monitors.List(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}
	list = slices.DeleteFunc(list, func(m Monitor) bool { return !p.CanUse(m.Dataset) })
	for i := range list {
		list[i] = show(p, list[i])
		list[i].WebhookSecret = ""
	}
	return list, nil
}

func (a *API) GetMonitor(ctx context.Context, p *core.Principal, id string) (*Monitor, error) {
	m, err := a.monitor(ctx, p, core.ScopeQuery, id)
	if err != nil {
		return nil, err
	}
	shown := show(p, *m)
	return &shown, nil
}

// nameMe replaces the address "me" with the one of the person behind the request, so that an agent
// can set up a mail without asking for the address.
func (a *API) nameMe(ctx context.Context, p *core.Principal, n *monitor.Notify) error {
	if n == nil {
		return nil
	}
	for i, e := range n.Emails {
		if !strings.EqualFold(strings.TrimSpace(e), "me") {
			continue
		}
		email, err := a.identity.MemberEmail(ctx, p.OrgID, p.UserID)
		if err != nil {
			return err
		}
		if email == "" {
			return core.Errorf(400, "invalid_emails", "This token belongs to nobody, so \"me\" has no address.", "Send the address of a member of the organisation.")
		}
		n.Emails[i] = email
	}
	return nil
}

func (a *API) CreateMonitor(ctx context.Context, p *core.Principal, r *http.Request, in MonitorInput) (*Monitor, error) {
	if err := needMonitorEdit(p); err != nil {
		return nil, err
	}
	dataset, err := a.checkQuery(ctx, p, in.Query)
	if err != nil {
		return nil, err
	}
	if err := a.nameMe(ctx, p, &in.Notify); err != nil {
		return nil, err
	}
	m, err := a.monitors.Create(ctx, p.OrgID, dataset, in)
	if err != nil {
		return nil, err
	}
	a.identity.Audit(ctx, p, r, "monitor.create", m.ID, map[string]any{"name": m.Name})
	return m, nil
}

func (a *API) UpdateMonitor(ctx context.Context, p *core.Principal, r *http.Request, id string, in MonitorPatch) (*Monitor, error) {
	if err := needMonitorEdit(p); err != nil {
		return nil, err
	}
	if _, err := a.monitor(ctx, p, core.ScopeManage, id); err != nil {
		return nil, err
	}
	dataset := ""
	if in.Query != nil {
		var err error
		if dataset, err = a.checkQuery(ctx, p, *in.Query); err != nil {
			return nil, err
		}
	}
	if err := a.nameMe(ctx, p, in.Notify); err != nil {
		return nil, err
	}
	m, err := a.monitors.Update(ctx, p.OrgID, id, dataset, in)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, notFound("monitor")
	}
	a.identity.Audit(ctx, p, r, "monitor.update", id, map[string]any{"name": m.Name})
	return m, nil
}

func (a *API) DeleteMonitor(ctx context.Context, p *core.Principal, r *http.Request, id string) error {
	m, err := a.monitor(ctx, p, core.ScopeManage, id)
	if err != nil {
		return err
	}
	if err := a.monitors.Delete(ctx, p.OrgID, id); err != nil {
		return err
	}
	a.identity.Audit(ctx, p, r, "monitor.delete", id, map[string]any{"name": m.Name})
	return nil
}

func (a *API) MonitorHistory(ctx context.Context, p *core.Principal, id string) ([]MonitorCheck, error) {
	if _, err := a.monitor(ctx, p, core.ScopeQuery, id); err != nil {
		return nil, err
	}
	return a.monitors.History(ctx, id)
}

func (a *API) TestMonitor(ctx context.Context, p *core.Principal, id string) (*MonitorTest, error) {
	m, err := a.monitor(ctx, p, core.ScopeQuery, id)
	if err != nil {
		return nil, err
	}
	ctx, release, err := a.slot(ctx, p)
	if err != nil {
		return nil, err
	}
	defer release()
	return a.monitors.Test(ctx, m), nil
}

// TestNotification runs the check and sends its result to the monitor's channels, marked as a test.
func (a *API) TestNotification(ctx context.Context, p *core.Principal, r *http.Request, id string) (*MonitorTest, error) {
	if err := needMonitorEdit(p); err != nil {
		return nil, err
	}
	m, err := a.monitor(ctx, p, core.ScopeManage, id)
	if err != nil {
		return nil, err
	}
	ctx, release, err := a.slot(ctx, p)
	if err != nil {
		return nil, err
	}
	defer release()
	res, err := a.monitors.TestNotify(ctx, m)
	if err != nil {
		return nil, err
	}
	a.identity.Audit(ctx, p, r, "monitor.test", id, map[string]any{"name": m.Name})
	return res, nil
}
