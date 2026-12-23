package mcp

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/yvescomputer/lens/internal/api"
	"github.com/yvescomputer/lens/internal/core"
)

func (s *server) readTools(srv *mcp.Server) {
	rangeExamples := func(more map[string][]any) map[string][]any {
		out := map[string][]any{"start": {"now-15m", "now-24h", "2026-01-31T12:00:00Z"}, "end": {"now", "now-1h"}}
		for k, v := range more {
			out[k] = v
		}
		return out
	}
	dataset, filter := []any{"web"}, []any{`level == "error"`, `service == "api" and http.status >= 500`}

	add(srv, tool[overviewIn, Overview]{
		name: "overview", title: "Overview", annotations: readOnly(), run: s.overview, examples: rangeExamples(nil),
		description: "Start here. One call shows every dataset with its volume and error count, how errors compare with the period before, the top error messages, firing monitors, saved queries and quota.",
	})
	add(srv, tool[queryIn, QueryResult]{
		name: "query", title: "Run an LQL query", annotations: readOnly(), run: s.query,
		examples: rangeExamples(map[string][]any{"query": {
			`['web'] | where level == "error" | project _time, service, message | take 20`,
			`['web'] | summarize errors = countif(level == "error"), p95 = percentile(duration_ms, 95) by bin(_time, 5m), service`,
		}}),
		description: "Run an LQL (Kusto/APL dialect) query on one dataset. Prefer summarize over reading raw events, and project only the fields you need. Use get_fields first if you do not know the field names.",
	})
	add(srv, tool[fieldsIn, FieldsResult]{
		name: "get_fields", title: "List fields", annotations: readOnly(), run: s.fields,
		examples:    map[string][]any{"dataset": dataset, "contains": {"http", "user"}},
		description: "List a dataset's fields with type, number of events and sample values. Names can be used in LQL as they are.",
	})
	add(srv, tool[patternsIn, PatternsResult]{
		name: "find_patterns", title: "Find message patterns", annotations: readOnly(), run: s.patterns,
		examples:    rangeExamples(map[string][]any{"dataset": dataset, "filter": filter}),
		description: "Group similar messages into templates like \"user <*> logged in\", with counts, trend and one sample id. The cheapest way to learn what thousands of events say.",
	})
	add(srv, tool[compareIn, CompareResult]{
		name: "compare_periods", title: "Compare two periods", annotations: readOnly(), run: s.compare,
		examples:    rangeExamples(map[string][]any{"dataset": dataset, "filter": filter, "baseline_start": {"now-25h"}, "baseline_end": {"now-24h"}}),
		description: "Find what is different in a period against a baseline: field values that appeared, grew, shrank or vanished, and new messages. Use it to find what an incident has in common (a version, host, region or user). The baseline defaults to the equally long period just before.",
	})
	add(srv, tool[surroundingIn, EventsResult]{
		name: "get_surrounding", title: "Events around one event", annotations: readOnly(), run: s.surrounding,
		examples:    map[string][]any{"dataset": dataset, "event_id": {"06f3k2m8q1x7v5t9a4c6e0g2h8"}},
		description: "Show what was logged just before and after one event, in time order, across all services in the dataset. event_id is the _id of an event or a pattern's sample_id.",
	})
	add(srv, tool[traceIn, EventsResult]{
		name: "get_trace", title: "One trace", annotations: readOnly(), run: s.trace,
		examples:    map[string][]any{"dataset": dataset, "trace_id": {"4bf92f3577b34da6a3ce929d0e0e4736"}},
		description: "Show all events and spans of one trace in time order, with offsets and nesting. Searches everything the dataset keeps, so no time range is needed.",
	})
	add(srv, tool[monitorsIn, MonitorsResult]{
		name: "list_monitors", title: "List monitors", annotations: readOnly(), run: s.listMonitors,
		examples:    map[string][]any{"state": {"firing"}},
		description: "List monitors with their query, condition, state and last value.",
	})
	add(srv, tool[noArgs, DashboardsResult]{
		name: "list_dashboards", title: "List dashboards", annotations: readOnly(), run: s.listDashboards,
		description: "List dashboards with the title and LQL query of each panel. Good source of queries that people here already trust.",
	})
	add(srv, tool[referenceIn, Reference]{
		name: "lql_reference", title: "LQL reference", annotations: readOnly(), run: s.reference,
		examples:    map[string][]any{"topic": {"aggregates", "parse"}},
		description: "Explain LQL. Without a topic: a one page summary. With a topic: that section of the full reference.",
	})
}

type noArgs struct{}

// Shared argument descriptions are written out in each struct, because struct tags cannot
// be built from constants.

