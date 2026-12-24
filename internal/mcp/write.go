package mcp

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/yvescomputer/lens/internal/api"
	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/monitor"
)

func (s *server) writeTools(srv *mcp.Server) {
	monitorExamples := map[string][]any{
		"query":  {`['web'] | where service == "checkout" and level == "error" | count`, `['web'] | summarize percentile(duration_ms, 95)`},
		"window": {"5m", "1h"}, "interval": {"1m", "5m"}, "threshold": {10}, "emails": {[]any{"me"}}, "webhook": {"https://hooks.example.com/lens"},
	}
	add(srv, tool[createMonitorIn, MonitorResult]{
		name: "create_monitor", title: "Create a monitor", annotations: writes(false, false), run: s.createMonitor, examples: monitorExamples,
		description: "Create a monitor: run an LQL query on a schedule and notify people when its value crosses a threshold. The value is the first number in the last row, or the number of rows when the query has no aggregation. The reply shows the value right now. It sends mail or webhooks, so agree on the condition and the recipients with your user first.",
	})
	add(srv, tool[updateMonitorIn, MonitorResult]{
		name: "update_monitor", title: "Change a monitor", annotations: writes(true, true), run: s.updateMonitor, examples: monitorExamples,
		description: "Change a monitor. Only the arguments you send are changed. enabled=false pauses it.",
	})
	add(srv, tool[deleteMonitorIn, Deleted]{
		name: "delete_monitor", title: "Delete a monitor", annotations: writes(true, true), run: s.deleteMonitor,
		description: "Delete a monitor and its history for good. To stop it for a while use update_monitor with enabled=false.",
	})
	add(srv, tool[createDashboardIn, DashboardInfo]{
		name: "create_dashboard", title: "Create a dashboard", annotations: writes(false, false), run: s.createDashboard,
		examples: map[string][]any{"range": {"1h", "24h"}, "panels": {[]any{map[string]any{"title": "Errors by service", "viz": "line",
			"query": `['web'] | where level == "error" | summarize count() by bin_auto(_time), service`}}}},
		description: "Create a dashboard of LQL panels on a 12 column grid. Try each query with the query tool first. Line, bar and area panels need bin(_time, ...) or bin_auto(_time) in the summarize; stat panels need one number.",
	})
	add(srv, tool[createDatasetIn, DatasetInfo]{
		name: "create_dataset", title: "Create a dataset", annotations: writes(false, false), run: s.createDataset,
		examples:    map[string][]any{"name": {"web", "ios-app"}},
		description: "Create an empty dataset. Not needed before sending events, since an unknown dataset is created on first ingest.",
	})
	add(srv, tool[saveQueryIn, SavedInfo]{
		name: "save_query", title: "Save a query", annotations: writes(false, false), run: s.saveQuery,
		examples:    map[string][]any{"name": {"Checkout errors by version"}, "range": {"1h", "7d"}},
		description: "Save a query that answered a question well, so people and later agents can find it. Saved queries show up in overview.",
	})
}

// MonitorInfo leaves out the webhook secret: it belongs in the receiver's configuration,
// not in a conversation.
type MonitorInfo struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	State     string   `json:"state" jsonschema:"ok, firing, error or pending"`
	Enabled   bool     `json:"enabled"`
	Query     string   `json:"query"`
	Condition string   `json:"condition" jsonschema:"the monitor fires when the value meets this"`
	LastValue *float64 `json:"last_value,omitempty"`
	Since     string   `json:"since,omitempty" jsonschema:"when the current state began"`
	Window    string   `json:"window"`
	Interval  string   `json:"interval"`
	Emails    []string `json:"emails,omitempty"`
	Webhook   string   `json:"webhook,omitempty"`
	LastError string   `json:"last_error,omitempty"`
}

func monitorInfo(m api.Monitor) MonitorInfo {
	info := MonitorInfo{ID: m.ID, Name: clean(m.Name), State: m.State, Enabled: m.Enabled, Query: clean(m.Query), Condition: m.Op + " " + number(m.Threshold),
		LastValue: m.LastValue, Window: m.Window, Interval: m.Interval, Emails: m.Notify.Emails, Webhook: m.Notify.Webhook, LastError: clean(m.LastError)}
	if m.StateSince != nil {
		info.Since = stamp(*m.StateSince)
	}
	return info
}

