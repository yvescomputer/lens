package engine

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/lql"
)

const (
	queryTimeout   = 30 * time.Second
	defaultRows    = 1000
	maxRows        = 50000
	maxResultBytes = 64 << 20
	maxSourceSQL   = 4 << 20 // DuckDB takes about 100 bytes of memory for each one, outside its own limit
)

// share is the part of the query slots that one org may use.
type share struct {
	slots chan struct{}
	users int // running and waiting, guarded by Engine.mu
}

// slot waits for a free query slot and bounds the time of one query, waiting included. An org
// gets at most half of the slots, so that slow queries of one leave room for the others.
func (e *Engine) slot(ctx context.Context, org string) (context.Context, func(), error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	e.mu.Lock()
	own := e.shares[org]
	if own == nil {
		own = &share{slots: make(chan struct{}, cap(e.slots)/2)}
		e.shares[org] = own
	}
	own.users++
	e.mu.Unlock()
	var held []chan struct{}
	done := func() {
		cancel()
		for _, c := range held {
			<-c
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		if own.users--; own.users == 0 {
			delete(e.shares, org)
		}
	}
	for _, c := range []chan struct{}{own.slots, e.slots} {
		select {
		case c <- struct{}{}:
			held = append(held, c)
		case <-ctx.Done():
			defer done()
			if ctx.Err() == context.DeadlineExceeded {
				return nil, nil, core.Errorf(429, "too_many_queries", "The server is busy with other queries.", "Try again in a few seconds.")
			}
			return nil, nil, ctx.Err()
		}
	}
	return ctx, done, nil
}

func timeRange(start, end time.Time) (time.Time, time.Time, error) {
	if end.IsZero() {
		end = time.Now()
	}
	if start.IsZero() {
		start = end.Add(-time.Hour)
	}
	if !start.Before(end) {
		return start, end, core.Errorf(400, "invalid_range", "The start of the range is not before its end.", "Send start and end such as now-1h and now.")
	}
	return start.UTC(), end.UTC(), nil
}

func (e *Engine) Query(ctx context.Context, req core.QueryRequest) (*core.QueryResult, error) {
	began := time.Now()
	start, end, err := timeRange(req.Start, req.End)
	if err != nil {
		return nil, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultRows
	}
	limit = min(limit, maxRows)
	name, err := lql.DatasetOf(req.Query)
	if err != nil {
		return nil, err
	}
	ref, err := req.Resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	ctx, done, err := e.slot(ctx, ref.OrgID)
	if err != nil {
		return nil, err
	}
	defer done()
	plan, view, err := e.plan(ctx, ref, func(s lql.Schema) (*lql.Plan, error) {
		return lql.Compile(req.Query, lql.Options{Now: time.Now().UTC(), Start: start, End: end, Schema: s, Limit: limit})
	})
	if err != nil {
		return nil, err
	}
	defer view.close()
	rows, more, err := view.run(ctx, plan, limit)
	if err != nil {
		return nil, err
	}
	res := &core.QueryResult{Dataset: ref.Name, Start: start, End: end, Rows: rows, Truncated: more, Warnings: plan.Warnings, Stats: view.stats()}
	for _, c := range plan.Columns {
		res.Columns = append(res.Columns, core.Column{Name: c.Name, Type: string(c.Type)})
	}
	res.Stats.ElapsedMS = math.Round(float64(time.Since(began).Microseconds())/10) / 100
	return res, nil
}

// view is a consistent set of hot tables and segments of one dataset, held for reading.
type view struct {
	e       *Engine
	schema  *schema
	gens    []*gen
	segs    []*segment
	sources []*source
	visible int64
	hot     int64 // rows in gens
	max     int   // bytes of attributes in a result
}

// plan compiles against the dataset's fields and opens the sources the time range needs.
func (e *Engine) plan(ctx context.Context, ref core.DatasetRef, compile func(lql.Schema) (*lql.Plan, error)) (*lql.Plan, *view, error) {
	d, err := e.lookup(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	if d == nil {
		p, err := compile(&schema{})
		return p, &view{e: e, schema: &schema{}, max: maxResultBytes}, err
	}
	e.mu.Lock()
	sch := d.names()
	e.mu.Unlock()
	p, err := compile(sch)
	if err != nil {
		return nil, nil, err
	}
	v, err := e.view(ctx, d, sch, p.Start, p.End)
	return p, v, err
}

func (e *Engine) view(ctx context.Context, d *dataset, sch *schema, start, end time.Time) (*view, error) {
	lo, hi := start.UnixMicro(), end.UnixMicro() // hi is exclusive
	v := &view{e: e, schema: sch, max: maxResultBytes}
	e.mu.Lock()
	v.visible = d.visible
	for _, g := range []*gen{d.sealed, d.active} {
		if g == nil {
			continue
		}
		src := &source{rel: g.table, loc: "rowid", json: "attrs"}
		var first, last int64 = math.MaxInt64, math.MinInt64
		for _, s := range g.parts {
			src.stats = append(src.stats, s)
			first, last = min(first, s.min), max(last, s.max)
		}
		if first >= hi || last < lo {
			continue
		}
		g.refs++
		src.fields = catalogOf(src.stats)
		v.gens, v.sources, v.hot = append(v.gens, g), append(v.sources, src), v.hot+rowsOf(src.stats)
	}
	for _, s := range d.segs {
		if s.min < hi && s.max >= lo {
			s.refs++
			v.segs = append(v.segs, s)
		}
	}
	e.mu.Unlock()
	lost, err := e.bring(ctx, v.segs)
	if err != nil {
		v.close()
		return nil, err
	}
	if lost != nil {
		e.forget(d, lost)
		v.segs = without(v.segs, lost)
		e.release(nil, lost)
	}
	if err := e.registerKeys(ctx, d, v.segs); err != nil {
		v.close()
		return nil, err
	}
	for _, s := range v.segs {
		v.sources = append(v.sources, e.segmentSource(s, true))
	}
	where := fmt.Sprintf("_time >= make_timestamp(%d) AND _time < make_timestamp(%d)", lo, hi)
	for _, s := range v.sources {
		if s.seg == nil || s.seg.min < lo || s.seg.max >= hi {
			s.where = where
		}
	}
	return v, nil
}

func (v *view) close() { v.e.release(v.gens, v.segs) }

func (v *view) stats() core.QueryStats {
	st := core.QueryStats{RowsScanned: v.hot, Segments: len(v.segs)}
	for _, s := range v.segs {
		st.RowsScanned += s.rows
		st.BytesScanned += s.bytes
	}
	return st
}

func (e *Engine) segmentSource(s *segment, rowNumber bool) *source {
	args := ", encryption_config = {footer_key: " + quote(keyName(s.slot)) + "}"
	if rowNumber {
		args += ", file_row_number = true"
	}
	return &source{rel: "read_parquet(" + quote(filepath.Join(e.segDir, s.path)) + args + ")", loc: "file_row_number", json: "rest", seg: s}
}

// registerKeys makes the keys of segments known to DuckDB.
func (e *Engine) registerKeys(ctx context.Context, d *dataset, segs []*segment) error {
	d.loadMu.Lock()
	defer d.loadMu.Unlock()
	var key []byte
	for _, s := range segs {
		if s.slot >= 0 {
			continue
		}
		if key == nil {
			var err error
			if key, err = e.opt.Keys.DataKey(ctx, d.org); err != nil {
				return err
			}
		}
		k, err := segmentKey(key, s.id)
		if err != nil {
			return err
		}
		if s.slot, err = e.keys.add(ctx, k); err != nil {
			return err
		}
	}
	return nil
}

// from builds the relation a plan reads: every source mapped to the same columns.
func (v *view) from(p *lql.Plan) (string, error) {
	var parts []string
	size := 0
	for i, s := range v.sources {
		parts = append(parts, v.selectFrom(p, s, i))
		if size += len(parts[i]); size > maxSourceSQL {
			return "", core.Errorf(400, "query_too_large", "The query reads too many fields from too many files.", "Use a shorter time range, or name single fields such as http.status and not whole objects such as http.")
		}
	}
	if parts == nil {
		empty := &source{rel: "(SELECT NULL::TIMESTAMP AS _time, NULL::VARCHAR AS _id, NULL::VARCHAR AS level, NULL::VARCHAR AS service, NULL::VARCHAR AS message, NULL::VARCHAR AS trace_id, NULL::VARCHAR AS span_id, 0::BIGINT AS rowid, NULL::VARCHAR AS attrs)",
			loc: "rowid", json: "attrs", where: "false"}
		return v.selectFrom(p, empty, 0), nil
	}
	return strings.Join(parts, " UNION ALL "), nil
}

// A locator is the number of the source and the row in it.
const locatorShift = 40

func (v *view) selectFrom(p *lql.Plan, s *source, number int) string {
	var b strings.Builder
	b.WriteString("SELECT " + coreSelect)
	if p.Locator {
		b.WriteString(", (" + strconv.FormatInt(int64(number)<<locatorShift, 10) + " + " + s.loc + ")::BIGINT AS _loc")
	}
	if p.Attrs {
		b.WriteString(", " + s.attrs() + " AS attrs")
	}
	for i, a := range p.Accesses {
		b.WriteString(", " + v.access(s, a) + " AS f" + strconv.Itoa(i))
	}
	b.WriteString(" FROM " + s.rel)
	if s.where != "" {
		b.WriteString(" WHERE " + s.where)
	}
	return b.String()
}

func (v *view) access(s *source, a lql.Access) string {
	param := "$" + strconv.Itoa(a.Param) + "::VARCHAR"
	if a.Kind == lql.KindSearch {
		return s.search(a.Name, param)
	}
	paths := v.schema.paths[a.Name]
	if paths == nil {
		// Not in the catalog: the field is new, or the dataset has too many to list.
		paths = lql.StoredPaths(a.Name)
	}
	sub := ""
	if a.Param > 0 {
		sub = param
	}
	var values []string
	for _, p := range paths {
		values = append(values, s.read(p, sub, a.Kind)...)
	}
	if sub == "" && (a.Kind == lql.KindJSON || a.Kind == lql.KindText) {
		if o := s.object(v.schema.children[a.Name]); o != "" {
			values = append(values, o)
		}
	}
	return coalesce(values, kindTypes[a.Kind])
}

// object assembles an object from the attributes below it, keeping their stored paths.
func (s *source) object(inside []child) string {
	var members []string
	for _, c := range inside {
		if values := s.read(c.path, "", lql.KindJSON); values != nil {
			members = append(members, quote(c.rel)+", CAST("+coalesce(values, "VARCHAR")+" AS JSON)")
		}
	}
	if members == nil {
		return ""
	}
	return "nullif(CAST(json_merge_patch('{}', json_object(" + strings.Join(members, ", ") + ")) AS VARCHAR), '{}')"
}

// search tests whether any value of an event contains text; needle is SQL and lower case.
func (s *source) search(text, needle string) string {
	var tests []string
	in := func(x string) { tests = append(tests, "contains(lower("+x+"), "+needle+")") }
	for _, c := range []string{"message", "service", "level", "_id", "trace_id", "span_id"} {
		in(c)
	}
	if s.seg != nil {
		numeric := strings.Trim(text, "0123456789.e+-") == ""
		boolean := strings.Contains("true false", text)
		for i, c := range s.seg.meta.Cols {
			if c.Type == "s" || c.Type == "j" || c.Type == "b" && boolean || (c.Type == "i" || c.Type == "d") && numeric {
				in(fromColumn(colName(i), c.Type, lql.KindText))
			}
		}
	}
	values := "len(list_filter(json_extract_string(" + s.json + ", '$.*'), lambda v: contains(lower(v), " + needle + "))) > 0"
	if plainJSON(text) { // cheap test on the whole document first
		values = "(contains(lower(" + s.json + "), " + needle + ") AND " + values + ")"
	}
	return "coalesce(" + strings.Join(append(tests, values), " OR ") + ", false)"
}

// plainJSON reports whether text looks the same inside a JSON string.
func plainJSON(text string) bool {
	for i := range len(text) {
		if c := text[i]; c < 0x20 || c >= 0x7f || c == '"' || c == '\\' || c == '/' {
			return false
		}
	}
	return true
}

// run executes a plan and returns at most limit rows.
func (v *view) run(ctx context.Context, p *lql.Plan, limit int) (out [][]any, more bool, err error) {
	from, err := v.from(p)
	if err != nil {
		return nil, false, err
	}
	stmt, args := p.SQL(from)
	rows, err := v.e.db.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, false, queryError(ctx, v.e.log, err)
	}
	defer rows.Close()
	out = [][]any{}
	cells, ptrs := make([]any, len(p.Columns)), make([]any, len(p.Columns))
	for i := range cells {
		ptrs[i] = &cells[i]
	}
	size := 0
	for rows.Next() {
		if len(out) == limit || size > v.max {
			more = true
			break
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, false, queryError(ctx, v.e.log, err)
		}
		r := make([]any, len(cells))
		for i, c := range cells {
			r[i] = present(c, p.Columns[i])
			size += weight(r[i])
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, false, queryError(ctx, v.e.log, err)
	}
	rows.Close()
	for i, c := range p.Columns {
		if c.Attrs {
			cut, err := v.hydrate(ctx, out, i, c.Hidden)
			if err != nil {
				return nil, false, queryError(ctx, v.e.log, err)
			}
			if cut < len(out) {
				out, more = out[:cut], true
			}
		}
	}
	return out, more, nil
}

// present converts a database value to its form in a result.
func present(c any, col lql.Column) any {
	switch x := c.(type) {
	case nil:
		return nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil
		}
	case time.Time:
		return x.UTC()
	case int64:
		if col.Type == lql.Timespan {
			return (time.Duration(x) * time.Microsecond).String()
		}
	case string:
		if col.Type != lql.Dynamic {
			return x
		}
		j, err := decodeJSON(x)
		if err != nil {
			return x
		}
		if m, ok := j.(map[string]any); ok && col.Flat {
			return nest(m, nil)
		}
		return numbers(j)
	}
	return c
}

// hydrate replaces row locators by the attributes of the event. Doing this after sorting
// and limiting saves assembling attributes for rows nobody sees. It returns how many rows
// fit the size limit.
func (v *view) hydrate(ctx context.Context, rows [][]any, col int, hidden []string) (int, error) {
	bySource := map[int64][]int64{}
	where := make(map[int64]int, len(rows))
	for i, r := range rows {
		loc := r[col].(int64)
		bySource[loc>>locatorShift] = append(bySource[loc>>locatorShift], loc&(1<<locatorShift-1))
		where[loc] = i
	}
	size, cut, sizes := 0, len(rows), make([]int, len(rows))
	set := func(n, id int64, doc sql.NullString) error {
		i := where[n<<locatorShift|id]
		if i >= cut {
			return nil
		}
		attrs := map[string]any{}
		if doc.Valid {
			flat, err := decodeJSON(doc.String)
			if err != nil {
				return err
			}
			attrs = nest(flat.(map[string]any), hidden)
		}
		size -= sizes[i] // of an attempt that ran out of memory
		sizes[i] = weight(attrs)
		// Rows arrive in storage order, so make room by giving up the last rows of the result.
		for size += sizes[i]; size > v.max && cut > 1; size -= sizes[cut] {
			cut--
			rows[cut][col] = nil
		}
		if i < cut {
			rows[i][col] = attrs
		}
		return nil
	}
	var load func(n int64, ids []int64) error
	load = func(n int64, ids []int64) error {
		s := v.sources[n]
		var list strings.Builder
		for i, id := range ids {
			if i > 0 {
				list.WriteByte(',')
			}
			list.WriteString(strconv.FormatInt(id, 10))
		}
		err := func() error {
			res, err := v.e.db.QueryContext(ctx, "SELECT "+s.loc+", "+s.attrs()+" FROM "+s.rel+" WHERE "+s.loc+" IN ("+list.String()+")")
			if err != nil {
				return err
			}
			defer res.Close()
			for res.Next() {
				var id int64
				var doc sql.NullString
				if err := res.Scan(&id, &doc); err != nil {
					return err
				}
				if err := set(n, id, doc); err != nil {
					return err
				}
			}
			return res.Err()
		}()
		if outOfMemory(err) && len(ids) > 1 { // large events: fewer at once
			half := len(ids) / 2
			if err := load(n, ids[:half]); err != nil {
				return err
			}
			return load(n, ids[half:])
		}
		return err
	}
	for n, ids := range bySource {
		slices.Sort(ids)
		if err := load(n, ids); err != nil {
			return 0, err
		}
	}
	return cut, nil
}

// events turns rows of an unprojected plan into events.
func events(p *lql.Plan, rows [][]any) []core.Event {
	out := make([]core.Event, len(rows))
	for i, r := range rows {
		ev := &out[i]
		text := map[string]*string{"_id": &ev.ID, "level": &ev.Level, "service": &ev.Service, "message": &ev.Message, "trace_id": &ev.TraceID, "span_id": &ev.SpanID}
		for j, c := range p.Columns {
			switch v := r[j].(type) {
			case time.Time:
				ev.Time = v
			case string:
				if s := text[c.Name]; s != nil {
					*s = v
				}
			case map[string]any:
				if len(v) > 0 {
					ev.Attrs = v
				}
			}
		}
	}
	return out
}

// Surrounding returns events around one event of the same dataset in time order.
func (e *Engine) Surrounding(ctx context.Context, ref core.DatasetRef, eventID string, before, after int) ([]core.Event, error) {
	before, after = min(max(before, 0), maxRows/2), min(max(after, 0), maxRows/2)
	ctx, done, err := e.slot(ctx, ref.OrgID)
	if err != nil {
		return nil, err
	}
	defer done()
	at, err := e.locate(ctx, ref, eventID)
	if err != nil {
		return nil, err
	}
	// Ties in time are broken by id, so that the event itself separates both halves.
	id := lqlString(eventID)
	t := "datetime(" + at.Format(time.RFC3339Nano) + ")"
	get := func(filter, order string, n int, start, end time.Time) ([]core.Event, error) {
		// Look close to the event first; most datasets have enough there.
		for _, span := range []time.Duration{10 * time.Minute, 24 * time.Hour, 0} {
			from, to := start, end
			if span > 0 {
				from, to = laterOf(start, at.Add(-span)), earlierOf(end, at.Add(span))
			}
			found, err := e.fetch(ctx, ref, filter, "sort by _time "+order+", _id "+order+" | take "+strconv.Itoa(n), n, from, to)
			if err != nil || len(found) == n || span == 0 {
				return found, err
			}
		}
		return nil, nil
	}
	past, err := get("_time < "+t+" or _time == "+t+" and _id <= "+id, "desc", before+1, minTime, at.Add(time.Microsecond))
	if err != nil {
		return nil, err
	}
	slices.Reverse(past)
	if after == 0 {
		return past, nil
	}
	next, err := get("_time > "+t+" or _time == "+t+" and _id > "+id, "asc", after, at, maxTime)
	return append(past, next...), err
}

var minTime, maxTime = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)

