package engine

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/lql"
)

const (
	compactMin     = 6  // segments of similar size that are worth merging
	compactPastDay = 2  // a finished day is merged when it has this many small segments
	flushRound     = 16 // datasets flushed before looking again which ones are due

	// DuckDB 2.0.1 fails to read an encrypted column when a query skips one of its pages.
	// (It moves on by the size of the page without the 32 bytes that encryption adds. Later
	// versions have a fix.) Pages end at 100,000,000 bytes and segments below that have one
	// page per column, which is never skipped to get to another. A part grows by a batch at
	// most once it is over partText, and batches have up to 40 MB.
	maxSegmentText = 95_000_000
	partText       = 48 << 20
)

func (e *Engine) maintainLoop() {
	tick := time.NewTicker(min(e.opt.FlushEvery/4, time.Second))
	defer tick.Stop()
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-tick.C:
		case <-e.kick:
		}
		due := e.dueForFlush()
		if len(due) > flushRound { // look again before the rest, a busy dataset must not wait for many small ones
			due = due[:flushRound]
			e.wake()
		}
		for _, d := range due {
			if !d.maintain.TryLock() {
				continue // being merged, the next round gets it
			}
			err := e.flushLocked(e.ctx, d)
			d.maintain.Unlock()
			if err != nil && e.ctx.Err() == nil {
				e.log.Error("flush failed, the events stay in the log", "dataset", d.id, "error", err)
				e.pause(time.Second)
				continue
			}
			e.mu.Lock()
			d.grown = true
			e.mu.Unlock()
		}
	}
}

// mergeLoop compacts apart from maintainLoop, because merging a day can take seconds and
// flushing makes room for everyone's new events.
func (e *Engine) mergeLoop() {
	tick := time.NewTicker(min(e.opt.FlushEvery/4, time.Second))
	defer tick.Stop()
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-tick.C:
		}
		var grown []*dataset
		e.mu.Lock()
		for _, d := range e.datasets {
			if d.grown {
				grown = append(grown, d)
				d.grown = false
			}
		}
		e.mu.Unlock()
		for _, d := range grown {
			for e.ctx.Err() == nil { // merge until nothing is worth merging
				merged, err := e.compact(e.ctx, d, time.Now())
				if err != nil && e.ctx.Err() == nil {
					e.log.Error("compaction failed", "dataset", d.id, "error", err)
				}
				if err != nil || !merged {
					break
				}
			}
		}
	}
}

func (e *Engine) pause(d time.Duration) {
	select {
	case <-time.After(d):
	case <-e.ctx.Done():
	}
}

// dueForFlush returns datasets whose hot events are old or large, largest first. When the
// hot buffer is half full, every dataset counts as due.
func (e *Engine) dueForFlush() []*dataset {
	e.mu.Lock()
	defer e.mu.Unlock()
	pressure := e.hotBytes > e.hotLimit()/2
	size := map[*dataset]int64{}
	var out []*dataset
	for _, d := range e.datasets {
		g := d.active
		due := d.sealed != nil || g != nil && (pressure || g.size >= e.opt.FlushBytes || time.Since(g.born) >= e.opt.FlushEvery)
		if due {
			if g != nil {
				size[d] = g.size
			}
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b *dataset) int { return cmp.Compare(size[b], size[a]) })
	return out
}

// flush moves a dataset's hot events into segments. The segments and the log position they
// cover are registered in one transaction, which is what makes a crash at any point safe:
// before it the log is replayed, after it the log frames are skipped.
func (e *Engine) flush(ctx context.Context, d *dataset) error {
	d.maintain.Lock()
	defer d.maintain.Unlock()
	return e.flushLocked(ctx, d)
}