type overviewIn struct {
	Start string `json:"start,omitempty" jsonschema:"start of the range, relative or RFC 3339, default now-1h"`
	End   string `json:"end,omitempty" jsonschema:"end of the range, default now"`
}

type Overview struct {
	Notice       string        `json:"notice"`
	Now          string        `json:"now"`
	Start        string        `json:"start"`
	End          string        `json:"end"`
	Datasets     []DatasetInfo `json:"datasets"`
	Firing       []MonitorInfo `json:"firing_monitors"`
	Monitors     int           `json:"monitors" jsonschema:"number of monitors in all states"`
	SavedQueries []SavedInfo   `json:"saved_queries"`
	Usage        string        `json:"usage,omitempty"`
	Problems     []string      `json:"problems,omitempty" jsonschema:"parts of this overview that could not be loaded"`
}

type DatasetInfo struct {
	Name          string     `json:"name"`
	Description   string     `json:"description,omitempty"`
	RetentionDays int        `json:"retention_days"`
	StoredEvents  int64      `json:"stored_events"`
	LastEvent     string     `json:"last_event,omitempty"`
	Events        *int64     `json:"events,omitempty" jsonschema:"events in the range, missing when not counted"`
	Errors        *int64     `json:"errors,omitempty" jsonschema:"error and fatal events in the range"`
	ErrorsBefore  *int64     `json:"errors_before,omitempty" jsonschema:"error and fatal events in the equally long period before"`
	TopErrors     []TopError `json:"log_data,omitempty" jsonschema:"most frequent error messages"`
}

type TopError struct {
	Count    int64  `json:"count"`
	Service  string `json:"service,omitempty"`
	Pattern  string `json:"pattern"`
	SampleID string `json:"sample_id"`
}

type SavedInfo struct {
	Name  string `json:"name"`
	Query string `json:"query"`
	Range string `json:"range"`
}

// The overview looks closely at this many datasets, those with the newest events.
const overviewDatasets = 8

// More datasets than this are only counted.
const listedDatasets = 50

func (s *server) overview(ctx context.Context, c call, in overviewIn) (string, *Overview, error) {
	now := time.Now().UTC()
	from, to, err := timeRange(in.Start, in.End, now)
	if err != nil {
		return "", nil, err
	}
	sets, err := s.API.ListDatasets(ctx, c.p)
	if err != nil {
		return "", nil, err
	}
	last := func(d api.Dataset) time.Time {
		if d.Stats == nil || d.Stats.LastEvent == nil {
			return time.Time{}
		}
		return *d.Stats.LastEvent
	}
	slices.SortStableFunc(sets, func(a, b api.Dataset) int { return last(b).Compare(last(a)) })
	unlisted := max(0, len(sets)-listedDatasets)
	sets = sets[:len(sets)-unlisted]

	out := &Overview{Notice: notice, Now: stamp(now), Start: stamp(from), End: stamp(to), Datasets: make([]DatasetInfo, len(sets))}
	problems := make([]string, len(sets)+3)
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, d := range sets {
		info := &out.Datasets[i]
		*info = DatasetInfo{Name: d.Name, Description: cut(clean(d.Description), 200), RetentionDays: d.RetentionDays, LastEvent: stamp(last(d))}
		if d.Stats != nil {
			info.StoredEvents = d.Stats.Events
		}
		// Datasets without events in either period need no query.
		if i >= overviewDatasets || last(d).Before(from.Add(from.Sub(to))) {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if err := s.look(ctx, c, info, from, to); err != nil {
				problems[i] = d.Name + ": " + explain(ctx, "overview", err).Error()
			}
		})
	}
	wg.Go(func() {
		monitors, err := s.API.ListMonitors(ctx, c.p)
		if err != nil {
			problems[len(sets)] = "monitors: " + explain(ctx, "overview", err).Error()
			return
		}
		out.Monitors = len(monitors)
		for _, m := range monitors {
			if m.State == "firing" && m.Enabled {
				out.Firing = append(out.Firing, monitorInfo(m))
			}
		}
	})
	wg.Go(func() {
		saved, err := s.API.ListSaved(ctx, c.p)
		if err != nil {
			problems[len(sets)+1] = "saved queries: " + explain(ctx, "overview", err).Error()
			return
		}
		for _, q := range saved[:min(len(saved), 10)] {
			out.SavedQueries = append(out.SavedQueries, SavedInfo{clean(q.Name), cut(clean(q.Query), 300), q.Range})
		}
	})
	wg.Go(func() {
		u, err := s.API.Usage(ctx, c.p)
		if err != nil {
			problems[len(sets)+2] = "usage: " + explain(ctx, "overview", err).Error()
			return
		}
		out.Usage = bytesText(u.IngestedBytes) + " ingested in " + u.Period
		if l := u.Limits.IngestBytesMonth; l != nil && *l > 0 {
			out.Usage += fmt.Sprintf(" of %s allowed (%s)", bytesText(*l), percent(float64(u.IngestedBytes)/float64(*l)))
		}
	})
	wg.Wait()
	out.Problems = slices.DeleteFunc(problems, func(p string) bool { return p == "" })
	if unlisted > 0 {
		out.Problems = append(out.Problems, fmt.Sprintf("%d more datasets without recent events", unlisted))
	}
	return out.markdown(), out, nil
}

