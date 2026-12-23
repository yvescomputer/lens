package engine

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/lql"
)

const (
	clusterSample = 200_000 // messages clustered per window
	maxCompared   = 100     // attributes looked at by Compare
)

type window struct{ start, end time.Time }

func (w window) sql(col string) string {
	return fmt.Sprintf("(%s >= make_timestamp(%d) AND %s < make_timestamp(%d))", col, w.start.UnixMicro(), col, w.end.UnixMicro())
}

// events prepares a statement over the filtered events of some windows. operators project
// the columns o0, o1, ... that the caller's SQL uses.
func (e *Engine) prepare(ctx context.Context, ref core.DatasetRef, filter string, windows []window, operators func(*schema) string) (*view, string, []any, error) {
	start, end := windows[0].start, windows[0].end
	for _, w := range windows {
		start, end = earlierOf(start, w.start), laterOf(end, w.end)
	}
	var p *lql.Plan
	p, v, err := e.plan(ctx, ref, func(s lql.Schema) (*lql.Plan, error) {
		return lql.CompileFilter(filter, operators(s.(*schema)), lql.Options{Now: time.Now().UTC(), Start: start, End: end, Schema: s, Raw: true})
	})
	if err != nil {
		return nil, "", nil, err
	}
	// Leave out what lies between the windows.
	var conds []string
	for _, w := range windows {
		conds = append(conds, w.sql("_time"))
	}
	cond := "(" + strings.Join(conds, " OR ") + ")"
	v.sources = slices.DeleteFunc(v.sources, func(s *source) bool {
		if s.where != "" {
			s.where += " AND " + cond
		} else {
			s.where = cond
		}
		return s.seg != nil && !slices.ContainsFunc(windows, func(w window) bool {
			return s.seg.min < w.end.UnixMicro() && s.seg.max >= w.start.UnixMicro()
		})
	})
	from, err := v.from(p)
	if err != nil {
		v.close()
		return nil, "", nil, err
	}
	stmt, args := p.SQL(from)
	return v, stmt, args, nil
}

const messageColumns = "project _time, _id, level, service, message"

// cluster feeds the messages of one window into d. weight is how many events one clustered
// message stands for.
func (v *view) cluster(ctx context.Context, d *drain, sql string, args []any, w window, each func(c *cluster, at time.Time, level, service string, weight int64)) (matched int64, sampled bool, err error) {
	from := " FROM (" + sql + ") WHERE " + w.sql("o0")
	if err := v.e.db.QueryRowContext(ctx, "SELECT count(*)"+from, args...).Scan(&matched); err != nil {
		return 0, false, err
	}
	weight := int64(1)
	if matched > clusterSample {
		weight = (matched + clusterSample - 1) / clusterSample
		// Choosing by id gives the same sample every time.
		from += " AND hash(o1) % " + strconv.FormatInt(weight, 10) + " = 0"
	}
	rows, err := v.e.db.QueryContext(ctx, "SELECT o0, coalesce(o1, ''), coalesce(o2, ''), left(coalesce(o3, ''), 200), left(coalesce(o4, ''), 1000)"+from, args...)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var at time.Time
		var id, level, service, message string
		if err := rows.Scan(&at, &id, &level, &service, &message); err != nil {
			return 0, false, err
		}
		c := d.add(message)
		if c.id == "" {
			c.id, c.sample = id, shorten(message, 500)
		}
		each(c, at.UTC(), level, service, weight)
	}
	return matched, weight > 1, rows.Err()
}

func (e *Engine) Patterns(ctx context.Context, req core.PatternRequest) (*core.PatternResult, error) {
	start, end, err := timeRange(req.Start, req.End)
	if err != nil {
		return nil, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 20
	}
	ctx, done, err := e.slot(ctx, req.Dataset.OrgID)
	if err != nil {
		return nil, err
	}
	defer done()
	w := window{start, end}
	v, sql, args, err := e.prepare(ctx, req.Dataset, req.Filter, []window{w}, func(*schema) string { return messageColumns })
	if err != nil {
		return nil, err
	}
	defer v.close()
	d := newDrain()
	width := max(end.Sub(start)/histoBuckets, 1)
	var total int64
	matched, sampled, err := v.cluster(ctx, d, sql, args, w, func(c *cluster, at time.Time, level, service string, n int64) {
		c.record(at, level, service, n)
		c.histo[min(max(int(at.Sub(start)/width), 0), histoBuckets-1)] += n
		total += n
	})
	if err != nil {
		return nil, queryError(ctx, e.log, err)
	}
	res := &core.PatternResult{Patterns: []core.Pattern{}, Matched: matched, Sampled: sampled}
	for _, c := range d.top(limit) {
		res.Patterns = append(res.Patterns, c.pattern(total))
	}
	return res, nil
}