func (e *Engine) flushLocked(ctx context.Context, d *dataset) error {
	e.commitMu.Lock()
	e.mu.Lock()
	if d.sealed == nil {
		d.sealed, d.active = d.active, nil
	}
	g := d.sealed
	e.mu.Unlock()
	e.commitMu.Unlock()
	if g == nil {
		return nil
	}
	if err := e.load(ctx, d); err != nil {
		return err
	}
	parts := slices.SortedFunc(maps.Keys(g.parts), func(a, b dayPart) int { return cmp.Or(cmp.Compare(a.day, b.day), cmp.Compare(a.n, b.n)) })
	var segs []*segment
	discard := func() {
		for _, s := range segs {
			_ = os.Remove(filepath.Join(e.segDir, s.path))
			e.keys.release(s.slot)
		}
	}
	for _, p := range parts {
		st, day := g.parts[p], p.day
		cols := chooseColumns(st)
		src := &source{rel: g.table, json: "attrs", stats: []*stats{st}}
		where := fmt.Sprintf(" WHERE _time >= make_timestamp(%d) AND _time < make_timestamp(%d)", day*dayMicros, (day+1)*dayMicros)
		if p.n > 0 {
			where += fmt.Sprintf(" AND _seq > %d", g.starts[p.n-1])
		}
		if p.n < len(g.starts) {
			where += fmt.Sprintf(" AND _seq <= %d", g.starts[p.n])
		}
		s, err := e.writeSegment(ctx, d, day, st, cols, transform(src, cols, where))
		if outOfMemory(err) {
			// Large lists take many times their size while their events are taken apart. Without
			// columns nothing is parsed, so this works whenever the rows fit in memory at all.
			s, err = e.writeSegment(ctx, d, day, st, nil, transform(src, nil, where))
		}
		if err != nil {
			discard()
			return err
		}
		segs = append(segs, s)
	}
	e.hook("segments-written")
	if err := e.register(ctx, d, change{add: segs, seq: &g.lastSeq}); err != nil {
		discard()
		return err
	}
	e.hook("segments-registered")
	e.mu.Lock()
	d.segs = append(d.segs, segs...)
	d.sealed, d.flushed = nil, g.lastSeq
	g.dead = true
	e.hotBytes -= g.size
	close(e.room)
	e.room = make(chan struct{})
	drop := g.refs == 0
	e.landed(segs...)
	e.mu.Unlock()
	if drop {
		e.dropTable(g)
	}
	return e.trimLog()
}

func (e *Engine) trimLog() error {
	e.commitMu.Lock()
	defer e.commitMu.Unlock()
	e.hook("before-trim")
	err := e.wal.trim(func(id string) uint64 {
		e.mu.Lock()
		defer e.mu.Unlock()
		if d := e.datasets[id]; d != nil {
			return d.flushed
		}
		return 0
	})
	e.walBytes.Store(e.wal.bytes())
	e.hook("after-trim")
	return err
}

func (e *Engine) dropTable(g *gen) {
	if _, err := e.db.ExecContext(context.WithoutCancel(e.ctx), "DROP TABLE IF EXISTS "+g.table); err != nil && e.ctx.Err() == nil {
		e.log.Error("could not drop a flushed table", "table", g.table, "error", err)
	}
}

// transform selects a source's rows with the given columns plus "rest".
func transform(src *source, cols []segCol, where string) string {
	var b strings.Builder
	b.WriteString("SELECT " + coreSelect)
	if src.seg != nil {
		rewrite(&b, src, cols)
		return b.String() + " FROM " + src.rel + where
	}
	if len(cols) == 0 {
		return b.String() + ", nullif(attrs, '{}') AS rest FROM " + src.rel + where
	}
	// Reading all paths in one json_extract call parses each document once.
	index := map[string]int{}
	var ptrs, patch []string
	for _, c := range cols {
		if _, ok := index[c.Path]; !ok {
			ptrs = append(ptrs, quote("/"+lql.EscapePointer(c.Path)))
			patch = append(patch, string(appendString(nil, c.Path))+":null")
			index[c.Path] = len(ptrs)
		}
	}
	f := src.stats[0].Fields
	for i, c := range cols {
		b.WriteString(", " + parsed("x["+strconv.Itoa(index[c.Path])+"]", c.Type, f[c.Path]) + " AS " + colName(i))
	}
	b.WriteString(", nullif(CAST(json_merge_patch(attrs, " + quote("{"+strings.Join(patch, ",")+"}") + ") AS VARCHAR), '{}') AS rest")
	b.WriteString(" FROM (SELECT *, json_extract(attrs, [" + strings.Join(ptrs, ", ") + "]) AS x FROM " + src.rel + where + ")")
	return b.String()
}

