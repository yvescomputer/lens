package engine

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/lql"
)

const (
	tailEvery = 200 * time.Millisecond // new events are collected this long before a check
	tailBatch = 500                    // newest events delivered per check
	tailBytes = 2 << 20                // of attributes per check, and of events waiting for a slow reader
	tailSlots = 4                      // checks running at once
	maxTails  = 500
)

// tail is one live reader. It runs the filter in the database over rows that arrived since
// its last check, so a filter means exactly the same here as in a query.
type tail struct {
	changed chan struct{}
	held    []*gen // hot tables with rows it may not have seen, guarded by Engine.mu
}

// hold keeps a hot table readable for the tail even when it is flushed before the next
// check. The caller holds Engine.mu.
func (t *tail) hold(g *gen) {
	g.refs++
	t.held = append(t.held, g)
}

func (t *tail) wake() {
	select {
	case t.changed <- struct{}{}:
	default:
	}
}

func (e *Engine) Tail(ctx context.Context, ref core.DatasetRef, filter string) (<-chan core.Event, error) {
	if err := checkRef(ref); err != nil {
		return nil, err
	}
	// Report mistakes in the filter now rather than when the first event arrives.
	if _, _, err := e.tailPlan(ctx, ref, filter); err != nil {
		return nil, err
	}
	t := &tail{changed: make(chan struct{}, 1)}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, errClosed
	}
	n := 0
	for _, d := range e.datasets {
		n += len(d.tails)
	}
	if n >= maxTails {
		return nil, core.Errorf(429, "too_many_tails", "Too many live tails are open.", "Close one, or poll with a query.")
	}
	d := e.dataset(ref.OrgID, ref.ID)
	d.tails = append(d.tails, t)
	for _, g := range []*gen{d.sealed, d.active} {
		if g != nil {
			t.hold(g)
		}
	}
	out := make(chan core.Event, 2*tailBatch)
	cursor := d.visible
	e.wg.Go(func() { e.follow(ctx, ref, d, t, filter, cursor, out) })
	return out, nil
}

func (e *Engine) tailPlan(ctx context.Context, ref core.DatasetRef, filter string) (*lql.Plan, *schema, error) {
	d, err := e.lookup(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	sch := &schema{}
	if d != nil {
		e.mu.Lock()
		sch = d.names()
		e.mu.Unlock()
	}
	p, err := lql.CompileFilter(filter, "sort by _time desc, _id desc", lql.Options{Now: time.Now().UTC(), Start: minTime, End: maxTime, Schema: sch, Limit: tailBatch})
	return p, sch, err
}

func (e *Engine) follow(ctx context.Context, ref core.DatasetRef, d *dataset, t *tail, filter string, cursor int64, out chan<- core.Event) {
	defer func() {
		close(out)
		e.mu.Lock()
		d.tails = slices.DeleteFunc(d.tails, func(x *tail) bool { return x == t })
		held := t.held
		e.mu.Unlock()
		e.release(held, nil)
	}()
	var sent []int // sizes of the events in out, and of older ones
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.ctx.Done():
			return
		case <-t.changed:
		}
		select { // let a burst settle into one check
		case <-time.After(tailEvery):
		case <-ctx.Done():
			return
		case <-e.ctx.Done():
			return
		}
		select {
		case e.checks <- struct{}{}:
		case <-ctx.Done():
			return
		case <-e.ctx.Done():
			return
		}
		e.mu.Lock()
		upTo, tables := d.visible, slices.Clone(t.held)
		var full []*gen // tables that get no more rows are done with after this check
		t.held = slices.DeleteFunc(t.held, func(g *gen) bool {
			if g.dead {
				full = append(full, g)
			}
			return g.dead
		})
		e.mu.Unlock()
		found, err := e.arrived(ctx, ref, filter, tables, cursor, upTo)
		e.release(full, nil)
		cursor = upTo
		if err != nil && ctx.Err() == nil && e.ctx.Err() == nil {
			e.log.Warn("a live tail missed events", "dataset", ref.ID, "error", err)
		}
		for _, ev := range found {
			sent = sent[max(0, len(sent)-len(out)):]
			waiting, size := 0, len(ev.Message)+weight(ev.Attrs)
			for _, n := range sent {
				waiting += n
			}
			if len(out) == cap(out) || len(out) > 0 && waiting+size > tailBytes {
				continue // a slow reader loses events
			}
			out <- ev // never blocks, this is the only sender
			sent = append(sent, size)
		}
		<-e.checks
	}
}

// weight is roughly the size of a value in memory.
func weight(v any) int {
	n := 16
	switch v := v.(type) {
	case string:
		n += len(v)
	case []any:
		for _, x := range v {
			n += weight(x)
		}
	case map[string]any:
		for k, x := range v {
			n += len(k) + weight(x)
		}
	}
	return n
}

// arrived returns matching events with an arrival number in (after, upTo], in time order.
func (e *Engine) arrived(ctx context.Context, ref core.DatasetRef, filter string, tables []*gen, after, upTo int64) ([]core.Event, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	p, sch, err := e.tailPlan(ctx, ref, filter)
	if err != nil {
		return nil, err
	}
	v := &view{e: e, schema: sch, max: tailBytes}
	e.mu.Lock()
	for _, g := range tables {
		src := &source{rel: g.table, loc: "rowid", json: "attrs", where: fmt.Sprintf("_seq > %d AND _seq <= %d", after, upTo)}
		for _, s := range g.parts {
			src.stats = append(src.stats, s)
		}
		src.fields = catalogOf(src.stats)
		v.sources = append(v.sources, src)
	}
	e.mu.Unlock()
	rows, _, err := v.run(ctx, p, tailBatch)
	if err != nil {
		return nil, err
	}
	found := events(p, rows)
	slices.Reverse(found)
	return found, nil
}