// top joins clusters that ended up with the same template and returns the largest.
func (d *drain) top(limit int) []*cluster {
	byTemplate := map[string]*cluster{}
	var out []*cluster
	for _, c := range d.all {
		t := strings.Join(c.tokens, " ")
		o := byTemplate[t]
		if o == nil {
			byTemplate[t] = c
			out = append(out, c)
			continue
		}
		o.count += c.count
		o.baseline += c.baseline
		o.first, o.last = earlierOf(o.first, c.first), laterOf(o.last, c.last)
		for k, n := range c.levels {
			o.levels[k] += n
		}
		for k, n := range c.services {
			o.services[k] += n
		}
		for i, n := range c.histo {
			o.histo[i] += n
		}
	}
	slices.SortStableFunc(out, func(a, b *cluster) int { return cmp.Compare(b.count, a.count) })
	return out[:min(limit, len(out))]
}

func (e *Engine) Compare(ctx context.Context, req core.CompareRequest) (*core.CompareResult, error) {
	start, end, err := timeRange(req.Start, req.End)
	if err != nil {
		return nil, err
	}
	base := window{req.BaselineStart, req.BaselineEnd}
	if base.end.IsZero() {
		base.end = start
	}
	if base.start.IsZero() {
		base.start = base.end.Add(-end.Sub(start))
	}
	if base.start, base.end, err = timeRange(base.start, base.end); err != nil {
		return nil, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 20
	}
	ctx, done, err := e.slot(ctx, req.Dataset.OrgID)
	if err != nil {
		return nil, err
	}
	defer done()
	cur := window{start, end}
	res := &core.CompareResult{Differences: []core.Difference{}, NewPatterns: []core.Pattern{}}
	if err := e.compareFields(ctx, req, cur, base, limit, res); err != nil {
		return nil, queryError(ctx, e.log, err)
	}
	if err := e.comparePatterns(ctx, req, cur, base, limit, res); err != nil {
		return nil, queryError(ctx, e.log, err)
	}
	return res, nil
}

type comparedField struct {
	name    string // as written in a query
	numeric bool
	bucket  bool // compare orders of magnitude, because nearly every value is different
	skip    bool
}

// compareFields finds values whose share of events changed. It first measures how many
// different values each attribute has, because counting every unique id is expensive and
// says nothing.
func (e *Engine) compareFields(ctx context.Context, req core.CompareRequest, cur, base window, limit int, res *core.CompareResult) error {
	fields := []*comparedField{{name: "level"}, {name: "service"}}
	v, sql, args, err := e.prepare(ctx, req.Dataset, req.Filter, []window{cur, base}, func(s *schema) string {
		e.mu.Lock()
		defer e.mu.Unlock()
		var catalog map[string]*fieldStat
		if d := e.datasets[req.Dataset.ID]; d != nil {
			catalog = d.catalog.Fields
		}
		paths := sortedKeys(catalog)
		slices.SortStableFunc(paths, func(a, b string) int { return cmp.Compare(catalog[b].total(), catalog[a].total()) })
		ops := "project _time, tostring(level), tostring(service)"
		for _, p := range paths {
			if len(fields) >= maxCompared || catalog[p].has(typeJSON) {
				continue
			}
			t := s.fields[queryName(p)].Type
			fields = append(fields, &comparedField{name: displayName(p), numeric: t == lql.Long || t == lql.Real})
			ops += ", tostring(" + lqlPath(p) + ")"
		}
		return ops
	})
	if err != nil {
		return err
	}
	defer v.close()
	from := " FROM (SELECT *, " + cur.sql("o0") + " AS cur FROM (" + sql + "))"
	sel := "SELECT count(*) FILTER (WHERE cur), count(*) FILTER (WHERE NOT cur)"
	for i := range fields {
		sel += fmt.Sprintf(", count(o%d), approx_count_distinct(o%d)", i+1, i+1)
	}
	counts := make([]int64, 2+2*len(fields))
	ptrs := make([]any, len(counts))
	for i := range counts {
		ptrs[i] = &counts[i]
	}
	if err := e.db.QueryRowContext(ctx, sel+from, args...).Scan(ptrs...); err != nil {
		return err
	}
	res.Matched, res.BaselineMatched = counts[0], counts[1]
	if res.Matched == 0 || res.BaselineMatched == 0 {
		return nil // nothing to compare with
	}
	var items []string
	for i, f := range fields {
		n, distinct := counts[2+2*i], counts[3+2*i]
		col := "o" + strconv.Itoa(i+1)
		if n == 0 {
			continue
		}
		if distinct > 5000 || distinct > 100 && float64(distinct) > 0.2*float64(n) || f.numeric && distinct > 50 {
			if !f.numeric {
				continue
			}
			f.bucket = true
			col = "(CASE WHEN lens_num(" + col + ") > 0 THEN lens_real(pow(10, floor(log10(lens_num(" + col + "))))) WHEN lens_num(" + col + ") = 0 THEN '0' WHEN lens_num(" + col + ") < 0 THEN '-' END)"
		}
		items = append(items, fmt.Sprintf("struct_pack(f := %d, v := left(%s, 200))", i, col))
	}
	rows, err := e.db.QueryContext(ctx, "SELECT x.f, x.v, count(*) FILTER (WHERE cur), count(*) FILTER (WHERE NOT cur) FROM (SELECT cur, unnest(["+
		strings.Join(items, ", ")+"]) AS x"+from+") WHERE x.v IS NOT NULL GROUP BY 1, 2", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	tests := 0
	for rows.Next() {
		var f int
		d := core.Difference{}
		if err := rows.Scan(&f, &d.Value, &d.Count, &d.BaselineCount); err != nil {
			return err
		}
		tests++
		d.Field = fields[f].name
		if fields[f].bucket {
			d.Value = bucketLabel(d.Value)
		}
		d.Share = float64(d.Count) / float64(res.Matched)
		d.BaselineShare = float64(d.BaselineCount) / float64(res.BaselineMatched)
		d.Score = surprise(d.Count, res.Matched, d.BaselineCount, res.BaselineMatched)
		d.Kind = changeKind(d)
		if d.Kind != "" {
			res.Differences = append(res.Differences, d)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// 10.8 is the 0.1% level for one test; looking at many values needs a higher bar.
	bar := 10.8 + 2*math.Log(float64(max(tests, 1)))
	res.Differences = slices.DeleteFunc(res.Differences, func(d core.Difference) bool { return d.Score < bar })
	slices.SortFunc(res.Differences, func(a, b core.Difference) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.Field, b.Field), cmp.Compare(a.Value, b.Value))
	})
	res.Differences = res.Differences[:min(limit, len(res.Differences))]
	return nil
}