// parsed converts a JSON value to a column type. f says which other types occur, because
// checking the type of every value costs time.
func parsed(x, t string, f *fieldStat) string {
	var out, only string
	switch t {
	case "s":
		out, only = "json_extract_string("+x+", '$')", "= 'VARCHAR'"
	case "i":
		out, only = "TRY_CAST(CAST("+x+" AS VARCHAR) AS BIGINT)", "IN ('BIGINT', 'UBIGINT')"
	case "d":
		out, only = "TRY_CAST(CAST("+x+" AS VARCHAR) AS DOUBLE)", "IN ('DOUBLE', 'BIGINT', 'UBIGINT')"
		if f.Big {
			only = "= 'DOUBLE'"
		}
	case "b":
		out, only = "TRY_CAST(CAST("+x+" AS VARCHAR) AS BOOLEAN)", "= 'BOOLEAN'"
	default:
		out, only = "CAST("+x+" AS VARCHAR)", "IN ('ARRAY', 'OBJECT')"
	}
	if f.total() == f.Count[strings.IndexByte(typeCodes, t[0])] {
		return out
	}
	return "CASE WHEN json_type(" + x + ") " + only + " THEN " + out + " END"
}

// rewrite maps a segment onto another set of columns.
func rewrite(b *strings.Builder, src *source, cols []segCol) {
	want := map[string]bool{}
	for i, c := range cols {
		want[c.Path] = true
		b.WriteString(", " + src.typed(c) + " AS " + colName(i))
	}
	// What has a column now but not in the new segment goes back to rest, and the other way round.
	var leave []segCol
	for _, c := range src.seg.meta.Cols {
		if !want[c.Path] {
			leave = append(leave, c)
		}
	}
	rest := rebuild(src, leave, nil)
	var patch []string
	for p := range want {
		if src.seg.byPath[p] == nil && src.has(p) {
			patch = append(patch, string(appendString(nil, p))+":null")
		}
	}
	if patch != nil {
		slices.Sort(patch)
		rest = "CAST(json_merge_patch(" + rest + ", " + quote("{"+strings.Join(patch, ",")+"}") + ") AS VARCHAR)"
	}
	b.WriteString(", nullif(" + rest + ", '{}') AS rest")
}

// typed reads the values of exactly one type from a segment.
func (s *source) typed(c segCol) string {
	null := "NULL::" + sqlTypes[c.Type]
	if !s.has(c.Path) {
		return null
	}
	if s.seg.byPath[c.Path] == nil {
		f := s.seg.meta.Stats.Fields[c.Path]
		if f == nil { // not listed: every type is possible
			f = &fieldStat{Count: [5]int64{1, 1, 1, 1, 1}}
		}
		return parsed("json_extract(rest, "+quote("/"+lql.EscapePointer(c.Path))+")", c.Type, f)
	}
	ints := ""
	for _, i := range s.seg.byPath[c.Path] {
		switch t := s.seg.meta.Cols[i].Type; {
		case t == c.Type:
			return colName(i)
		case t == "i" && c.Type == "d":
			ints = "CAST(" + colName(i) + " AS DOUBLE)"
		}
	}
	if ints != "" {
		return ints
	}
	return null
}