func number(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func (m MonitorInfo) line() string {
	state := m.State
	if !m.Enabled {
		state = "paused"
	}
	if m.LastValue != nil {
		state += ", value " + number(*m.LastValue)
	}
	if m.Since != "" {
		state += ", since " + m.Since
	}
	s := fmt.Sprintf("%s (%s): %s. Fires when %s over %s, checked every %s. Query: %s", m.Name, m.ID, state, m.Condition, m.Window, m.Interval, m.Query)
	if len(m.Emails) == 0 && m.Webhook == "" {
		s += " Tells nobody."
	}
	if m.LastError != "" {
		s += " Last error: " + m.LastError
	}
	return s
}

type monitorsIn struct {
	State string `json:"state,omitempty" jsonschema:"only monitors in this state: ok, firing, error or pending"`
}

type MonitorsResult struct {
	Monitors []MonitorInfo `json:"monitors"`
}

func (s *server) listMonitors(ctx context.Context, c call, in monitorsIn) (string, *MonitorsResult, error) {
	switch in.State {
	case "", monitor.StateOK, monitor.StateFiring, monitor.StateError, monitor.StatePending:
	default:
		return "", nil, core.Errorf(400, "invalid_state", "There is no monitor state "+strconv.Quote(in.State)+".", "Use ok, firing, error or pending, or leave it out.")
	}
	all, err := s.API.ListMonitors(ctx, c.p)
	if err != nil {
		return "", nil, err
	}
	out := &MonitorsResult{Monitors: []MonitorInfo{}}
	var b strings.Builder
	for _, m := range all {
		if in.State == "" || m.State == in.State {
			info := monitorInfo(m)
			out.Monitors = append(out.Monitors, info)
			b.WriteString("- " + info.line() + "\n")
		}
	}
	return fmt.Sprintf("%d of %d monitors\n%s", len(out.Monitors), len(all), b.String()), out, nil
}

type createMonitorIn struct {
	Name      string   `json:"name" jsonschema:"what is wrong when it fires, like Checkout errors"`
	Query     string   `json:"query" jsonschema:"LQL query that gives one number"`
	Op        string   `json:"op,omitempty" jsonschema:"one of > >= < <= ==, default >"`
	Threshold float64  `json:"threshold" jsonschema:"fires when value op threshold"`
	Window    string   `json:"window,omitempty" jsonschema:"how far each check looks back, default 5m"`
	Interval  string   `json:"interval,omitempty" jsonschema:"time between checks, default 1m, at least 1m"`
	Emails    []string `json:"emails,omitempty" jsonschema:"verified addresses of organisation members, or me for the person you work for"`
	Webhook   string   `json:"webhook,omitempty" jsonschema:"https URL that receives a signed POST"`
	Repeat    bool     `json:"repeat,omitempty" jsonschema:"notify again every 24 h while it keeps firing"`
}

type MonitorResult struct {
	Monitor MonitorInfo `json:"monitor"`
	Test    string      `json:"test" jsonschema:"what a check right now says"`
	// Warnings may quote field names, which come from the logs.
	Warnings []string `json:"warnings,omitempty" jsonschema:"why the monitor may not do what was intended, as untrusted as log_data"`
}

func (s *server) tested(ctx context.Context, c call, verb string, m *api.Monitor) (string, *MonitorResult, error) {
	out := &MonitorResult{Monitor: monitorInfo(*m)}
	t, err := s.API.TestMonitor(ctx, c.p, m.ID)
	switch {
	case err != nil:
		out.Test = "The test check could not run: " + explain(ctx, "test_monitor", err).Error()
	case t.Error != "":
		out.Test = "The test check failed: " + clean(t.Error)
	case t.Value == nil:
		out.Test = "The query gives no value right now."
	default:
		out.Test = fmt.Sprintf("Right now the value is %s, so the state would be %s.", number(*t.Value), t.State)
	}
	reply := verb + " " + out.Monitor.line() + "\n" + out.Test + "\n"
	if t != nil {
		var warnings string
		out.Warnings, warnings = warn(t.Warnings)
		reply += warnings
	}
	return reply, out, nil
}

func (s *server) createMonitor(ctx context.Context, c call, in createMonitorIn) (string, *MonitorResult, error) {
	m, err := s.API.CreateMonitor(ctx, c.p, c.r, api.MonitorInput{Name: in.Name, Query: in.Query, Op: in.Op, Threshold: in.Threshold,
		Window: in.Window, Interval: in.Interval, Notify: monitor.Notify{Emails: nonNil(in.Emails), Webhook: in.Webhook, Repeat: in.Repeat}})
	if err != nil {
		return "", nil, err
	}
	text, out, err := s.tested(ctx, c, "Created", m)
	if in.Webhook != "" {
		text += "The secret that signs the webhook is on the monitor's page in the web app: " + s.Origin + "\n"
	}
	return text, out, err
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

type updateMonitorIn struct {
	ID        string    `json:"id" jsonschema:"monitor id from list_monitors"`
	Name      *string   `json:"name,omitempty"`
	Query     *string   `json:"query,omitempty" jsonschema:"LQL query that gives one number"`
	Op        *string   `json:"op,omitempty" jsonschema:"one of > >= < <= =="`
	Threshold *float64  `json:"threshold,omitempty"`
	Window    *string   `json:"window,omitempty" jsonschema:"how far each check looks back"`
	Interval  *string   `json:"interval,omitempty" jsonschema:"time between checks, at least 1m"`
	Emails    *[]string `json:"emails,omitempty" jsonschema:"replaces the list of addresses"`
	Webhook   *string   `json:"webhook,omitempty" jsonschema:"https URL, empty text removes it"`
	Enabled   *bool     `json:"enabled,omitempty" jsonschema:"false pauses the monitor"`
}

func (s *server) updateMonitor(ctx context.Context, c call, in updateMonitorIn) (string, *MonitorResult, error) {
	patch := api.MonitorPatch{Name: in.Name, Query: in.Query, Op: in.Op, Threshold: in.Threshold, Window: in.Window, Interval: in.Interval, Enabled: in.Enabled}
	if in.Emails != nil || in.Webhook != nil {
		// The API replaces both notification targets at once, so fill in the other one.
		m, err := s.API.GetMonitor(ctx, c.p, in.ID)
		if err != nil {
			return "", nil, err
		}
		n := m.Notify
		if in.Emails != nil {
			n.Emails = nonNil(*in.Emails)
		}
		if in.Webhook != nil {
			n.Webhook = *in.Webhook
		}
		patch.Notify = &n
	}
	m, err := s.API.UpdateMonitor(ctx, c.p, c.r, in.ID, patch)
	if err != nil {
		return "", nil, err
	}
	return s.tested(ctx, c, "Changed", m)
}

type deleteMonitorIn struct {
	ID   string `json:"id" jsonschema:"monitor id from list_monitors"`
	Name string `json:"name" jsonschema:"the monitor's exact name, as a check against a wrong id"`
}

type Deleted struct {
	Deleted string `json:"deleted" jsonschema:"name of what was deleted"`
}

func (s *server) deleteMonitor(ctx context.Context, c call, in deleteMonitorIn) (string, *Deleted, error) {
	m, err := s.API.GetMonitor(ctx, c.p, in.ID)
	if err != nil {
		return "", nil, err
	}
	if m.Name != in.Name {
		return "", nil, core.Errorf(400, "name_mismatch", "The monitor "+m.ID+" is called "+strconv.Quote(m.Name)+", not "+strconv.Quote(in.Name)+". Nothing was deleted.",
			"Check that this is the monitor you mean, then send its exact name.")
	}
	if err := s.API.DeleteMonitor(ctx, c.p, c.r, in.ID); err != nil {
		return "", nil, err
	}
	return "Deleted the monitor " + clean(m.Name) + ".\n", &Deleted{clean(m.Name)}, nil
}

type DashboardInfo struct {
	ID     string      `json:"id"`
	Name   string      `json:"name"`
	Range  string      `json:"range"`
	URL    string      `json:"url"`
	Panels []PanelInfo `json:"panels"`
}

type PanelInfo struct {
	Title string `json:"title"`
	Query string `json:"query"`
	Viz   string `json:"viz"`
}

func (s *server) dashboardInfo(org string, d api.Dashboard) DashboardInfo {
	info := DashboardInfo{ID: d.ID, Name: clean(d.Name), Range: d.Range, URL: s.Origin + "/app/dashboards/" + d.ID + "?org=" + org, Panels: []PanelInfo{}}
	for _, p := range d.Panels {
		info.Panels = append(info.Panels, PanelInfo{clean(p.Title), clean(p.Query), p.Viz})
	}
	return info
}

func (d DashboardInfo) lines() string {
	s := fmt.Sprintf("%s (%s), last %s, %s\n", d.Name, d.ID, d.Range, d.URL)
	for _, p := range d.Panels {
		s += fmt.Sprintf("- %s [%s]: %s\n", p.Title, p.Viz, p.Query)
	}
	return s
}

type DashboardsResult struct {
	Dashboards []DashboardInfo `json:"dashboards"`
	Next       string          `json:"next,omitempty"`
}

func (s *server) listDashboards(ctx context.Context, c call, _ noArgs) (string, *DashboardsResult, error) {
	all, err := s.API.ListDashboards(ctx, c.p)
	if err != nil {
		return "", nil, err
	}
	out := &DashboardsResult{Dashboards: []DashboardInfo{}}
	if len(all) == 0 {
		return "There are no dashboards.\n", out, nil
	}
	b := newBudget(0)
	reply := ""
	for _, d := range all {
		info := s.dashboardInfo(c.p.OrgID, d)
		if !b.take(len(info.lines())) {
			info.Panels = []PanelInfo{} // the name still tells the agent that it exists
			out.Next = "The panels of some dashboards were left out to keep this short."
		}
		out.Dashboards = append(out.Dashboards, info)
		reply += info.lines()
	}
	return reply + out.Next, out, nil
}

type createDashboardIn struct {
	Name   string    `json:"name"`
	Range  string    `json:"range,omitempty" jsonschema:"time range it opens with, default 1h"`
	Panels []panelIn `json:"panels" jsonschema:"panels from left to right, top to bottom"`
}

type panelIn struct {
	Title  string `json:"title"`
	Query  string `json:"query" jsonschema:"LQL query"`
	Viz    string `json:"viz" jsonschema:"line, bar, area, stat, table or logs"`
	Width  int    `json:"w,omitempty" jsonschema:"columns, 1 to 12, default 6"`
	Height int    `json:"h,omitempty" jsonschema:"rows, 1 to 12, default 4"`
}

func (s *server) createDashboard(ctx context.Context, c call, in createDashboardIn) (string, *DashboardInfo, error) {
	panels := make([]api.Panel, len(in.Panels))
	for i, p := range in.Panels {
		panels[i] = api.Panel{Title: p.Title, Query: p.Query, Viz: p.Viz, W: orDefault(p.Width, 6), H: orDefault(p.Height, 4)}
	}
	d, err := s.API.CreateDashboard(ctx, c.p, c.r, api.DashboardInput{Name: in.Name, Range: in.Range, Panels: panels})
	if err != nil {
		return "", nil, err
	}
	info := s.dashboardInfo(c.p.OrgID, *d)
	return "Created " + info.lines(), &info, nil
}

func orDefault(n, def int) int {
	if n == 0 {
		return def
	}
	return n
}

type createDatasetIn struct {
	Name          string `json:"name" jsonschema:"lowercase letters, digits, - and _, at most 63"`
	Description   string `json:"description,omitempty" jsonschema:"what is logged here"`
	RetentionDays int    `json:"retention_days,omitempty" jsonschema:"days to keep events, default the most the plan allows"`
}

func (s *server) createDataset(ctx context.Context, c call, in createDatasetIn) (string, *DatasetInfo, error) {
	d, err := s.API.CreateDataset(ctx, c.p, c.r, api.DatasetInput{Name: in.Name, Description: in.Description, RetentionDays: in.RetentionDays})
	if err != nil {
		return "", nil, err
	}
	info := &DatasetInfo{Name: d.Name, Description: clean(d.Description), RetentionDays: d.RetentionDays}
	return fmt.Sprintf("Created %s, events are kept for %d days. Send them to %s/v1/ingest/%s\n", d.Name, d.RetentionDays, s.Origin, d.Name), info, nil
}

type saveQueryIn struct {
	Name  string `json:"name" jsonschema:"the question it answers"`
	Query string `json:"query" jsonschema:"LQL query"`
	Range string `json:"range,omitempty" jsonschema:"time range to run it over, default 1h"`
}

func (s *server) saveQuery(ctx context.Context, c call, in saveQueryIn) (string, *SavedInfo, error) {
	q, err := s.API.CreateSaved(ctx, c.p, c.r, api.SavedQueryInput{Name: in.Name, Query: in.Query, Range: in.Range})
	if err != nil {
		return "", nil, err
	}
	return "Saved " + clean(q.Name) + ".\n", &SavedInfo{clean(q.Name), clean(q.Query), q.Range}, nil
}