// look counts events and errors of one dataset and finds its top error messages.
func (s *server) look(ctx context.Context, c call, d *DatasetInfo, from, to time.Time) error {
	at := "datetime(" + from.Format(time.RFC3339Nano) + ")"
	res, err := s.API.Query(ctx, c.p, api.QueryInput{
		Query: "['" + d.Name + `'] | summarize events = countif(_time >= ` + at + `), errors = countif(level in ("error", "fatal") and _time >= ` + at +
			`), before = countif(level in ("error", "fatal") and _time < ` + at + `)`,
		Start: from.Add(from.Sub(to)).Format(time.RFC3339Nano), End: to.Format(time.RFC3339Nano),
	})
	if err != nil {
		return err
	}
	if len(res.Rows) == 1 && len(res.Rows[0]) == 3 {
		d.Events, d.Errors, d.ErrorsBefore = count(res.Rows[0][0]), count(res.Rows[0][1]), count(res.Rows[0][2])
	}
	if d.Errors == nil || *d.Errors == 0 {
		return nil
	}
	p, err := s.API.Patterns(ctx, c.p, api.PatternsInput{Dataset: d.Name, Filter: `level in ("error", "fatal")`,
		Start: from.Format(time.RFC3339Nano), End: to.Format(time.RFC3339Nano), Limit: 3})
	if err != nil {
		return err
	}
	for _, x := range p.Patterns {
		d.TopErrors = append(d.TopErrors, TopError{x.Count, cut(clean(strings.Join(x.Services, ",")), 60), cut(clean(x.Template), 200), x.SampleID})
	}
	return nil
}

func count(v any) *int64 {
	var n int64
	switch x := v.(type) {
	case int64:
		n = x
	case int:
		n = int64(x)
	case float64:
		n = int64(x)
	default:
		return nil
	}
	return &n
}

func (o *Overview) markdown() string {
	var b, logs strings.Builder
	fmt.Fprintf(&b, "Now %s. Range %s to %s.\n\n", o.Now, o.Start, o.End)
	if len(o.Datasets) == 0 {
		return b.String() + "There are no datasets yet. Send events to POST /v1/ingest/<name> to create one, or use create_dataset.\n"
	}
	b.WriteString("dataset | events in range | errors (period before) | stored | last event | kept\n")
	var quiet []string
	for i, d := range o.Datasets {
		if d.Events == nil {
			if i >= overviewDatasets {
				quiet = append(quiet, d.Name)
				continue
			}
			fmt.Fprintf(&b, "%s | 0 | 0 | %d | %s | %dd\n", d.Name, d.StoredEvents, cmp.Or(d.LastEvent, "never"), d.RetentionDays)
			continue
		}
		fmt.Fprintf(&b, "%s | %d | %d (%d) | %d | %s | %dd\n", d.Name, *d.Events, *d.Errors, *d.ErrorsBefore, d.StoredEvents, d.LastEvent, d.RetentionDays)
		for _, e := range d.TopErrors {
			fmt.Fprintf(&logs, "%s: %dx %s %s sample_id=%s\n", d.Name, e.Count, e.Service, text(e.Pattern), e.SampleID)
		}
	}
	if len(quiet) > 0 {
		fmt.Fprintf(&b, "Not counted, less recent: %s\n", strings.Join(quiet, ", "))
	}
	if logs.Len() > 0 {
		b.WriteString("\nTop errors\n" + data(logs.String()))
	}
	fmt.Fprintf(&b, "\nMonitors: %d, firing: %d\n", o.Monitors, len(o.Firing))
	for _, m := range o.Firing {
		b.WriteString("- " + m.line() + "\n")
	}
	if len(o.SavedQueries) > 0 {
		b.WriteString("\nSaved queries\n")
		for _, q := range o.SavedQueries {
			fmt.Fprintf(&b, "- %s: %s\n", q.Name, q.Query)
		}
	}
	if o.Usage != "" {
		b.WriteString("\n" + o.Usage + "\n")
	}
	for _, p := range o.Problems {
		b.WriteString("Not loaded, " + p + "\n")
	}
	return b.String()
}