func (e *Engine) writeSegment(ctx context.Context, d *dataset, day int64, st *stats, cols []segCol, query string) (_ *segment, err error) {
	key, err := e.opt.Keys.DataKey(ctx, d.org)
	if err != nil {
		return nil, err
	}
	s := &segment{id: core.NewID("seg"), day: day, rows: st.rows, raw: st.raw, size: st.Size, min: st.min, max: st.max, meta: &segMeta{Cols: cols, Stats: st}}
	s.local, s.used, s.born = true, st.max, time.Now()
	s.path = filepath.Join(d.org, d.id, time.UnixMicro(day*dayMicros).UTC().Format(time.DateOnly), s.id+".parquet")
	s.index()
	fileKey, err := segmentKey(key, s.id)
	if err != nil {
		return nil, err
	}
	if s.slot, err = e.keys.add(ctx, fileKey); err != nil {
		return nil, err
	}
	final := filepath.Join(e.segDir, s.path)
	dir, tmp := filepath.Dir(final), final+".tmp"
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
			_ = os.Remove(final)
			e.keys.release(s.slot)
		}
	}()
	f, err := e.create(tmp) // so that nothing removes the directory before the file is in it
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	enc := "{footer_key: " + quote(keyName(s.slot)) + "}"
	// Sorting makes files smaller and lets queries skip parts of them, but needs a second copy
	// of the rows in memory. Without that memory an unsorted file is better than none.
	for _, order := range []string{" ORDER BY service, _time", ""} {
		_, err = e.db.ExecContext(ctx, "COPY ("+query+order+") TO "+quote(tmp)+
			" (FORMAT parquet, PARQUET_VERSION v2, COMPRESSION zstd, USE_TMP_FILE false, ENCRYPTION_CONFIG "+enc+")")
		if !outOfMemory(err) {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("write segment: %w", err)
	}
	e.hook("segment-copied")
	// Read it back before the log lets go of the events.
	var rows int64
	if err := e.db.QueryRowContext(ctx, "SELECT count(*) FROM read_parquet("+quote(tmp)+", encryption_config = "+enc+")").Scan(&rows); err != nil {
		return nil, fmt.Errorf("verify segment: %w", err)
	}
	if rows != st.rows {
		return nil, fmt.Errorf("verify segment: %d rows written, expected %d", rows, st.rows)
	}
	info, err := syncFile(tmp)
	if err != nil {
		return nil, err
	}
	s.bytes = info.Size()
	if err := os.Rename(tmp, final); err != nil {
		return nil, err
	}
	for p := dir; ; p = filepath.Dir(p) { // new directories are only durable once their parent is synced
		if err := syncDir(p); err != nil {
			return nil, err
		}
		if p == e.segDir {
			break
		}
	}
	return s, nil
}

func outOfMemory(err error) bool { return err != nil && strings.Contains(err.Error(), "Out of Memory") }

func syncFile(path string) (os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return nil, err
	}
	if err := f.Sync(); err != nil {
		return nil, err
	}
	return f.Stat()
}

// change is one transaction in the registry.
type change struct {
	add, remove []*segment
	seq         *uint64 // moves the dataset's log position
	drop        bool    // remove everything of the dataset
}

func (e *Engine) register(ctx context.Context, d *dataset, c change) error {
	key, err := e.opt.Keys.DataKey(ctx, d.org)
	if err != nil && len(c.add) > 0 {
		return err
	}
	return e.opt.DB.Tx(ctx, func(tx *sql.Tx) error {
		for _, s := range c.add {
			meta, err := sealMeta(key, s.id, s.meta)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO engine_segments(id, org_id, dataset_id, path, day, min_time, max_time, rows, bytes, raw_bytes, meta) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
				s.id, d.org, d.id, s.path, s.day, s.min, s.max, s.rows, s.bytes, s.raw, meta); err != nil {
				return err
			}
		}
		due := time.Now()
		if c.add != nil { // merged: a backup may still list the old ones
			due = due.Add(keepMerged)
		}
		for _, s := range c.remove {
			if _, err := tx.Exec(`DELETE FROM engine_segments WHERE id = ?`, s.id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE engine_remote SET due = ? WHERE path = ?`, due.UnixMicro(), s.path); err != nil {
				return err
			}
		}
		if c.drop { // also what is not in memory: damaged segments, and merged ones kept for backups
			if _, err := tx.Exec(`DELETE FROM engine_segments WHERE dataset_id = ?`, d.id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE engine_remote SET due = 0 WHERE dataset_id = ?`, d.id); err != nil {
				return err
			}
		}
		if c.seq != nil {
			_, err := tx.Exec(`INSERT INTO engine_flushed(dataset_id, org_id, seq) VALUES(?,?,?) ON CONFLICT(dataset_id) DO UPDATE SET seq = excluded.seq`, d.id, d.org, int64(*c.seq))
			return err
		}
		return nil
	})
}

