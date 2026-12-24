// Package engine stores and queries events: an encrypted write-ahead log, a hot buffer in
// an in-memory DuckDB, and encrypted Parquet segments registered in SQLite.
package engine

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/duckdb/duckdb-go/v2"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/lql"
	"github.com/yvescomputer/lens/internal/objects"
	"github.com/yvescomputer/lens/internal/store"
)

type Options struct {
	Dir     string // data directory; wal/ and segments/ are created in it
	Keys    core.KeyProvider
	WALKey  []byte // 32 bytes
	DB      *store.DB
	Logger  *slog.Logger
	Threads int // default: the number of CPUs, at most 8

	MemoryMB   int           // DuckDB memory for hot events and queries together, default 2048
	FlushEvery time.Duration // default 60 s
	FlushBytes int64         // hot bytes per dataset that trigger a flush, default 48 MB

	// With a Remote, segments move there and this disk keeps the files that were used last.
	Remote     Remote
	LocalBytes int64 // default 20 GB; much more only while the Remote does not work
}

// Remote is object storage.
type Remote interface {
	Put(ctx context.Context, key, path string) (objects.Object, error)
	Get(ctx context.Context, key string, dst *os.File, size int64, sum []byte) error // objects.ErrMissing when it is gone
	Delete(ctx context.Context, key, version string) error
}

type Engine struct {
	opt    Options
	log    *slog.Logger
	segDir string
	db     *sql.DB
	keys   *keyring
	slots  chan struct{} // running queries
	shares map[string]*share
	checks chan struct{} // running checks for live tails
	hook   func(step string)
	ready  bool // Open is done

	// commitMu orders commits: one log frame, then its rows in the hot tables.
	commitMu sync.Mutex
	ingest   *sql.Conn
	wal      *wal
	tables   int   // hot tables created so far
	rowSeq   int64 // arrival number of the last row
	queue    chan *request

	mu       sync.Mutex
	datasets map[string]*dataset
	hotBytes int64
	room     chan struct{} // closed when a flush frees memory
	closed   bool

	live      map[string]bool // paths of segments that may still be read, guarded by mu
	remoteMu  sync.Mutex      // one syncRemote at a time
	dirMu     sync.Mutex      // guards making and removing directories of segments
	transfers chan struct{}   // running downloads

	segBytes atomic.Int64 // on this disk
	walBytes atomic.Int64
	broken   atomic.Pointer[error]

	ctx    context.Context
	cancel context.CancelFunc
	kick   chan struct{}
	wg     sync.WaitGroup
}

var _ core.Engine = (*Engine)(nil)

// dataset is the state of one dataset. Fields are guarded by Engine.mu.
type dataset struct {
	org, id string
	active  *gen // receives rows
	sealed  *gen // being flushed
	segs    []*segment
	flushed uint64 // log frames up to here are in segments
	visible int64  // arrival number of the last queryable row
	catalog *stats // all attributes of segments and hot tables
	schema  *schema
	tails   []*tail
	grown   bool // has new segments that may be worth merging

	maintain sync.Mutex // one flush, compaction or drop at a time
	loadMu   sync.Mutex // guards reading metadata and registering segment keys
	loaded   bool
}

// dayPart is what becomes one segment: the events of a day, split when they are too many.
type dayPart struct {
	day int64
	n   int
}

// gen is one hot table.
type gen struct {
	table   string
	parts   map[dayPart]*stats
	starts  []int64 // the last arrival number before each part but the first
	filled  int64   // bytes in the newest part
	lastSeq uint64
	size    int64
	born    time.Time
	refs    int
	dead    bool
}

type request struct {
	ref  core.DatasetRef
	raw  int64
	rows []row
	days map[int64]*stats
	size int64
	done chan error
}