func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func earlierOf(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func lqlString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}

// fetch returns whole events. filter and operators are LQL.
func (e *Engine) fetch(ctx context.Context, ref core.DatasetRef, filter, operators string, limit int, start, end time.Time) ([]core.Event, error) {
	p, v, err := e.plan(ctx, ref, func(s lql.Schema) (*lql.Plan, error) {
		return lql.CompileFilter(filter, operators, lql.Options{Now: time.Now().UTC(), Start: start, End: end, Schema: s, Limit: limit})
	})
	if err != nil {
		return nil, err
	}
	defer v.close()
	rows, _, err := v.run(ctx, p, limit)
	return events(p, rows), err
}

// locate finds the time of an event. Ids made by Lens and its SDKs start with their time,
// so the segments around it are searched first.
func (e *Engine) locate(ctx context.Context, ref core.DatasetRef, id string) (time.Time, error) {
	ranges := [][2]time.Time{{minTime, maxTime}}
	if t, ok := idTime(id); ok {
		ranges = slices.Insert(ranges, 0, [2]time.Time{t.Add(-time.Minute), t.Add(time.Minute)})
	}
	for _, r := range ranges {
		found, err := e.fetch(ctx, ref, "_id == "+lqlString(id), "take 1", 1, r[0], r[1])
		if err != nil {
			return time.Time{}, err
		}
		if len(found) > 0 {
			return found[0].Time, nil
		}
	}
	return time.Time{}, core.Errorf(404, "event_not_found", "There is no event with this id in the dataset.", "Check the dataset name. The event may also be older than the retention period.")
}

// idTime decodes the first 48 bits of a core.NewID value, which are milliseconds.
func idTime(id string) (time.Time, bool) {
	if i := strings.LastIndexByte(id, '_'); i >= 0 {
		id = id[i+1:]
	}
	if len(id) != 26 {
		return time.Time{}, false
	}
	var ms int64
	for _, c := range []byte(id[:10]) {
		i := strings.IndexByte("0123456789abcdefghjkmnpqrstvwxyz", c)
		if i < 0 {
			return time.Time{}, false
		}
		ms = ms<<5 | int64(i)
	}
	t := time.UnixMilli(ms >> 2).UTC()
	return t, t.After(minTime) && t.Before(maxTime)
}

func rowsOf(sts []*stats) (n int64) {
	for _, s := range sts {
		n += s.rows
	}
	return n
}

func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K {
	out := make([]K, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