// pickCompaction returns segments of one day that should become one, or nil.
func pickCompaction(segs []*segment, today, limit int64) []*segment {
	days := map[int64][]*segment{}
	for _, s := range segs {
		if s.size < limit/2 {
			days[s.day] = append(days[s.day], s)
		}
	}
	keys := make([]int64, 0, len(days))
	for d := range days {
		keys = append(keys, d)
	}
	slices.Sort(keys)
	for _, day := range keys {
		small := days[day]
		slices.SortFunc(small, func(a, b *segment) int { return cmp.Compare(a.size, b.size) })
		need := compactMin
		if day < today {
			need = compactPastDay
		}
		// Merge a run of similar sizes, so that every event is rewritten only a few times.
		var run []*segment
		var size int64
		for _, s := range small {
			similar := size == 0 || s.size <= max(2*size, 64<<10)
			if day < today { // aim for fewer files, but do not rewrite a whole day for every late event
				similar = size == 0 || s.size <= max(8*size, 64<<10)
			}
			if !similar || size+s.size > limit || len(run) >= 100 {
				break
			}
			run, size = append(run, s), size+s.size
		}
		if len(run) >= need {
			return run
		}
	}
	return nil
}

// compact merges one group of small segments. It reports whether it did anything.
func (e *Engine) compact(ctx context.Context, d *dataset, now time.Time) (bool, error) {
	d.maintain.Lock()
	defer d.maintain.Unlock()
	if err := e.load(ctx, d); err != nil {
		return false, err
	}
	e.mu.Lock()
	// The day is over for this purpose once late events have stopped coming.
	ready := slices.DeleteFunc(slices.Clone(d.segs), func(s *segment) bool { return now.Before(s.rest) })
	run := pickCompaction(ready, dayOf(now.Add(-2*time.Hour).UnixMicro()), e.mergeLimit())
	for _, s := range run {
		s.refs++
	}
	e.mu.Unlock()
	if run == nil {
		return false, nil
	}
	defer e.release(nil, run)
	putOff := func() { // do not try the same again after every flush
		e.mu.Lock()
		defer e.mu.Unlock()
		for _, x := range run {
			x.rest = now.Add(time.Hour)
		}
	}
	few, cancel := context.WithTimeout(ctx, queryTimeout) // the dataset cannot be flushed meanwhile
	lost, err := e.bring(few, run)
	if cancel(); err != nil {
		putOff()
		return false, err
	}
	if lost != nil {
		e.forget(d, lost)
		return true, nil // the others may still be worth merging
	}
	if err := e.registerKeys(ctx, d, run); err != nil {
		return false, err
	}
	merged := newStats()
	for _, s := range run {
		st := *s.meta.Stats
		st.rows, st.raw, st.min, st.max = s.rows, s.raw, s.min, s.max
		merged.merge(&st)
	}
	cols := chooseColumns(merged)
	parts := make([]string, len(run))
	for i, s := range run {
		parts[i] = "(" + transform(e.segmentSource(s, false), cols, "") + ")"
	}
	s, err := e.writeSegment(ctx, d, run[0].day, merged, cols, "SELECT * FROM ("+strings.Join(parts, " UNION ALL ")+")")
	if err != nil { // too large for the memory, or damaged
		putOff()
		return false, err
	}
	e.hook("compaction-written")
	if err := e.register(ctx, d, change{add: []*segment{s}, remove: run}); err != nil {
		_ = os.Remove(filepath.Join(e.segDir, s.path))
		e.keys.release(s.slot)
		return false, err
	}
	e.hook("compaction-registered")
	e.mu.Lock()
	d.segs = append(without(d.segs, run), s)
	for _, x := range run {
		x.dead = true
	}
	e.landed(s)
	e.mu.Unlock()
	return true, nil
}

// mergeLimit is how much text a merged segment may have.
func (e *Engine) mergeLimit() int64 { return min(maxSegmentText, int64(e.opt.MemoryMB)<<20/10) }

// landed counts new segments. The caller holds Engine.mu.
func (e *Engine) landed(segs ...*segment) {
	for _, s := range segs {
		e.live[s.path] = true
		e.segBytes.Add(s.bytes)
	}
}

