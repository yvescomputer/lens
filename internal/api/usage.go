package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/store"
)

// meter counts ingested bytes and events per org and month. Counts are kept in memory and
// written in batches; a crash loses at most the last few seconds of counting, never events.
type meter struct {
	mu     sync.Mutex
	db     *store.DB
	now    func() time.Time
	counts map[meterKey]*count
}

type meterKey struct{ org, period string }

type count struct {
	bytes, events           int64 // total, including what is not written yet
	dirtyBytes, dirtyEvents int64
}

func newMeter(db *store.DB, now func() time.Time) *meter {
	return &meter{db: db, now: now, counts: map[meterKey]*count{}}
}

func (m *meter) period() string { return m.now().UTC().Format("2006-01") }

// load returns the org's count for this month. The caller must hold mu.
func (m *meter) load(ctx context.Context, org string) (*count, error) {
	k := meterKey{org, m.period()}
	if c := m.counts[k]; c != nil {
		return c, nil
	}
	c := &count{}
	err := m.db.QueryRowContext(ctx, `SELECT bytes, events FROM usage WHERE org_id=? AND period=?`, org, k.period).Scan(&c.bytes, &c.events)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	m.counts[k] = c
	return c, nil
}

func (m *meter) get(ctx context.Context, org string) (bytes, events int64, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, err := m.load(ctx, org)
	if err != nil {
		return 0, 0, err
	}
	return c.bytes, c.events, nil
}

// reserve adds the counts before the write, so parallel requests cannot pass the limit together.
// undo takes them back when the write fails. It is nil when the limit is reached.
func (m *meter) reserve(ctx context.Context, org string, bytes, events int64, limit *int64) (undo func(), err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, err := m.load(ctx, org)
	if err != nil || limit != nil && c.bytes+bytes > *limit {
		return nil, err
	}
	c.add(bytes, events)
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		c.add(-bytes, -events)
	}, nil
}

func (c *count) add(bytes, events int64) {
	c.bytes += bytes
	c.events += events
	c.dirtyBytes += bytes
	c.dirtyEvents += events
}

func (m *meter) forget(org string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.counts, meterKey{org, m.period()})
}

