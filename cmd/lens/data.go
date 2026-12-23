package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

// span is the time range shared by the reading commands.
type span struct{ since, until string }

func (s *span) flags(fs *flag.FlagSet) {
	fs.StringVar(&s.since, "since", "1h", "`time` to start at: 15m, 2h, 7d, now-1h or RFC 3339")
	fs.StringVar(&s.until, "until", "now", "`time` to stop at")
}

// when turns the short form 15m into now-15m. The server understands the rest.
func when(s string) string {
	s = strings.TrimSpace(s)
	if n := len(s); n > 1 && strings.ContainsRune("smhdw", rune(s[n-1])) {
		if _, err := strconv.Atoi(s[:n-1]); err == nil {
			return "now-" + s
		}
	}
	return s
}

type result struct {
	Dataset   string          `json:"dataset"`
	Start     time.Time       `json:"start"`
	End       time.Time       `json:"end"`
	Columns   []core.Column   `json:"columns"`
	Rows      [][]any         `json:"rows"`
	Truncated bool            `json:"truncated"`
	Warnings  []string        `json:"warnings,omitempty"`
	Stats     core.QueryStats `json:"stats"`
}

type queryFlags struct {
	span
	limit  int
	ndjson bool
}

func (q *queryFlags) flags(fs *flag.FlagSet) {
	q.span.flags(fs)
	fs.IntVar(&q.limit, "limit", 1000, "most `rows` to return, at most 50000")
	fs.BoolVar(&q.ndjson, "ndjson", false, "print one JSON object per row")
}

func runQuery(a *app, ctx context.Context, args []string) error {
	var q queryFlags
	fs := flag.NewFlagSet("query", flag.ContinueOnError)
	q.flags(fs)
	pos, err := a.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("query takes one quoted LQL query, or - to read it from stdin")
	}
	text := pos[0]
	if text == "-" {
		b, err := io.ReadAll(io.LimitReader(a.in, 1<<20))
		if err != nil {
			return err
		}
		text = string(b)
	}
	var res result
	in := map[string]any{"query": text, "start": when(q.since), "end": when(q.until), "limit": q.limit}
	if err := a.call(ctx, "POST", "/v1/query", in, &res); err != nil {
		return a.pointAt(text, err)
	}
	if q.ndjson || !a.json {
		for _, w := range res.Warnings {
			fmt.Fprintln(a.err, "warning: "+cell(w))
		}
	}
	if q.ndjson {
		w := bufio.NewWriter(a.out)
		for _, row := range res.Rows {
			writeJSON(w, object(res.Columns, row))
		}
		return w.Flush()
	}
	if a.json {
		writeJSON(a.out, res)
		return nil
	}
	note := fmt.Sprintf("%d rows, %.0f ms, %s scanned", len(res.Rows), res.Stats.ElapsedMS, size(res.Stats.BytesScanned))
	if a.outTTY && dropIDs(&res) {
		note += ". Ids are left out, --json has them"
	}
	head, rows := visible(res)
	a.table(head, rows)
	if res.Truncated {
		note += ". More rows matched: raise --limit or narrow the query"
	}
	fmt.Fprintln(a.err, a.style(a.errTTY, dim, note))
	return nil
}

// dropIDs removes the id columns from whole events. On a terminal they would take the room that the
// messages need. A query that names its columns keeps them.
func dropIDs(res *result) bool {
	id := func(c core.Column) bool { return c.Name == "_id" || c.Name == "trace_id" || c.Name == "span_id" }
	named := func(name string) bool {
		return slices.ContainsFunc(res.Columns, func(c core.Column) bool { return c.Name == name })
	}
	if len(res.Rows) == 0 || !named("_id") || !named("attrs") {
		return false
	}
	for n, row := range res.Rows {
		kept := make([]any, 0, len(row))
		for i, v := range row {
			if !id(res.Columns[i]) {
				kept = append(kept, v)
			}
		}
		res.Rows[n] = kept
	}
	res.Columns = slices.DeleteFunc(res.Columns, id)
	return true
}

// visible turns a result into text cells and drops columns that are empty in every row.
func visible(res result) ([]string, [][]string) {
	var head []string
	var keep []int
	for i, c := range res.Columns {
		for _, r := range res.Rows {
			if r[i] != nil && r[i] != "" {
				head, keep = append(head, c.Name), append(keep, i)
				break
			}
		}
	}
	if keep == nil { // every value is empty, which the reader should see
		for i, c := range res.Columns {
			head, keep = append(head, c.Name), append(keep, i)
		}
	}
	rows := make([][]string, len(res.Rows))
	for n, r := range res.Rows {
		for _, i := range keep {
			s := cell(r[i])
			if res.Columns[i].Type == "datetime" {
				if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
					s = short(t)
				}
			}
			rows[n] = append(rows[n], s)
		}
	}
	return head, rows
}