type queryIn struct {
	Query     string `json:"query" jsonschema:"LQL query, starting with the dataset in brackets"`
	Start     string `json:"start,omitempty" jsonschema:"start of the range, relative or RFC 3339, default now-1h"`
	End       string `json:"end,omitempty" jsonschema:"end of the range, not included, default now"`
	Limit     int    `json:"limit,omitempty" jsonschema:"most rows to fetch, default 100, at most 1000"`
	MaxTokens int    `json:"max_tokens,omitempty" jsonschema:"approximate size of the reply, default 4000, at most 25000"`
	MaxCell   int    `json:"max_cell_chars,omitempty" jsonschema:"longest value before it is cut, default 300, at most 60000"`
}

type QueryResult struct {
	Notice  string        `json:"notice"`
	Dataset string        `json:"dataset"`
	Start   string        `json:"start"`
	End     string        `json:"end"`
	Columns []core.Column `json:"columns" jsonschema:"columns of log_data, without those that are empty in every row unless all are"`
	Rows    [][]any       `json:"log_data" jsonschema:"rows, in the order of columns"`
	More    bool          `json:"more" jsonschema:"true when rows matched that are not in this reply"`
	Next    string        `json:"next,omitempty" jsonschema:"how to get what is missing"`
	// Warnings may quote field names, which come from the logs.
	Warnings []string `json:"warnings,omitempty" jsonschema:"why the result may not mean what was intended, as untrusted as log_data"`
}

// warn prepares warnings for a reply, as a list and as text.
func warn(all []string) (list []string, reply string) {
	for _, w := range all {
		w = cut(clean(w), 400)
		list = append(list, w)
		reply += text(w) + "\n"
	}
	if reply != "" {
		reply = "Warnings, check the field names with get_fields:\n" + data(reply)
	}
	return list, reply
}

func (s *server) query(ctx context.Context, c call, in queryIn) (string, *QueryResult, error) {
	limit := 100
	if in.Limit > 0 {
		limit = min(in.Limit, 1000)
	}
	cell := defaultCell
	if in.MaxCell > 0 {
		cell = min(max(in.MaxCell, 20), 60000)
	}
	res, err := s.API.Query(ctx, c.p, api.QueryInput{Query: in.Query, Start: lenient(in.Start), End: lenient(in.End), Limit: limit})
	if err != nil {
		return "", nil, err
	}
	out := &QueryResult{Notice: notice, Dataset: res.Dataset, Start: stamp(res.Start), End: stamp(res.End), Columns: []core.Column{}, Rows: [][]any{}}
	head := fmt.Sprintf("%s, %s to %s", out.Dataset, out.Start, out.End)
	var warnings string
	out.Warnings, warnings = warn(res.Warnings)
	if len(res.Rows) == 0 {
		out.Next = s.whyEmpty(ctx, c, res)
		return head + "\nNo rows. " + out.Next + "\n" + warnings, out, nil
	}

	var keep []int
	var names []string
	filled := func(i int) bool {
		return slices.ContainsFunc(res.Rows, func(r []any) bool { return r[i] != nil && r[i] != "" })
	}
	nothing := !slices.ContainsFunc(res.Rows, func(r []any) bool {
		return slices.ContainsFunc(r, func(v any) bool { return v != nil && v != "" })
	})
	for i, col := range res.Columns {
		if nothing || filled(i) {
			keep = append(keep, i)
			col.Name = cut(clean(col.Name), 100)
			out.Columns = append(out.Columns, col)
			names = append(names, text(col.Name))
		}
	}
	b := newBudget(in.MaxTokens)
	var body strings.Builder
	body.WriteString(strings.Join(names, " | ") + "\n")
	b.take(body.Len())
	cells := false
	for n, r := range res.Rows {
		row := make([]any, len(keep))
		line := make([]string, len(keep))
		for j, i := range keep {
			row[j] = value(r[i], cell)
			line[j] = text(row[j])
			cells = cells || strings.HasSuffix(line[j], " more bytes]")
		}
		l := strings.Join(line, " | ") + "\n"
		if !b.take(len(l)) && n > 0 {
			break
		}
		body.WriteString(l)
		out.Rows = append(out.Rows, row)
	}
	fetched := len(res.Rows)
	out.More = res.Truncated || len(out.Rows) < fetched
	var next []string
	if out.More {
		next = append(next, "Aggregate with summarize or add a filter. "+older(res, len(out.Rows)))
		if len(out.Rows) < fetched {
			next = append(next, "Or raise max_tokens, or project fewer fields.")
		}
	}
	if cells {
		next = append(next, "Long values were cut: raise max_cell_chars and select one event with where _id == \"...\".")
	}
	if nothing {
		next = append(next, "Every value is empty.")
	}
	out.Next = strings.TrimSpace(strings.Join(next, " "))
	of := fmt.Sprint(fetched)
	if res.Truncated {
		of += " or more"
	}
	reply := fmt.Sprintf("%s, %d of %s rows\n%s", head, len(out.Rows), of, data(body.String()))
	if out.Next != "" {
		reply += out.Next + "\n"
	}
	return reply + warnings, out, nil
}

