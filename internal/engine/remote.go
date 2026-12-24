package engine

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/objects"
)

// With object storage, the segments directory is a cache. A segment is written and read here
// as always. Once nothing is likely to be merged into it any more, it is copied to the
// storage, and after that the file may go when its space is needed. A query that needs it
// brings it back. The files are encrypted before they leave.
//
// The table engine_remote has a row for every object that may exist, written before the
// upload. So a crash never leaves an object that nobody knows about.

const (
	settleAfter = time.Hour           // how long a new segment waits for others to be merged with
	keepMerged  = 14 * 24 * time.Hour // how long a backup may still refer to segments that were merged
	transfers   = 16                  // at once
	uploads     = 4                   // at once
)

func remoteKey(path string) string { return "segments/" + filepath.ToSlash(path) }

// loadRemote reads which segments are in the storage.
func (e *Engine) loadRemote(ctx context.Context) (map[string][]byte, error) {
	rows, err := e.opt.DB.QueryContext(ctx, `SELECT path, sha256 FROM engine_remote WHERE sha256 IS NOT NULL AND due IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]byte{}
	for rows.Next() {
		var path string
		var sum []byte
		if err := rows.Scan(&path, &sum); err != nil {
			return nil, err
		}
		out[path] = sum
	}
	return out, rows.Err()
}

func (e *Engine) remoteLoop() {
	every := min(e.opt.FlushEvery/4, 5*time.Second)
	wait := every
	for {
		e.pause(wait)
		if e.ctx.Err() != nil {
			return
		}
		err := e.syncRemote(e.ctx, time.Now())
		if wait = every; err != nil && e.ctx.Err() == nil {
			e.log.Error("the object storage does not work, the files stay on this disk until it does", "error", err)
			wait = max(every, time.Minute)
		}
	}
}

// syncRemote does one round: delete objects, copy segments to the storage, make room here.
// Deleting and copying take turns, so an object is never deleted while it is being written.
func (e *Engine) syncRemote(ctx context.Context, now time.Time) error {
	e.remoteMu.Lock()
	defer e.remoteMu.Unlock()
	if err := e.deleteObjects(ctx, now); err != nil {
		return err
	}
	if err := e.upload(ctx, now); err != nil {
		return err
	}
	e.evict(0)
	return nil
}

// each calls fn for all items, a few at a time, and stops early after a failure.
func each[T any](ctx context.Context, items []T, atOnce int, fn func(context.Context, T) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	slots := make(chan struct{}, atOnce)
	var wg sync.WaitGroup
	for _, x := range items {
		slots <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := fn(ctx, x); err != nil {
				cancel(err)
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}

func (e *Engine) deleteObjects(ctx context.Context, now time.Time) error {
	type object struct{ path, version string }
	rows, err := e.opt.DB.QueryContext(ctx, `SELECT path, version FROM engine_remote WHERE due <= ?`, now.UnixMicro())
	if err != nil {
		return err
	}
	defer rows.Close()
	var gone []object
	for rows.Next() {
		var o object
		if err := rows.Scan(&o.path, &o.version); err != nil {
			return err
		}
		e.mu.Lock()
		if !e.live[o.path] { // else a query still needs it
			gone = append(gone, o)
		}
		e.mu.Unlock()
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	return each(ctx, gone, transfers, func(ctx context.Context, o object) error {
		if err := e.opt.Remote.Delete(ctx, remoteKey(o.path), o.version); err != nil {
			return fmt.Errorf("delete %s: %w", o.path, err)
		}
		e.hook("object-deleted")
		_, err := e.opt.DB.ExecContext(ctx, `DELETE FROM engine_remote WHERE path = ?`, o.path)
		return err
	})
}

// upload copies segments that are settled, and any others when this disk holds too much.
func (e *Engine) upload(ctx context.Context, now time.Time) error {
	today := dayOf(now.Add(-3 * time.Hour).UnixMicro())
	settled := func(s *segment) bool { return s.day < today && now.Sub(s.born) > settleAfter }
	var quiet []*dataset
	e.mu.Lock()
	for _, d := range e.datasets {
		if slices.ContainsFunc(d.segs, func(s *segment) bool { return s.sum == nil && settled(s) }) {
			quiet = append(quiet, d)
		}
	}
	e.mu.Unlock()
	for _, d := range quiet { // a dataset without new events was not merged since its day ended
		for merged := true; merged; {
			var err error
			if merged, err = e.compact(ctx, d, now); err != nil && ctx.Err() == nil {
				e.log.Error("compaction failed", "dataset", d.id, "error", err)
			}
		}
	}
	var due, early []*segment
	var over int64 // what cannot go from this disk yet, above half of the limit; the rest is for queries
	e.mu.Lock()
	for _, d := range e.datasets {
		for _, s := range d.segs {
			switch {
			case s.sum != nil:
			case settled(s), s.size >= e.mergeLimit()/2:
				due = append(due, s)
			default:
				early, over = append(early, s), over+s.bytes
			}
		}
	}
	over -= e.opt.LocalBytes / 2
	slices.SortFunc(early, func(a, b *segment) int { return cmp.Compare(a.max, b.max) })
	for _, s := range early {
		if over <= 0 {
			break
		}
		due, over = append(due, s), over-s.bytes
	}
	for _, s := range due {
		s.refs++
	}
	e.mu.Unlock()
	defer e.release(nil, due)
	return each(ctx, due, uploads, func(ctx context.Context, s *segment) error {
		if err := e.uploadOne(ctx, s); err != nil {
			return fmt.Errorf("copy %s: %w", s.path, err)
		}
		return nil
	})
}

func (e *Engine) uploadOne(ctx context.Context, s *segment) error {
	// Only a segment that is still registered gets a row: one that was just deleted must not
	// come back in the storage.
	res, err := e.opt.DB.ExecContext(ctx, `INSERT INTO engine_remote(path, dataset_id) SELECT path, dataset_id FROM engine_segments WHERE id = ? ON CONFLICT(path) DO NOTHING`, s.id)
	if err != nil {
		return err
	}
	added, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if added == 0 { // deleted, or an earlier upload broke off
		var due sql.NullInt64
		if err := e.opt.DB.QueryRowContext(ctx, `SELECT due FROM engine_remote WHERE path = ?`, s.path).Scan(&due); errors.Is(err, sql.ErrNoRows) || due.Valid {
			return nil
		} else if err != nil {
			return err
		}
	}
	e.hook("upload-announced")
	o, err := e.opt.Remote.Put(ctx, remoteKey(s.path), filepath.Join(e.segDir, s.path))
	if errors.Is(err, fs.ErrNotExist) { // must not keep the others from being copied
		e.log.Error("a segment file is missing, its events are lost", "path", s.path, "rows", s.rows)
		return nil
	}
	if err != nil {
		return err
	}
	if added == 0 {
		o.Version = "" // there may be two
	}
	e.hook("uploaded")
	if _, err := e.opt.DB.ExecContext(ctx, `UPDATE engine_remote SET sha256 = ?, version = ? WHERE path = ?`, o.SHA256, o.Version, s.path); err != nil {
		return err
	}
	e.hook("upload-registered")
	e.mu.Lock()
	s.sum = o.SHA256
	e.mu.Unlock()
	return nil
}

// evict deletes files that are in the storage too, the longest unused first, when this disk
// has no room for the given bytes. It reports whether it has now.
func (e *Engine) evict(need int64) bool {
	limit := e.opt.LocalBytes
	if e.segBytes.Load()+need <= limit {
		return true
	}
	limit -= limit / 10 // not again for every file
	var idle []*segment
	e.mu.Lock()
	for _, d := range e.datasets {
		for _, s := range d.segs {
			if s.sum != nil && s.local && s.refs == 0 {
				idle = append(idle, s)
			}
		}
	}
	slices.SortFunc(idle, func(a, b *segment) int { return cmp.Compare(a.used, b.used) })
	e.mu.Unlock()
	for _, s := range idle {
		if e.segBytes.Load()+need <= limit {
			break
		}
		if !s.file.TryLock() {
			continue // someone is bringing it back
		}
		e.mu.Lock()
		free := s.refs == 0 && !s.dead && s.local
		if free {
			s.local = false
		}
		e.mu.Unlock()
		if free {
			e.removeFile(s)
			e.hook("evicted")
		}
		s.file.Unlock()
	}
	return e.segBytes.Load()+need <= e.opt.LocalBytes
}

// removeFile deletes the file of a segment. The caller holds s.file.
func (e *Engine) removeFile(s *segment) {
	path := filepath.Join(e.segDir, s.path)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		e.log.Error("could not delete a segment file", "path", s.path, "error", err)
	}
	e.segBytes.Add(-s.bytes)
	e.dirMu.Lock()
	defer e.dirMu.Unlock()
	for p := filepath.Dir(path); p != e.segDir; p = filepath.Dir(p) {
		if os.Remove(p) != nil { // not empty
			break
		}
	}
}

// bring gets back the files of segments that are only in the storage. The caller holds a
// reference to each. It returns the segments that the storage does not have any more; the
// caller must leave them out.
func (e *Engine) bring(ctx context.Context, segs []*segment) (lost []*segment, err error) {
	now := time.Now().UnixMicro()
	var away []*segment
	var size int64
	e.mu.Lock()
	for _, s := range segs {
		if s.used = max(s.used, now); !s.local {
			away, size = append(away, s), size+s.bytes
		}
	}
	e.mu.Unlock()
	if away == nil {
		return nil, nil
	}
	if size > e.opt.LocalBytes/2 {
		return nil, core.Errorf(400, "query_too_large", fmt.Sprintf("The query needs %d MB of older logs that are not on the server.", size>>20), "Use a shorter time range.")
	}
	var mu sync.Mutex
	err = each(ctx, away, transfers, func(ctx context.Context, s *segment) error {
		err := e.bringOne(ctx, s)
		if errors.Is(err, objects.ErrMissing) {
			mu.Lock()
			lost = append(lost, s)
			mu.Unlock()
			return nil
		}
		return err
	})
	var known *core.Error
	switch {
	case err == nil || errors.As(err, &known) || errors.Is(ctx.Err(), context.Canceled):
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		// What has arrived stays here, so the next try gets further.
		err = core.Errorf(503, "still_loading", "Older logs are still being loaded.", "Try again in a few seconds, or use a shorter time range.")
	default:
		e.log.Error("could not load a segment from the object storage", "error", err)
		err = core.Errorf(503, "storage_unavailable", "Older logs cannot be loaded right now.", "Try again in a minute. Newer logs still work.")
	}
	return lost, err
}

func (e *Engine) bringOne(ctx context.Context, s *segment) (err error) {
	select {
	case e.transfers <- struct{}{}:
		defer func() { <-e.transfers }()
	case <-ctx.Done():
		return ctx.Err()
	}
	s.file.Lock() // others wait here for the same file
	defer s.file.Unlock()
	e.mu.Lock()
	local, sum := s.local, s.sum
	e.mu.Unlock()
	if local {
		return nil
	}
	for start := time.Now(); !e.reserve(s.bytes); {
		if time.Since(start) > 5*time.Second {
			return core.Errorf(503, "too_many_queries", "The server is busy with other queries over older logs.", "Try again in a few seconds.")
		}
		select {
		case <-time.After(50 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer func() {
		if err != nil {
			e.segBytes.Add(-s.bytes)
		}
	}()
	final := filepath.Join(e.segDir, s.path)
	tmp := final + ".tmp"
	f, err := e.create(tmp)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	err = e.opt.Remote.Get(ctx, remoteKey(s.path), f, s.bytes, sum)
	if err == nil {
		err = f.Sync() // or a power cut could leave a file of the right size without its content
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, final); err != nil {
		return err
	}
	e.hook("fetched")
	e.mu.Lock()
	s.local = true
	e.mu.Unlock()
	return nil
}

// reserve counts a file before it is here, so that all downloads together stay near the limit.
func (e *Engine) reserve(bytes int64) bool {
	e.segBytes.Add(bytes)
	if e.evict(0) || e.segBytes.Load() <= e.opt.LocalBytes+e.opt.LocalBytes/4 {
		return true
	}
	e.segBytes.Add(-bytes)
	return false
}

// create makes a file and its directory, which removeFile may be deleting at this moment.
func (e *Engine) create(path string) (*os.File, error) {
	e.dirMu.Lock()
	defer e.dirMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
}

// forget leaves out segments that the storage has lost, so that the other events stay readable.
func (e *Engine) forget(d *dataset, lost []*segment) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, s := range lost {
		if slices.Contains(d.segs, s) {
			e.log.Error("a segment is missing in the object storage, its events are lost", "path", s.path, "rows", s.rows)
		}
		delete(e.live, s.path)
	}
	d.segs = without(d.segs, lost)
	d.relearn()
}