func object(cols []core.Column, row []any) json.RawMessage {
	var b strings.Builder
	b.WriteByte('{')
	for i, c := range cols {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(c.Name)
		v, _ := json.Marshal(row[i])
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return json.RawMessage(b.String())
}

// pointAt shows where in the query a syntax error is.
func (a *app) pointAt(query string, err error) error {
	e, ok := err.(*core.Error)
	if !ok || a.json || e.Position == nil || *e.Position < 0 || *e.Position > len(query) {
		return err
	}
	pos := *e.Position
	from := strings.LastIndexByte(query[:pos], '\n') + 1
	to := len(query)
	if i := strings.IndexByte(query[pos:], '\n'); i >= 0 {
		to = pos + i
	}
	fmt.Fprintf(a.err, "  %s\n  %s\n", query[from:to], strings.Repeat(" ", len([]rune(query[from:pos])))+a.style(a.errTTY, red, "^"))
	return err
}

type analyseFlags struct {
	span
	where               string
	limit               int
	baseSince, baseTill string
}

func (f *analyseFlags) flags(fs *flag.FlagSet) {
	f.span.flags(fs)
	fs.StringVar(&f.where, "where", "", "LQL `filter`, like 'level == \"error\"'")
	fs.IntVar(&f.limit, "limit", 20, "most `items` to return")
}

func (f *analyseFlags) compareFlags(fs *flag.FlagSet) {
	f.flags(fs)
	fs.StringVar(&f.baseSince, "baseline-since", "", "`time` the baseline starts (default: the equally long period just before)")
	fs.StringVar(&f.baseTill, "baseline-until", "", "`time` the baseline ends")
}

func (f *analyseFlags) body(dataset string) map[string]any {
	m := map[string]any{"dataset": dataset, "start": when(f.since), "end": when(f.until), "limit": f.limit}
	for k, v := range map[string]string{"filter": f.where, "baseline_start": when(f.baseSince), "baseline_end": when(f.baseTill)} {
		if v != "" {
			m[k] = v
		}
	}
	return m
}

func oneDataset(cmd string, pos []string) (string, error) {
	if len(pos) != 1 {
		return "", usagef("%s takes one dataset name. List them with lens datasets", cmd)
	}
	return pos[0], nil
}

func runPatterns(a *app, ctx context.Context, args []string) error {
	var f analyseFlags
	fs := flag.NewFlagSet("patterns", flag.ContinueOnError)
	f.flags(fs)
	pos, err := a.parse(fs, args)
	if err != nil {
		return err
	}
	ds, err := oneDataset("patterns", pos)
	if err != nil {
		return err
	}
	var res core.PatternResult
	if err := a.call(ctx, "POST", "/v1/patterns", f.body(ds), &res); err != nil {
		return err
	}
	if a.json {
		writeJSON(a.out, res)
		return nil
	}
	a.printPatterns(res.Patterns)
	note := fmt.Sprintf("%d events matched", res.Matched)
	if res.Sampled {
		note += ", clustered from a sample"
	}
	fmt.Fprintln(a.err, a.style(a.errTTY, dim, note))
	return nil
}

func (a *app) printPatterns(ps []core.Pattern) {
	rows := make([][]string, len(ps))
	for i, p := range ps {
		rows[i] = []string{strconv.FormatInt(p.Count, 10), percent(p.Share), strings.Join(p.Levels, ","),
			printable(strings.Join(p.Services, ",")), short(p.Last), printable(p.Template)}
	}
	a.table([]string{"count", "share", "level", "service", "last seen", "pattern"}, rows)
}

func percent(f float64) string { return fmt.Sprintf("%.1f%%", f*100) }

func runCompare(a *app, ctx context.Context, args []string) error {
	var f analyseFlags
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	f.compareFlags(fs)
	pos, err := a.parse(fs, args)
	if err != nil {
		return err
	}
	ds, err := oneDataset("compare", pos)
	if err != nil {
		return err
	}
	var res core.CompareResult
	if err := a.call(ctx, "POST", "/v1/compare", f.body(ds), &res); err != nil {
		return err
	}
	if a.json {
		writeJSON(a.out, res)
		return nil
	}
	rows := make([][]string, len(res.Differences))
	for i, d := range res.Differences {
		rows[i] = []string{d.Kind, printable(d.Field), printable(d.Value), strconv.FormatInt(d.BaselineCount, 10),
			strconv.FormatInt(d.Count, 10), percent(d.BaselineShare), percent(d.Share)}
	}
	a.table([]string{"kind", "field", "value", "before", "now", "share before", "share now"}, rows)
	if len(res.NewPatterns) > 0 {
		fmt.Fprintln(a.out, "\nNew messages")
		a.printPatterns(res.NewPatterns)
	}
	fmt.Fprintln(a.err, a.style(a.errTTY, dim, fmt.Sprintf("%d events now, %d in the baseline", res.Matched, res.BaselineMatched)))
	return nil
}

func runFields(a *app, ctx context.Context, args []string) error {
	pos, err := a.parse(flag.NewFlagSet("fields", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	ds, err := oneDataset("fields", pos)
	if err != nil {
		return err
	}
	var res struct {
		Items []core.Field `json:"items"`
	}
	if err := a.call(ctx, "GET", "/v1/datasets/"+url.PathEscape(ds)+"/fields", nil, &res); err != nil {
		return err
	}
	if a.json {
		writeJSON(a.out, res)
		return nil
	}
	rows := make([][]string, len(res.Items))
	for i, f := range res.Items {
		rows[i] = []string{printable(f.Name), f.Type, strconv.FormatInt(f.Count, 10), printable(strings.Join(f.Examples, ", "))}
	}
	a.table([]string{"field", "type", "events", "examples"}, rows)
	return nil
}

type dataset struct {
	Name          string             `json:"name"`
	Description   string             `json:"description"`
	RetentionDays int                `json:"retention_days"`
	CreatedAt     time.Time          `json:"created_at"`
	Stats         *core.DatasetStats `json:"stats"`
}

type datasetFlags struct {
	description, confirm string
	retention            int
}

func (f *datasetFlags) flags(fs *flag.FlagSet) {
	fs.StringVar(&f.description, "description", "", "`text` shown next to the name, for create")
	fs.IntVar(&f.retention, "retention", 0, "`days` to keep events, for create")
	fs.StringVar(&f.confirm, "confirm", "", "repeat the dataset `name`, for delete")
}

func runDatasets(a *app, ctx context.Context, args []string) error {
	var f datasetFlags
	fs := flag.NewFlagSet("datasets", flag.ContinueOnError)
	f.flags(fs)
	pos, err := a.parse(fs, args)
	if err != nil {
		return err
	}
	switch {
	case len(pos) == 0 || (len(pos) == 1 && pos[0] == "list"):
		var res struct {
			Items []dataset `json:"items"`
		}
		if err := a.call(ctx, "GET", "/v1/datasets", nil, &res); err != nil {
			return err
		}
		if a.json {
			writeJSON(a.out, res)
			return nil
		}
		rows := make([][]string, len(res.Items))
		for i, d := range res.Items {
			s := d.Stats
			if s == nil {
				s = &core.DatasetStats{}
			}
			rows[i] = []string{d.Name, strconv.FormatInt(s.Events, 10), size(s.StoredBytes), local(s.LastEvent),
				strconv.Itoa(d.RetentionDays) + "d", printable(d.Description)}
		}
		a.table([]string{"dataset", "events", "stored", "last event", "kept", "description"}, rows)
		return nil
	case len(pos) == 2 && pos[0] == "create":
		in := map[string]any{"name": pos[1]}
		if f.description != "" {
			in["description"] = f.description
		}
		if f.retention != 0 {
			in["retention_days"] = f.retention
		}
		var d dataset
		if err := a.call(ctx, "POST", "/v1/datasets", in, &d); err != nil {
			return err
		}
		return a.done(d, "Created "+d.Name+". Events are kept for "+strconv.Itoa(d.RetentionDays)+" days.")
	case len(pos) == 2 && pos[0] == "delete":
		if f.confirm != pos[1] {
			return usagef("this deletes every event in %s for good. To go ahead: lens datasets delete %s --confirm %s", pos[1], pos[1], pos[1])
		}
		name := url.PathEscape(pos[1])
		if err := a.call(ctx, "DELETE", "/v1/datasets/"+name+"?confirm="+url.QueryEscape(f.confirm), nil, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"deleted": pos[1]}, "Deleted "+pos[1]+".")
	}
	return usagef("use lens datasets, lens datasets create <name> or lens datasets delete <name>")
}

// done prints the result of a change: v as JSON, or a sentence.
func (a *app) done(v any, sentence string) error {
	if a.json {
		writeJSON(a.out, v)
	} else {
		fmt.Fprintln(a.out, sentence)
	}
	return nil
}