func without(segs, remove []*segment) []*segment {
	return slices.DeleteFunc(slices.Clone(segs), func(s *segment) bool { return slices.Contains(remove, s) })
}

// release ends reads of hot tables and segments and deletes those that were replaced.
func (e *Engine) release(gens []*gen, segs []*segment) {
	var tables []*gen
	var files []*segment
	e.mu.Lock()
	for _, g := range gens {
		if g.refs--; g.refs == 0 && g.dead {
			tables = append(tables, g)
		}
	}
	for _, s := range segs {
		if s.refs--; s.refs == 0 && s.dead {
			files = append(files, s)
		}
	}
	e.mu.Unlock()
	for _, g := range tables {
		e.dropTable(g)
	}
	e.deleteFiles(files)
}

func (e *Engine) deleteFiles(segs []*segment) {
	for _, s := range segs {
		s.file.Lock()
		e.mu.Lock()
		local := s.local
		s.local = false
		delete(e.live, s.path)
		e.mu.Unlock()
		if local {
			e.removeFile(s)
		}
		s.file.Unlock()
		if s.slot >= 0 {
			e.keys.release(s.slot)
		}
	}
}

// retire unregisters segments and deletes their files as soon as no query reads them.
func (e *Engine) retire(ctx context.Context, d *dataset, c change) error {
	if err := e.register(ctx, d, c); err != nil {
		return err
	}
	var files []*segment
	e.mu.Lock()
	d.segs = without(d.segs, c.remove)
	for _, s := range c.remove {
		if s.dead = true; s.refs == 0 {
			files = append(files, s)
		}
	}
	d.relearn()
	e.mu.Unlock()
	e.hook("segments-retired")
	e.deleteFiles(files)
	return nil
}

// DropDataset deletes every event of a dataset. It may be repeated.
func (e *Engine) DropDataset(ctx context.Context, ref core.DatasetRef) error {
	if err := checkRef(ref); err != nil {
		return err
	}
	e.mu.Lock()
	d := e.datasets[ref.ID]
	e.mu.Unlock()
	if d == nil {
		return nil
	}
	if d.org != ref.OrgID {
		return fmt.Errorf("engine: dataset %s does not belong to org %s", ref.ID, ref.OrgID)
	}
	d.maintain.Lock()
	defer d.maintain.Unlock()
	e.commitMu.Lock()
	e.mu.Lock()
	seq, segs := e.wal.next-1, slices.Clone(d.segs)
	e.mu.Unlock()
	if err := e.retire(ctx, d, change{remove: segs, seq: &seq, drop: true}); err != nil {
		e.commitMu.Unlock()
		return err
	}
	var tables []*gen
	e.mu.Lock()
	for _, g := range []*gen{d.sealed, d.active} {
		if g != nil {
			g.dead = true
			e.hotBytes -= g.size
			if g.refs == 0 {
				tables = append(tables, g)
			}
		}
	}
	d.sealed, d.active, d.flushed = nil, nil, seq
	d.relearn()
	e.mu.Unlock()
	e.commitMu.Unlock()
	for _, g := range tables {
		e.dropTable(g)
	}
	return e.trimLog()
}

// EnforceRetention deletes segments whose newest event is older than the dataset keeps.
func (e *Engine) EnforceRetention(ctx context.Context, datasets []core.DatasetRef) error {
	var errs []error
	now := time.Now()
	for _, ref := range datasets {
		if ref.RetentionDays <= 0 {
			continue
		}
		cutoff := now.AddDate(0, 0, -ref.RetentionDays).UnixMicro()
		e.mu.Lock()
		d := e.datasets[ref.ID]
		e.mu.Unlock()
		if d == nil || d.org != ref.OrgID {
			continue
		}
		d.maintain.Lock()
		e.mu.Lock()
		var old []*segment
		for _, s := range d.segs {
			if s.max < cutoff {
				old = append(old, s)
			}
		}
		e.mu.Unlock()
		if old != nil {
			errs = append(errs, e.retire(ctx, d, change{remove: old}))
		}
		d.maintain.Unlock()
	}
	return errors.Join(errs...)
}