// lqlPath writes a stored path so that the query compiler finds exactly this name.
func lqlPath(p string) string {
	name := queryName(p)
	return "['" + strings.ReplaceAll(strings.ReplaceAll(name, `\`, `\\`), "'", `\'`) + "']"
}

func bucketLabel(low string) string {
	if low == "-" {
		return "less than 0"
	}
	f, err := strconv.ParseFloat(low, 64)
	if err != nil || f == 0 {
		return low
	}
	return low + " to " + strconv.FormatFloat(f*10, 'f', -1, 64)
}

// surprise is the log-likelihood ratio (G test) of a value being equally common in both
// windows. Unlike a ratio of shares it grows with the evidence, so three events against
// none rank below a clear shift in thousands.
func surprise(a, n, b, m int64) float64 {
	total := float64(n + m)
	term := func(observed, row, col int64) float64 {
		if observed == 0 {
			return 0
		}
		return float64(observed) * math.Log(float64(observed)*total/(float64(row)*float64(col)))
	}
	with, without := a+b, n+m-a-b
	g := 2 * (term(a, n, with) + term(b, m, with) + term(n-a, n, without) + term(m-b, m, without))
	return math.Round(max(g, 0)*100) / 100
}

// changeKind names the change, or returns "" when it is too small to matter, which a large
// number of events would otherwise make significant.
func changeKind(d core.Difference) string {
	switch {
	case d.BaselineCount == 0:
		return "new"
	case d.Count == 0:
		return "gone"
	}
	ratio := d.Share / d.BaselineShare
	if math.Abs(d.Share-d.BaselineShare) < 0.02 && ratio < 1.5 && ratio > 1/1.5 {
		return ""
	}
	if ratio > 1 {
		return "more"
	}
	return "less"
}

// comparePatterns finds message templates that the baseline does not have.
func (e *Engine) comparePatterns(ctx context.Context, req core.CompareRequest, cur, base window, limit int, res *core.CompareResult) error {
	if res.Matched == 0 || res.BaselineMatched == 0 {
		return nil
	}
	v, sql, args, err := e.prepare(ctx, req.Dataset, req.Filter, []window{cur, base}, func(*schema) string { return messageColumns })
	if err != nil {
		return err
	}
	defer v.close()
	d := newDrain()
	if _, _, err := v.cluster(ctx, d, sql, args, base, func(c *cluster, _ time.Time, _, _ string, n int64) { c.baseline += n }); err != nil {
		return err
	}
	for _, c := range d.all { // samples and ids must come from the current window
		c.id, c.sample = "", ""
	}
	width := max(cur.end.Sub(cur.start)/histoBuckets, 1)
	var total int64
	_, _, err = v.cluster(ctx, d, sql, args, cur, func(c *cluster, at time.Time, level, service string, n int64) {
		c.record(at, level, service, n)
		c.histo[min(max(int(at.Sub(cur.start)/width), 0), histoBuckets-1)] += n
		total += n
	})
	if err != nil {
		return err
	}
	for _, c := range d.top(len(d.all)) {
		if c.baseline == 0 && c.count > 0 && len(res.NewPatterns) < limit {
			res.NewPatterns = append(res.NewPatterns, c.pattern(total))
		}
	}
	return nil
}