// older says how to read on when rows are ordered by time.
func older(res *core.QueryResult, shown int) string {
	i := slices.IndexFunc(res.Columns, func(c core.Column) bool { return c.Name == "_time" })
	if i < 0 || shown == 0 {
		return ""
	}
	at := func(row int) time.Time {
		switch v := res.Rows[row][i].(type) {
		case time.Time:
			return v
		case string:
			t, _ := time.Parse(time.RFC3339Nano, v)
			return t
		}
		return time.Time{}
	}
	first, end := at(0), at(shown-1)
	switch {
	case first.IsZero() || end.IsZero():
		return ""
	case end.Before(first):
		// One microsecond later, so that events in the same instant are repeated, not lost.
		return "For older rows run it again with end=" + stamp(end.Add(time.Microsecond)) + "."
	case end.After(first):
		return "For newer rows run it again with start=" + stamp(end) + "."
	}
	return ""
}

func (s *server) whyEmpty(ctx context.Context, c call, res *core.QueryResult) string {
	d, err := s.API.GetDataset(ctx, c.p, res.Dataset)
	if err != nil || d.Stats == nil || d.Stats.LastEvent == nil {
		return "The dataset has no events yet."
	}
	if d.Stats.LastEvent.Before(res.Start) {
		return "The newest event is from " + stamp(*d.Stats.LastEvent) + ", before this range. Set start further back."
	}
	return "Events exist up to " + stamp(*d.Stats.LastEvent) + ". Check the field names with get_fields, loosen the filter, or set start further back."
}

type fieldsIn struct {
	Dataset  string `json:"dataset" jsonschema:"dataset name"`
	Contains string `json:"contains,omitempty" jsonschema:"only fields whose name contains this text"`
}

type FieldsResult struct {
	Notice string      `json:"notice"`
	Fields []FieldInfo `json:"log_data"`
	Total  int         `json:"total"`
	Next   string      `json:"next,omitempty"`
}

type FieldInfo struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Events   int64    `json:"events"`
	Examples []string `json:"examples,omitempty"`
}

func (s *server) fields(ctx context.Context, c call, in fieldsIn) (string, *FieldsResult, error) {
	fields, err := s.API.Fields(ctx, c.p, in.Dataset)
	if err != nil {
		return "", nil, err
	}
	fields = slices.DeleteFunc(slices.Clone(fields), func(f core.Field) bool {
		return !strings.Contains(strings.ToLower(f.Name), strings.ToLower(in.Contains))
	})
	slices.SortStableFunc(fields, func(a, b core.Field) int { return cmp.Compare(b.Count, a.Count) })
	out := &FieldsResult{Notice: notice, Fields: []FieldInfo{}, Total: len(fields)}
	if len(fields) == 0 {
		out.Next = "No fields found. The dataset is empty, or no name contains the text."
		return out.Next + "\n", out, nil
	}
	b := newBudget(0)
	var body strings.Builder
	body.WriteString("field | type | events | examples\n")
	for _, f := range fields {
		info := FieldInfo{Name: cut(clean(f.Name), 200), Type: f.Type, Events: f.Count}
		for _, e := range f.Examples[:min(len(f.Examples), 3)] {
			info.Examples = append(info.Examples, cut(clean(e), 60))
		}
		line := fmt.Sprintf("%s | %s | %d | %s\n", text(info.Name), info.Type, info.Events, text(strings.Join(info.Examples, ", ")))
		if !b.take(len(line)) {
			out.Next = "Cut to fit. The rarest fields are missing: use contains to find them."
			break
		}
		body.WriteString(line)
		out.Fields = append(out.Fields, info)
	}
	reply := fmt.Sprintf("%s, %d of %d fields\n%s%s", in.Dataset, len(out.Fields), out.Total, data(body.String()), out.Next)
	return reply, out, nil
}