var migrations = []string{
	`CREATE TABLE engine_segments (
		id TEXT PRIMARY KEY, org_id TEXT NOT NULL, dataset_id TEXT NOT NULL, path TEXT NOT NULL, day INTEGER NOT NULL,
		min_time INTEGER NOT NULL, max_time INTEGER NOT NULL, rows INTEGER NOT NULL, bytes INTEGER NOT NULL, raw_bytes INTEGER NOT NULL,
		meta BLOB NOT NULL);
	CREATE INDEX engine_segments_dataset ON engine_segments(dataset_id);
	CREATE TABLE engine_flushed (dataset_id TEXT PRIMARY KEY, org_id TEXT NOT NULL, seq INTEGER NOT NULL)`,
	// sha256 is NULL until the upload is done. due is when to delete the object, in microseconds.
	`CREATE TABLE engine_remote (path TEXT PRIMARY KEY, dataset_id TEXT NOT NULL, sha256 BLOB, version TEXT NOT NULL DEFAULT '', due INTEGER);
	CREATE INDEX engine_remote_dataset ON engine_remote(dataset_id);
	CREATE INDEX engine_remote_due ON engine_remote(due) WHERE due IS NOT NULL`,
}

// Open replays the log, so that every acknowledged event is queryable when it returns.
func Open(ctx context.Context, opt Options) (*Engine, error) { return open(ctx, opt, func(string) {}) }