// flush adds what was counted since the last flush. The lock is not held while the disk works.
func (m *meter) flush(ctx context.Context) error {
	m.mu.Lock()
	period := m.period()
	delta := map[meterKey]count{}
	for k, c := range m.counts {
		if c.dirtyBytes != 0 || c.dirtyEvents != 0 {
			delta[k] = *c
			c.dirtyBytes, c.dirtyEvents = 0, 0
		} else if k.period != period {
			delete(m.counts, k)
		}
	}
	m.mu.Unlock()
	if len(delta) == 0 {
		return nil
	}
	err := m.db.Tx(ctx, func(tx *sql.Tx) error {
		for k, c := range delta {
			if _, err := tx.ExecContext(ctx, `INSERT INTO usage (org_id, period, bytes, events) VALUES (?,?,?,?)
				ON CONFLICT (org_id, period) DO UPDATE SET bytes=bytes+excluded.bytes, events=events+excluded.events`, k.org, k.period, c.dirtyBytes, c.dirtyEvents); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		for k, d := range delta {
			if c := m.counts[k]; c != nil {
				c.dirtyBytes += d.dirtyBytes
				c.dirtyEvents += d.dirtyEvents
			}
		}
	}
	return err
}

// planCache remembers the limits of an org for a minute, since every ingest asks.
type planCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[string]planEntry
}

type planEntry struct {
	name   string
	limits Limits
	until  time.Time
}

func (a *API) limits(ctx context.Context, orgID string) (Limits, error) {
	e, err := a.planOf(ctx, orgID)
	return e.limits, err
}

// PlanChanged makes the next request read the limits of the org again.
func (a *API) PlanChanged(orgID string) {
	a.plans.mu.Lock()
	defer a.plans.mu.Unlock()
	delete(a.plans.entries, orgID)
}

func (a *API) planOf(ctx context.Context, orgID string) (planEntry, error) {
	a.plans.mu.Lock()
	entry, ok := a.plans.entries[orgID]
	a.plans.mu.Unlock()
	if ok && !a.now().After(entry.until) {
		return entry, nil
	}
	name, limits, err := a.readLimits(ctx, orgID)
	if err != nil {
		return planEntry{}, err
	}
	now := a.now().UTC()
	entry = planEntry{name, limits, now.Add(a.plans.ttl)}
	// Allowances belong to a calendar month, so nothing is remembered across its end.
	if next := nextMonth(now); entry.until.After(next) {
		entry.until = next
	}
	a.plans.mu.Lock()
	defer a.plans.mu.Unlock()
	if a.plans.entries == nil || len(a.plans.entries) > 10_000 {
		a.plans.entries = map[string]planEntry{}
	}
	a.plans.entries[orgID] = entry
	return entry, nil
}

func (a *API) readLimits(ctx context.Context, orgID string) (string, Limits, error) {
	unlimited, err := a.unlimited(ctx, orgID)
	if err != nil || unlimited {
		return "unlimited", Limits{}, err
	}
	name, l := "free", Limits{RetentionDays: &a.cfg.FreeRetentionDays, Datasets: &a.cfg.FreeDatasets}
	if a.cfg.FreeIngestBytes > 0 {
		l.IngestBytesMonth = &a.cfg.FreeIngestBytes
	}
	if a.plan == nil {
		return name, l, nil
	}
	p, err := a.plan(ctx, orgID)
	if err != nil || p == nil {
		return name, l, err
	}
	// A plan never gives less than the free one.
	if l.IngestBytesMonth != nil {
		l.IngestBytesMonth = new(max(*l.IngestBytesMonth, p.IngestBytes))
	}
	l.RetentionDays, l.Datasets = new(max(*l.RetentionDays, p.RetentionDays)), new(max(*l.Datasets, p.Datasets))
	return p.Name, l, nil
}

func nextMonth(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

// UsedBytes returns what an org has sent in a month such as 2026-12.
func (a *API) UsedBytes(ctx context.Context, orgID, period string) (int64, error) {
	if period == a.usage.period() {
		used, _, err := a.usage.get(ctx, orgID)
		return used, err
	}
	var used int64
	err := a.db.QueryRowContext(ctx, `SELECT bytes FROM usage WHERE org_id=? AND period=?`, orgID, period).Scan(&used)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return used, err
}

func (a *API) Usage(ctx context.Context, p *core.Principal) (*Usage, error) {
	if err := need(p, core.ScopeQuery); err != nil {
		return nil, err
	}
	u := &Usage{Period: a.usage.period()}
	plan, err := a.planOf(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}
	u.Plan, u.Limits = plan.name, plan.limits
	if u.IngestedBytes, u.IngestedEvents, err = a.usage.get(ctx, p.OrgID); err != nil {
		return nil, err
	}
	refs, err := a.refs(ctx, `WHERE org_id=?`, p.OrgID)
	if err != nil {
		return nil, err
	}
	for _, ds := range refs {
		s, err := a.engine.Stats(ctx, ds)
		if err != nil {
			return nil, err
		}
		u.StoredBytes += s.StoredBytes
	}
	return u, nil
}

func (a *API) diskFull() error {
	if a.cfg.MaxDiskBytes > 0 && a.engine.DiskBytes() >= a.cfg.MaxDiskBytes {
		return core.Errorf(507, "disk_full", "This server has reached its storage limit and takes no new events.", "The operator can raise LENS_MAX_DISK_GB, shorten retention or delete datasets.")
	}
	return nil
}

func (a *API) quotaExceeded(limit int64) error {
	hint := "Do not retry. Ingest opens again on " + nextMonth(a.now().UTC()).Format(time.DateOnly) + ". Raising log levels or sampling lowers the volume."
	if a.plan != nil {
		hint += " An owner can get more at once under Settings, Plan."
	}
	return core.Errorf(403, "quota_exceeded", fmt.Sprintf("This organisation has used its %.4g GB of ingest for this month.", float64(limit)/1e9), hint)
}

// mayIngest refuses callers whose events could not be stored whatever they send.
func (a *API) mayIngest(ctx context.Context, orgID string) error {
	if err := a.diskFull(); err != nil {
		return err
	}
	limits, err := a.limits(ctx, orgID)
	if err != nil || limits.IngestBytesMonth == nil {
		return err
	}
	used, _, err := a.usage.get(ctx, orgID)
	if err == nil && used >= *limits.IngestBytesMonth {
		return a.quotaExceeded(*limits.IngestBytesMonth)
	}
	return err
}

// Append stores parsed events after checking disk space and quota.
func (a *API) Append(ctx context.Context, ds core.DatasetRef, events []core.Event, raw int64) error {
	if len(events) == 0 {
		return nil
	}
	if err := a.diskFull(); err != nil {
		return err
	}
	limits, err := a.limits(ctx, ds.OrgID)
	if err != nil {
		return err
	}
	n := int64(len(events))
	undo, err := a.usage.reserve(ctx, ds.OrgID, raw, n, limits.IngestBytesMonth)
	if err != nil {
		return err
	}
	if undo == nil {
		return a.quotaExceeded(*limits.IngestBytesMonth)
	}
	if err := a.engine.Append(ctx, ds, events, raw); err != nil {
		undo()
		return err
	}
	return nil
}