type patternsIn struct {
	Dataset   string `json:"dataset" jsonschema:"dataset name"`
	Filter    string `json:"filter,omitempty" jsonschema:"LQL condition, the part after where"`
	Start     string `json:"start,omitempty" jsonschema:"start of the range, relative or RFC 3339, default now-1h"`
	End       string `json:"end,omitempty" jsonschema:"end of the range, default now"`
	Limit     int    `json:"limit,omitempty" jsonschema:"most patterns, default 20"`
	MaxTokens int    `json:"max_tokens,omitempty" jsonschema:"approximate size of the reply, default 4000, at most 25000"`
}

type PatternsResult struct {
	Notice   string        `json:"notice"`
	Matched  int64         `json:"matched" jsonschema:"events that matched the filter"`
	Sampled  bool          `json:"sampled" jsonschema:"true when only part of the events was grouped"`
	Patterns []PatternInfo `json:"log_data"`
	Next     string        `json:"next,omitempty"`
}

type PatternInfo struct {
	Pattern   string   `json:"pattern"`
	Count     int64    `json:"count"`
	Share     string   `json:"share"`
	Levels    []string `json:"levels,omitempty"`
	Services  []string `json:"services,omitempty"`
	FirstSeen string   `json:"first_seen"`
	LastSeen  string   `json:"last_seen"`
	Trend     string   `json:"trend,omitempty" jsonschema:"volume over the range, 24 equal steps, dots are empty"`
	SampleID  string   `json:"sample_id" jsonschema:"_id of one event, for get_surrounding"`
}

func patternInfo(p core.Pattern) PatternInfo {
	info := PatternInfo{Pattern: cut(clean(p.Template), defaultCell), Count: p.Count, Share: percent(p.Share), Levels: p.Levels,
		FirstSeen: stamp(p.First.Truncate(time.Second)), LastSeen: stamp(p.Last.Truncate(time.Second)), Trend: trend(p.Histo), SampleID: p.SampleID}
	for _, s := range p.Services[:min(len(p.Services), 5)] {
		info.Services = append(info.Services, cut(clean(s), 60))
	}
	return info
}

const patternHead = "count | share | levels | services | last seen | trend | sample_id | pattern\n"

func (p PatternInfo) line() string {
	return fmt.Sprintf("%d | %s | %s | %s | %s | %s | %s | %s\n", p.Count, p.Share, strings.Join(p.Levels, ","), text(strings.Join(p.Services, ",")),
		p.LastSeen, p.Trend, p.SampleID, text(p.Pattern))
}

func (s *server) patterns(ctx context.Context, c call, in patternsIn) (string, *PatternsResult, error) {
	res, err := s.API.Patterns(ctx, c.p, api.PatternsInput{Dataset: in.Dataset, Filter: in.Filter, Start: lenient(in.Start), End: lenient(in.End), Limit: in.Limit})
	if err != nil {
		return "", nil, err
	}
	out := &PatternsResult{Notice: notice, Matched: res.Matched, Sampled: res.Sampled, Patterns: []PatternInfo{}}
	if len(res.Patterns) == 0 {
		out.Next = "No events matched. Set start further back or loosen the filter. overview shows when the last event arrived."
		return out.Next + "\n", out, nil
	}
	b := newBudget(in.MaxTokens)
	body := patternHead
	for i, p := range res.Patterns {
		info := patternInfo(p)
		if !b.take(len(info.line())) && i > 0 {
			out.Next = fmt.Sprintf("%d rarer patterns were cut. Raise max_tokens or add a filter.", len(res.Patterns)-i)
			break
		}
		body += info.line()
		out.Patterns = append(out.Patterns, info)
	}
	how := ""
	if res.Sampled {
		how = " (grouped from a sample)"
	}
	return fmt.Sprintf("%s: %d events matched%s\n%s%s", in.Dataset, res.Matched, how, data(body), out.Next), out, nil
}

type compareIn struct {
	Dataset       string `json:"dataset" jsonschema:"dataset name"`
	Filter        string `json:"filter,omitempty" jsonschema:"LQL condition applied to both periods, the part after where"`
	Start         string `json:"start,omitempty" jsonschema:"start of the period to explain, default now-1h"`
	End           string `json:"end,omitempty" jsonschema:"end of the period, default now"`
	BaselineStart string `json:"baseline_start,omitempty" jsonschema:"start of the baseline, default the equally long period just before"`
	BaselineEnd   string `json:"baseline_end,omitempty" jsonschema:"end of the baseline"`
	Limit         int    `json:"limit,omitempty" jsonschema:"most differences, default 20"`
	MaxTokens     int    `json:"max_tokens,omitempty" jsonschema:"approximate size of the reply, default 4000, at most 25000"`
}