func open(ctx context.Context, opt Options, hook func(string)) (_ *Engine, err error) {
	if len(opt.WALKey) != 32 {
		return nil, errors.New("engine: the WAL key must have 32 bytes")
	}
	if opt.Dir == "" || opt.Keys == nil || opt.DB == nil {
		return nil, errors.New("engine: Dir, Keys and DB are required")
	}
	if opt.Logger == nil {
		opt.Logger = slog.Default()
	}
	if opt.Threads <= 0 {
		opt.Threads = min(8, runtime.NumCPU())
	}
	if opt.MemoryMB <= 0 {
		opt.MemoryMB = 2048
	}
	if opt.FlushEvery <= 0 {
		opt.FlushEvery = time.Minute
	}
	if opt.FlushBytes <= 0 {
		opt.FlushBytes = partText
	}
	if opt.LocalBytes <= 0 {
		opt.LocalBytes = 20e9
	}
	dir, err := filepath.Abs(opt.Dir)
	if err != nil {
		return nil, err
	}
	e := &Engine{
		opt: opt, log: opt.Logger, segDir: filepath.Join(dir, "segments"), hook: hook,
		wal:       &wal{dir: filepath.Join(dir, "wal"), key: opt.WALKey, next: 1},
		slots:     make(chan struct{}, min(max(opt.Threads/2, 4), 16)),
		shares:    map[string]*share{},
		checks:    make(chan struct{}, tailSlots),
		queue:     make(chan *request, 256),
		live:      map[string]bool{},
		transfers: make(chan struct{}, transfers),
		datasets:  map[string]*dataset{}, room: make(chan struct{}), kick: make(chan struct{}, 1),
	}
	for _, d := range []string{e.segDir, e.wal.dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	if err := opt.DB.Migrate(ctx, "engine", migrations); err != nil {
		return nil, err
	}
	if e.db, err = openDuck(ctx, e.segDir, opt.MemoryMB, opt.Threads); err != nil {
		return nil, err
	}
	e.keys = &keyring{db: e.db}
	e.ctx, e.cancel = context.WithCancel(context.Background())
	defer func() {
		if err != nil {
			e.cancel()
			if e.ingest != nil {
				e.ingest.Close()
			}
			e.db.Close()
		}
	}()
	if e.ingest, err = e.db.Conn(ctx); err != nil {
		return nil, err
	}
	if err = e.loadRegistry(ctx); err != nil {
		return nil, err
	}
	if err = e.replay(ctx); err != nil {
		return nil, fmt.Errorf("replay the write-ahead log: %w", err)
	}
	e.ready = true
	e.wg.Go(e.commitLoop)
	e.wg.Go(e.maintainLoop)
	e.wg.Go(e.mergeLoop)
	if opt.Remote != nil {
		e.wg.Go(e.remoteLoop)
	}
	return e, nil
}

func (e *Engine) loadRegistry(ctx context.Context) error {
	stored, err := e.loadRemote(ctx)
	if err != nil {
		return err
	}
	rows, err := e.opt.DB.QueryContext(ctx, `SELECT id, org_id, dataset_id, path, day, min_time, max_time, rows, bytes, raw_bytes FROM engine_segments ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	known, away := map[string]bool{}, 0
	for rows.Next() {
		s := &segment{slot: -1}
		var org, id string
		if err := rows.Scan(&s.id, &org, &id, &s.path, &s.day, &s.min, &s.max, &s.rows, &s.bytes, &s.raw); err != nil {
			return err
		}
		known[s.path] = true
		s.sum, s.used = stored[s.path], s.max
		if info, err := os.Stat(filepath.Join(e.segDir, s.path)); err == nil && info.Size() == s.bytes {
			s.local, s.born = true, info.ModTime()
			e.segBytes.Add(s.bytes)
		} else if s.sum != nil {
			delete(known, s.path) // sweep removes what is left of the file
			away++
		} else {
			// Queries over a cut off file fail. Leaving it out keeps the other events readable.
			e.log.Error("a segment file is missing or was cut off, its events are lost", "path", s.path, "rows", s.rows, "error", err)
			continue
		}
		d := e.dataset(org, id)
		d.segs = append(d.segs, s)
		e.live[s.path] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if away > 0 && e.opt.Remote == nil {
		return fmt.Errorf("%d log files are only in the object storage, and its settings are missing", away)
	}
	marks, err := e.opt.DB.QueryContext(ctx, `SELECT dataset_id, org_id, seq FROM engine_flushed`)
	if err != nil {
		return err
	}
	defer marks.Close()
	for marks.Next() {
		var id, org string
		var seq int64
		if err := marks.Scan(&id, &org, &seq); err != nil {
			return err
		}
		e.dataset(org, id).flushed = uint64(seq)
		e.wal.next = max(e.wal.next, uint64(seq)+1)
	}
	if err := marks.Err(); err != nil {
		return err
	}
	return e.sweep(known)
}

// sweep removes files that no segment refers to, left by a crash.
func (e *Engine) sweep(known map[string]bool) error {
	return filepath.WalkDir(e.segDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if rel, err := filepath.Rel(e.segDir, path); err != nil || known[rel] {
			return err
		}
		e.log.Info("removing an unregistered segment file", "path", path)
		return os.Remove(path)
	})
}

// dataset returns the state for a dataset. The caller holds e.mu, except during open.
func (e *Engine) dataset(org, id string) *dataset {
	d := e.datasets[id]
	if d == nil {
		d = &dataset{org: org, id: id, catalog: newStats()}
		e.datasets[id] = d
	}
	return d
}

func (e *Engine) replay(ctx context.Context) error {
	return e.wal.replay(func(f *walFile, seq uint64, payload []byte) error {
		parts, err := decodeParts(payload)
		if err != nil {
			return err
		}
		var reqs []*request
		for _, p := range parts {
			f.last[p.dataset] = seq
			if d := e.datasets[p.dataset]; d != nil && seq <= d.flushed {
				continue
			}
			r := &request{ref: core.DatasetRef{OrgID: p.org, ID: p.dataset}, raw: p.raw, rows: p.rows}
			enc := newEncoder()
			for i := range r.rows {
				enc.stored(&r.rows[i])
			}
			r.days, r.size = enc.finish(p.raw)
			reqs = append(reqs, r)
		}
		if err := e.insert(ctx, reqs, seq); err != nil {
			return err
		}
		if e.hotBytes > e.hotLimit()/2 { // a long log must not need more memory than running did
			for _, d := range e.datasets {
				if err := e.flush(ctx, d); err != nil {
					return err
				}
			}
		}
		return nil
	}, func(path string, seq uint64) {
		e.log.Error("skipped a damaged log record", "file", filepath.Base(path), "record", seq)
	})
}

// finish returns the statistics with the request size spread over the days.
func (enc *encoder) finish(raw int64) (map[int64]*stats, int64) {
	var size int64
	for _, s := range enc.days {
		size += s.Size
	}
	for _, s := range enc.days {
		s.raw = int64(float64(raw) * float64(s.Size) / float64(max(size, 1)))
	}
	return enc.days, size
}

// hotLimit bounds the events in memory. Writing them to a segment takes about four times
// their size on top.
func (e *Engine) hotLimit() int64 { return int64(e.opt.MemoryMB) << 20 / 8 }

var idShape = regexp.MustCompile(`^[a-z0-9_]{1,80}$`)

func checkRef(ds core.DatasetRef) error {
	if !idShape.MatchString(ds.OrgID) || !idShape.MatchString(ds.ID) {
		return fmt.Errorf("engine: invalid dataset reference %q/%q", ds.OrgID, ds.ID)
	}
	return nil
}

// Append stores events durably and makes them queryable before it returns. Large batches are
// stored in parts, so that none takes much memory: field names repeat in every nested value,
// which can make events many times larger than their JSON.
func (e *Engine) Append(ctx context.Context, ds core.DatasetRef, events []core.Event, rawBytes int64) error {
	if err := checkRef(ds); err != nil {
		return err
	}
	for all := int64(len(events)); len(events) > 0; {
		if err := e.waitForRoom(ctx); err != nil {
			return err
		}
		r := &request{ref: ds, done: make(chan error, 1)}
		enc := newEncoder()
		for size := int64(0); size < maxCommitBytes && len(r.rows) < len(events); size += r.rows[len(r.rows)-1].size() {
			r.rows = append(r.rows, enc.event(&events[len(r.rows)]))
		}
		events = events[len(r.rows):]
		r.raw = rawBytes * int64(len(r.rows)) / all
		r.days, r.size = enc.finish(r.raw)
		if err := e.submit(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) submit(ctx context.Context, r *request) error {
	select {
	case e.queue <- r:
	case <-ctx.Done():
		return ctx.Err()
	case <-e.ctx.Done():
		return errClosed
	}
	// From here on the events may already be on disk, so the answer is worth waiting for even
	// when the caller is gone: reporting a failure would make clients send them twice.
	select {
	case err := <-r.done:
		return err
	case <-e.ctx.Done():
		select {
		case err := <-r.done:
			return err
		case <-time.After(5 * time.Second):
			return errClosed
		}
	}
}

var (
	errClosed  = core.Errorf(503, "shutting_down", "The server is shutting down.", "Try again in a few seconds.")
	errStorage = core.Errorf(503, "storage_unavailable", "The events could not be stored.", "Try again. The server's disk may be full.")
)

func (e *Engine) waitForRoom(ctx context.Context) error {
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for {
		e.mu.Lock()
		full, room, closed := e.hotBytes > e.hotLimit(), e.room, e.closed
		e.mu.Unlock()
		if closed {
			return errClosed
		}
		if !full {
			return nil
		}
		e.wake()
		select {
		case <-room:
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errStorage
		}
	}
}

func (e *Engine) wake() {
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

const (
	maxCommitBytes = 16 << 20
	commitReserve  = 256 << 20 // DuckDB memory on top of MemoryMB that only commits may use
)

func (e *Engine) commitLoop() {
	for {
		var first *request
		select {
		case first = <-e.queue:
		case <-e.ctx.Done():
			for { // answer what was queued before the engine closed
				select {
				case r := <-e.queue:
					r.done <- errClosed
				default:
					return
				}
			}
		}
		batch, size := []*request{first}, first.size
	fill:
		for size < maxCommitBytes {
			select {
			case r := <-e.queue:
				batch, size = append(batch, r), size+r.size
			default:
				break fill
			}
		}
		err := e.commit(batch)
		for _, r := range batch {
			r.done <- err
		}
	}
}

func (e *Engine) commit(batch []*request) error {
	var payload []byte
	var ids []string
	for _, r := range batch {
		payload = appendText(appendText(payload, r.ref.OrgID), r.ref.ID)
		payload = appendVarint(payload, r.raw)
		payload = appendUvarint(payload, uint64(len(r.rows)))
		for i := range r.rows {
			payload = appendRow(payload, &r.rows[i])
		}
		ids = append(ids, r.ref.ID)
	}
	e.commitMu.Lock()
	defer e.commitMu.Unlock()
	e.hook("before-log")
	seq, err := e.wal.append(payload, ids)
	e.walBytes.Store(e.wal.bytes())
	e.setBroken(err)
	if err != nil {
		e.log.Error("could not write the log", "error", err)
		return errStorage
	}
	e.hook("after-log")
	if err := e.insert(e.ctx, batch, seq); err == nil {
		e.setBroken(nil)
	} // else the engine is closing, and the log brings the events back
	e.hook("after-insert")
	return nil
}

func (e *Engine) setBroken(err error) {
	if err == nil {
		e.broken.Store(nil)
	} else {
		e.broken.Store(&err)
	}
}

// Healthy reports whether events can be stored.
func (e *Engine) Healthy(context.Context) error {
	if err := e.broken.Load(); err != nil {
		return *err
	}
	return e.ctx.Err()
}

const hotSchema = " (_seq BIGINT, _time TIMESTAMP, _id VARCHAR, level VARCHAR, service VARCHAR, message VARCHAR, trace_id VARCHAR, span_id VARCHAR, attrs VARCHAR)"

// insert adds logged rows to the hot tables. The caller holds commitMu, except during open.
func (e *Engine) insert(ctx context.Context, batch []*request, seq uint64) error {
	byDataset := map[*dataset][]*request{}
	tables := map[*dataset]string{}
	for _, r := range batch {
		e.mu.Lock()
		d := e.dataset(r.ref.OrgID, r.ref.ID)
		g := d.active
		e.mu.Unlock()
		if g == nil {
			e.tables++
			g = &gen{table: "h" + strconv.Itoa(e.tables), parts: map[dayPart]*stats{}, born: time.Now()}
			if err := e.retry(ctx, func() error {
				_, err := e.ingest.ExecContext(ctx, "CREATE OR REPLACE TABLE "+g.table+hotSchema)
				return err
			}); err != nil {
				return err
			}
		}
		// Statistics come first: a query must never see a row whose fields it does not know.
		e.mu.Lock()
		if d.active != g {
			d.active = g
			for _, t := range d.tails {
				t.hold(g)
			}
		}
		if byDataset[d] == nil && g.filled >= partText {
			g.starts, g.filled = append(g.starts, e.rowSeq), 0
		}
		g.filled += r.size
		for day, s := range r.days {
			p := dayPart{day, len(g.starts)}
			if g.parts[p] == nil {
				g.parts[p] = newStats()
			}
			g.parts[p].merge(s)
			d.learn(s)
		}
		g.lastSeq = seq
		g.size += r.size
		e.hotBytes += r.size
		full := g.size >= e.opt.FlushBytes
		e.mu.Unlock()
		byDataset[d], tables[d] = append(byDataset[d], r), g.table
		if full {
			e.wake()
		}
	}
	first := e.rowSeq
	err := e.retry(ctx, func() error {
		e.rowSeq = first
		return e.appendRows(ctx, byDataset, tables)
	})
	if err != nil {
		return err
	}
	e.mu.Lock()
	for d := range byDataset {
		d.visible = e.rowSeq
		for _, t := range d.tails {
			t.wake()
		}
	}
	e.mu.Unlock()
	return nil
}

// retry repeats an insert that failed, usually because running queries used up the memory.
// It does not give up: the rows are in the log and counted already, and new events have to
// wait behind them. During Open nothing else uses memory, so there it does.
func (e *Engine) retry(ctx context.Context, fn func() error) error {
	wait := 5 * time.Millisecond
	for start := time.Now(); ; {
		err := fn()
		exitIfInvalid(e.log, err)
		if err == nil || ctx.Err() != nil || !e.ready && time.Since(start) > 5*time.Second {
			return err
		}
		if wait == 500*time.Millisecond && e.broken.Load() == nil {
			e.log.Error("could not add logged events to the hot buffer yet", "error", err)
			e.setBroken(err)
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return err
		}
		wait = min(2*wait, 500*time.Millisecond)
	}
}

func (e *Engine) appendRows(ctx context.Context, byDataset map[*dataset][]*request, tables map[*dataset]string) (err error) {
	defer func() {
		if err != nil { // also when BEGIN failed, because an earlier ROLLBACK may have run out of memory
			_, _ = e.ingest.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
		}
	}()
	if _, err := e.ingest.ExecContext(ctx, "BEGIN"); err != nil {
		return err
	}
	text := func(s string) driver.Value {
		if s == "" {
			return nil
		}
		return s
	}
	for d, reqs := range byDataset {
		err := e.ingest.Raw(func(conn any) error {
			a, err := duckdb.NewAppenderFromConn(conn.(driver.Conn), "", tables[d])
			if err != nil {
				return err
			}
			args := make([]driver.Value, 9)
			for _, r := range reqs {
				for i := range r.rows {
					x := &r.rows[i]
					e.rowSeq++
					args[0], args[1], args[2], args[3], args[4] = e.rowSeq, time.UnixMicro(x.time).UTC(), x.id, text(x.level), text(x.service)
					args[5], args[6], args[7], args[8] = text(x.message), text(x.trace), text(x.span), x.attrs
					if err := a.AppendRow(args...); err != nil {
						_ = a.Close()
						return err
					}
				}
			}
			return a.Close()
		})
		if err != nil {
			return err
		}
	}
	return e.commitRows(ctx)
}

// commitRows commits with memory that queries cannot have. DuckDB does not survive running
// out of memory in a commit: it refuses all further work until the process starts again.
func (e *Engine) commitRows(ctx context.Context) error {
	limit := int64(e.opt.MemoryMB) << 20
	if err := e.limitMemory(ctx, limit+commitReserve); err != nil {
		return err
	}
	defer func() { _ = e.limitMemory(context.WithoutCancel(ctx), limit) }() // fails while queries use more, then the next commit does it
	var used int64
	if err := e.db.QueryRowContext(ctx, "SELECT CAST(sum(memory_usage_bytes) AS BIGINT) FROM duckdb_memory()").Scan(&used); err != nil {
		return err
	}
	if used > limit+commitReserve/2 {
		return errors.New("queries use too much memory to commit safely")
	}
	_, err := e.ingest.ExecContext(ctx, "COMMIT")
	return err
}

// exitIfInvalid ends the process when DuckDB will never work again. Every event is in the log,
// and the next start reads it.
func exitIfInvalid(log *slog.Logger, err error) {
	if err != nil && strings.Contains(err.Error(), "database has been invalidated") {
		log.Error("DuckDB failed for good, ending the process so that it starts again", "error", err)
		os.Exit(1)
	}
}

func (e *Engine) limitMemory(ctx context.Context, bytes int64) error {
	_, err := e.db.ExecContext(ctx, fmt.Sprintf("SET GLOBAL memory_limit = '%dB'", bytes))
	return err
}

// learn adds the attributes of new rows to the catalog. The caller holds Engine.mu.
func (d *dataset) learn(s *stats) {
	for p, f := range s.Fields {
		have := d.catalog.Fields[p]
		if have == nil && d.catalog.Overflow && len(d.catalog.Fields) >= maxPaths {
			continue // the catalog has no room for it
		}
		if have == nil || have.typeSet()|f.typeSet() != have.typeSet() {
			d.schema = nil
			break
		}
	}
	d.catalog.merge(s)
}

func (f *fieldStat) typeSet() (set int) {
	for i, n := range f.Count {
		if n > 0 {
			set |= 1 << i
		}
	}
	return set
}

// relearn recomputes the catalog after segments went away. The caller holds Engine.mu.
func (d *dataset) relearn() {
	d.catalog, d.schema = newStats(), nil
	for _, s := range d.segs {
		if s.meta != nil {
			d.catalog.merge(s.meta.Stats)
		}
	}
	for _, g := range []*gen{d.sealed, d.active} {
		if g != nil {
			for _, s := range g.parts {
				d.catalog.merge(s)
			}
		}
	}
}

// load decrypts the metadata of segments registered by an earlier process.
func (e *Engine) load(ctx context.Context, d *dataset) error {
	d.loadMu.Lock()
	defer d.loadMu.Unlock()
	if d.loaded {
		return nil
	}
	key, err := e.opt.Keys.DataKey(ctx, d.org)
	if err != nil {
		return err
	}
	rows, err := e.opt.DB.QueryContext(ctx, `SELECT id, meta FROM engine_segments WHERE dataset_id = ?`, d.id)
	if err != nil {
		return err
	}
	defer rows.Close()
	metas := map[string]*segMeta{}
	for rows.Next() {
		var id string
		var sealed []byte
		if err := rows.Scan(&id, &sealed); err != nil {
			return err
		}
		if metas[id], err = openMeta(key, id, sealed); err != nil {
			return fmt.Errorf("segment %s: %w", id, err)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, s := range d.segs {
		if s.meta == nil {
			if s.meta = metas[s.id]; s.meta == nil {
				return fmt.Errorf("segment %s has no metadata", s.id)
			}
			s.size = s.meta.Stats.Size
			s.index()
		}
	}
	d.loaded = true
	d.relearn()
	return nil
}

// lookup returns the state of an existing dataset with its metadata loaded, or nil.
func (e *Engine) lookup(ctx context.Context, ref core.DatasetRef) (*dataset, error) {
	if err := checkRef(ref); err != nil {
		return nil, err
	}
	e.mu.Lock()
	d := e.datasets[ref.ID]
	e.mu.Unlock()
	if d == nil {
		return nil, nil
	}
	if d.org != ref.OrgID {
		return nil, fmt.Errorf("engine: dataset %s does not belong to org %s", ref.ID, ref.OrgID)
	}
	return d, e.load(ctx, d)
}

func (e *Engine) Stats(ctx context.Context, ds core.DatasetRef) (core.DatasetStats, error) {
	var out core.DatasetStats
	if err := checkRef(ds); err != nil {
		return out, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	d := e.datasets[ds.ID]
	if d == nil || d.org != ds.OrgID {
		return out, nil
	}
	first, last := newStats().min, newStats().max
	for _, s := range d.segs {
		out.Events += s.rows
		out.StoredBytes += s.bytes
		out.RawBytes += s.raw
		first, last = min(first, s.min), max(last, s.max)
	}
	for _, g := range []*gen{d.sealed, d.active} {
		if g == nil {
			continue
		}
		for _, s := range g.parts {
			out.Events += s.rows
			out.PendingInMemory += s.rows
			out.RawBytes += s.raw
			first, last = min(first, s.min), max(last, s.max)
		}
	}
	if out.Events > 0 {
		a, b := time.UnixMicro(first).UTC(), time.UnixMicro(last).UTC()
		out.FirstEvent, out.LastEvent = &a, &b
	}
	return out, nil
}

// Fields lists the core columns and every attribute, most frequent first.
func (e *Engine) Fields(ctx context.Context, ds core.DatasetRef) ([]core.Field, error) {
	d, err := e.lookup(ctx, ds)
	if err != nil || d == nil {
		return []core.Field{}, err
	}
	st, err := e.Stats(ctx, ds)
	if err != nil {
		return nil, err
	}
	out := make([]core.Field, 0, 64)
	for _, c := range lql.CoreColumns {
		out = append(out, core.Field{Name: c.Name, Type: c.Type, Count: st.Events})
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	schema := d.names()
	attrs := make([]core.Field, 0, len(d.catalog.Fields))
	for p, f := range d.catalog.Fields {
		info, _ := schema.Field(queryName(p))
		attrs = append(attrs, core.Field{Name: displayName(p), Type: string(info.Type), Count: f.total(), Examples: slices.Clone(f.Examples)})
	}
	slices.SortFunc(attrs, func(a, b core.Field) int {
		if a.Count != b.Count {
			return int(min(max(b.Count-a.Count, -1), 1))
		}
		return strings.Compare(a.Name, b.Name)
	})
	return append(out, attrs...), nil
}

// DiskBytes is the size of all segments and log files on this disk.
func (e *Engine) DiskBytes() int64 { return e.segBytes.Load() + e.walBytes.Load() }

// Close stops accepting events, moves hot events into segments and releases everything.
// Events that cannot be flushed stay in the log.
func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	var all []*dataset
	for _, d := range e.datasets {
		all = append(all, d)
	}
	e.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var errs []error
	for _, d := range all {
		errs = append(errs, e.flush(ctx, d))
	}
	e.stop()
	return errors.Join(errs...)
}

func (e *Engine) stop() {
	e.cancel()
	e.wg.Wait()
	e.commitMu.Lock()
	defer e.commitMu.Unlock()
	_ = e.wal.close()
	_ = e.ingest.Close()
	_ = e.db.Close()
}