type CompareResult struct {
	Notice          string      `json:"notice"`
	Matched         int64       `json:"matched"`
	BaselineMatched int64       `json:"baseline_matched"`
	Changes         CompareData `json:"log_data"`
	Next            string      `json:"next,omitempty"`
}

type CompareData struct {
	Differences []DifferenceInfo `json:"differences" jsonschema:"most surprising first"`
	NewPatterns []PatternInfo    `json:"new_patterns" jsonschema:"messages that the baseline does not have"`
}

type DifferenceInfo struct {
	Kind          string `json:"kind" jsonschema:"new, more, less or gone"`
	Field         string `json:"field"`
	Value         string `json:"value"`
	Count         int64  `json:"count"`
	BaselineCount int64  `json:"baseline_count"`
	Share         string `json:"share"`
	BaselineShare string `json:"baseline_share"`
}

func (s *server) compare(ctx context.Context, c call, in compareIn) (string, *CompareResult, error) {
	res, err := s.API.Compare(ctx, c.p, api.CompareInput{Dataset: in.Dataset, Filter: in.Filter, Start: lenient(in.Start), End: lenient(in.End),
		BaselineStart: lenient(in.BaselineStart), BaselineEnd: lenient(in.BaselineEnd), Limit: in.Limit})
	if err != nil {
		return "", nil, err
	}
	out := &CompareResult{Notice: notice, Matched: res.Matched, BaselineMatched: res.BaselineMatched,
		Changes: CompareData{Differences: []DifferenceInfo{}, NewPatterns: []PatternInfo{}}}
	reply := fmt.Sprintf("%s: %d events in the period, %d in the baseline\n", in.Dataset, res.Matched, res.BaselineMatched)
	switch {
	case res.Matched == 0:
		out.Next = "The period has no matching events. Set start further back or loosen the filter."
	case res.BaselineMatched == 0:
		out.Next = "The baseline has no matching events, so everything looks new. Pick a baseline with traffic, like baseline_start=now-25h, baseline_end=now-24h."
	case len(res.Differences)+len(res.NewPatterns) == 0:
		out.Next = "Nothing stands out: both periods have the same mix of values and messages."
	}
	b := newBudget(in.MaxTokens)
	left := 0
	var body strings.Builder
	if len(res.Differences) > 0 {
		body.WriteString("kind | field | value | count (baseline) | share (baseline)\n")
	}
	for i, d := range res.Differences {
		info := DifferenceInfo{clean(d.Kind), cut(clean(d.Field), 100), cut(clean(d.Value), 200), d.Count, d.BaselineCount, percent(d.Share), percent(d.BaselineShare)}
		line := fmt.Sprintf("%s | %s | %s | %d (%d) | %s (%s)\n", info.Kind, text(info.Field), text(info.Value), info.Count, info.BaselineCount, info.Share, info.BaselineShare)
		if !b.take(len(line)) && i > 0 {
			left = len(res.Differences) - i
			break
		}
		body.WriteString(line)
		out.Changes.Differences = append(out.Changes.Differences, info)
	}
	for i, p := range res.NewPatterns {
		info := patternInfo(p)
		if !b.take(len(info.line())) {
			left += len(res.NewPatterns) - i
			break
		}
		if i == 0 {
			body.WriteString("\nnew messages\n" + patternHead)
		}
		body.WriteString(info.line())
		out.Changes.NewPatterns = append(out.Changes.NewPatterns, info)
	}
	if body.Len() > 0 {
		reply += data(body.String())
	}
	if left > 0 {
		out.Next = strings.TrimSpace(fmt.Sprintf("%s %d less surprising items were cut. Raise max_tokens or add a filter.", out.Next, left))
	}
	return reply + out.Next, out, nil
}

type surroundingIn struct {
	Dataset   string `json:"dataset" jsonschema:"dataset name"`
	EventID   string `json:"event_id" jsonschema:"_id of the event"`
	Before    *int   `json:"before,omitempty" jsonschema:"events before it, default 20, at most 200"`
	After     *int   `json:"after,omitempty" jsonschema:"events after it, default 20, at most 200"`
	MaxTokens int    `json:"max_tokens,omitempty" jsonschema:"approximate size of the reply, default 4000, at most 25000"`
}

type traceIn struct {
	Dataset   string `json:"dataset" jsonschema:"dataset name"`
	TraceID   string `json:"trace_id" jsonschema:"trace_id of the trace"`
	MaxTokens int    `json:"max_tokens,omitempty" jsonschema:"approximate size of the reply, default 4000, at most 25000"`
}

type EventsResult struct {
	Notice string  `json:"notice"`
	Events []Event `json:"log_data"`
	Total  int     `json:"total" jsonschema:"events found, more than in log_data when the reply was cut"`
	Next   string  `json:"next,omitempty"`
}

func (s *server) surrounding(ctx context.Context, c call, in surroundingIn) (string, *EventsResult, error) {
	side := func(n *int) int {
		if n == nil {
			return 20
		}
		return min(max(*n, 0), 200)
	}
	found, err := s.API.Surrounding(ctx, c.p, in.Dataset, in.EventID, side(in.Before), side(in.After))
	if err != nil {
		return "", nil, err
	}
	events := make([]Event, len(found))
	order := make([]int, len(found))
	at := 0
	for i, e := range found {
		events[i], order[i] = event(e, defaultCell), i
		if e.ID == in.EventID {
			at = i
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(abs(a-at), abs(b-at)) })
	return eventsReply(in.Dataset+": events around "+clean(in.EventID), events, order, in.MaxTokens, in.EventID,
		"The events farthest away were cut. Raise max_tokens, or lower before and after.")
}

func abs(n int) int { return max(n, -n) }

func (s *server) trace(ctx context.Context, c call, in traceIn) (string, *EventsResult, error) {
	found, err := s.API.Trace(ctx, c.p, in.Dataset, in.TraceID)
	if err != nil {
		return "", nil, err
	}
	if len(found) == 0 {
		out := &EventsResult{Notice: notice, Events: []Event{}, Next: "No event has this trace_id. Check the dataset, or find ids with where isnotnull(trace_id)."}
		return out.Next + "\n", out, nil
	}
	parents := map[string]string{}
	for _, e := range found {
		if e.Attrs["kind"] == "span" {
			parents[e.SpanID], _ = e.Attrs["parent_span_id"].(string)
		}
	}
	depth := func(e core.Event) (n int) {
		id := e.SpanID
		if e.Attrs["kind"] == "span" {
			id = parents[id]
		}
		for ; n < 12; n++ {
			next, ok := parents[id]
			if !ok {
				break
			}
			id = next
		}
		return n
	}
	events := make([]Event, len(found))
	order := make([]int, len(found))
	for i, e := range found {
		events[i], order[i] = event(e, defaultCell), i
		offset := math.Round(float64(e.Time.Sub(found[0].Time).Microseconds())/10) / 100
		events[i].OffsetMS, events[i].Depth, events[i].TraceID = &offset, depth(e), ""
	}
	bad := func(i int) int {
		if l := found[i].Level; l == "error" || l == "fatal" {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(bad(a), bad(b)) })
	head := fmt.Sprintf("%s: trace %s, started %s, spans %s", in.Dataset, clean(in.TraceID), stamp(found[0].Time), found[len(found)-1].Time.Sub(found[0].Time))
	return eventsReply(head, events, order, in.MaxTokens, "", "Errors were kept first, the latest other events were cut. Raise max_tokens to see all.")
}

func eventsReply(head string, events []Event, order []int, tokens int, mark, whenCut string) (string, *EventsResult, error) {
	out := &EventsResult{Notice: notice, Total: len(events), Events: choose(events, order, newBudget(tokens))}
	if out.Events == nil {
		out.Events = []Event{}
	}
	if len(out.Events) < len(events) {
		out.Next = whenCut
	}
	var body strings.Builder
	for _, e := range out.Events {
		if mark != "" && e.ID == mark {
			body.WriteString("> ")
		}
		body.WriteString(e.line() + "\n")
	}
	return fmt.Sprintf("%s, %d of %d events\n%s%s", head, len(out.Events), out.Total, data(body.String()), out.Next), out, nil
}

var shortTime = regexp.MustCompile(`^-?(\d+(?:s|m|h|d|w))(?: ago)?$`)

// lenient also accepts "15m", "-15m" and "15m ago", which models like to send.
func lenient(s string) string {
	s = strings.TrimSpace(s)
	if m := shortTime.FindStringSubmatch(s); m != nil {
		return "now-" + m[1]
	}
	return s
}

func timeRange(start, end string, now time.Time) (from, to time.Time, err error) {
	to = now
	if end = lenient(end); end != "" {
		if to, err = api.ParseTime(end, now); err != nil {
			return
		}
	}
	from = to.Add(-time.Hour)
	if start = lenient(start); start != "" {
		if from, err = api.ParseTime(start, now); err != nil {
			return
		}
	}
	if !from.Before(to) {
		err = core.Errorf(400, "invalid_range", "start is not before end.", "Use for example start=now-6h and leave end out.")
	}
	return from.UTC(), to.UTC(), err
}
