package api

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/ingest"
	"github.com/yvescomputer/lens/internal/monitor"
	"github.com/yvescomputer/lens/internal/store"
)

type Config struct {
	FreeIngestBytes   int64 // per org and month, 0 = no limit
	FreeRetentionDays int
	FreeDatasets      int
	MaxDiskBytes      int64 // ingest answers 507 above it, 0 = no limit
}

type Deps struct {
	Engine   core.Engine
	Identity core.Identity
	DB       *store.DB
	Monitors *monitor.Service
	Config   Config
	// Unlimited reports whether an org has no quota. nil = every org has one.
	Unlimited func(ctx context.Context, orgID string) (bool, error)
	// Plan returns what an org has paid for, nil for the free plan. nil = nothing is for sale here.
	Plan func(ctx context.Context, orgID string) (*core.Plan, error)
	// ClientIP honours trusted proxies. nil = the peer address.
	ClientIP func(r *http.Request) string
	Logger   *slog.Logger
	Now      func() time.Time
}

type API struct {
	engine    core.Engine
	identity  core.Identity
	db        *store.DB
	monitors  *monitor.Service
	cfg       Config
	unlimited func(ctx context.Context, orgID string) (bool, error)
	plan      func(ctx context.Context, orgID string) (*core.Plan, error)
	clientIP  func(r *http.Request) string
	log       *slog.Logger
	now       func() time.Time

	usage      *meter
	perIP      *limiter
	perCaller  *limiter
	queryRate  *limiter
	queries    *gate // running queries per org
	tails      *gate // open tails per org
	parses     *gate // bodies being parsed or stored per org
	lanes      []lane
	bodies     *budget // request bodies in memory
	replies    *budget // large answers in memory, until the client has read them
	plans      planCache
	closeTails context.CancelFunc
	tailsDone  context.Context
	heartbeat  time.Duration

	healthMu sync.Mutex
	healthAt time.Time
	healthOK bool
}

const (
	maxQueriesPerOrg = 8
	maxTailsPerOrg   = 30
	maxParsesPerOrg  = 4
	parseWait        = 30 * time.Second
	queryTimeout     = 30 * time.Second // the engine's own limit is the same
	queryWait        = 15 * time.Second
	tailHeartbeat    = 15 * time.Second
	healthFresh      = 2 * time.Second
)

func New(d Deps) (*API, error) {
	if err := d.DB.Migrate(context.Background(), "api", migrations); err != nil {
		return nil, err
	}
	a := &API{
		engine: d.Engine, identity: d.Identity, db: d.DB, monitors: d.Monitors, cfg: d.Config,
		unlimited: d.Unlimited, plan: d.Plan, clientIP: d.ClientIP, log: d.Logger, now: d.Now,
	}
	if a.unlimited == nil {
		a.unlimited = func(context.Context, string) (bool, error) { return false, nil }
	}
	if a.clientIP == nil {
		a.clientIP = peerIP
	}
	if a.log == nil {
		a.log = slog.Default()
	}
	if a.now == nil {
		a.now = time.Now
	}
	a.usage = newMeter(d.DB, a.now)
	a.perIP = newLimiter(200, 1000, a.now)
	a.perCaller = newLimiter(200, 1000, a.now)
	a.queryRate = newLimiter(10, 100, a.now)
	a.queries = newGate(maxQueriesPerOrg)
	a.tails = newGate(maxTailsPerOrg)
	a.parses = newGate(maxParsesPerOrg)
	// Parsed events can take 60 times the memory of their JSON, so large bodies go one at a time.
	a.lanes = []lane{{make(chan struct{}, 16), 2 << 20}, {make(chan struct{}, 1), ingest.MaxRaw}}
	a.bodies = newBudget(1<<30, 100<<20)
	a.replies = newBudget(1<<30, 256<<20)
	a.plans.ttl = time.Minute
	a.heartbeat = tailHeartbeat
	a.monitors.SetResolver(a.OrgResolver)
	a.tailsDone, a.closeTails = context.WithCancel(context.Background())
	return a, nil
}

var migrations = []string{`
CREATE TABLE datasets (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  retention_days INTEGER NOT NULL,
  created_at INTEGER NOT NULL,
  UNIQUE (org_id, name)
);
CREATE TABLE dropped_datasets (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  name TEXT NOT NULL,
  dropped_at INTEGER NOT NULL
);
CREATE TABLE saved_queries (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  name TEXT NOT NULL,
  query TEXT NOT NULL,
  time_range TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE INDEX saved_queries_org ON saved_queries (org_id);
CREATE TABLE dashboards (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  name TEXT NOT NULL,
  time_range TEXT NOT NULL,
  panels TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX dashboards_org ON dashboards (org_id);
CREATE TABLE usage (
  org_id TEXT NOT NULL,
  period TEXT NOT NULL,
  bytes INTEGER NOT NULL,
  events INTEGER NOT NULL,
  PRIMARY KEY (org_id, period)
) WITHOUT ROWID;
CREATE TABLE health (id INTEGER PRIMARY KEY CHECK (id = 1), checked_at INTEGER NOT NULL);
`}

// Run flushes usage counters and enforces retention until ctx ends.
func (a *API) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { a.every(ctx, 5*time.Second, "usage flush", a.usage.flush) })
	wg.Go(func() { a.every(ctx, time.Hour, "retention", a.enforceRetention) })
}

func (a *API) every(ctx context.Context, interval time.Duration, what string, f func(context.Context) error) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := f(ctx); err != nil && ctx.Err() == nil {
			a.log.Error("background job failed", "job", what, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// CloseTails ends every open tail so the HTTP server can shut down.
func (a *API) CloseTails() { a.closeTails() }

// Close writes the usage counters that are still in memory.
func (a *API) Close() error {
	a.closeTails()
	return a.usage.flush(context.Background())
}

// DeleteOrg removes everything the data side holds for an org. Identity calls it when an org is deleted.
func (a *API) DeleteOrg(ctx context.Context, orgID string) error {
	if err := a.monitors.DeleteOrg(ctx, orgID); err != nil {
		return err
	}
	if err := a.drop(ctx, `WHERE org_id=?`, orgID); err != nil {
		return err
	}
	a.usage.forget(orgID)
	return a.db.Tx(ctx, func(tx *sql.Tx) error {
		for _, table := range []string{"saved_queries", "dashboards", "usage"} {
			if _, err := tx.Exec(`DELETE FROM `+table+` WHERE org_id=?`, orgID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (a *API) enforceRetention(ctx context.Context) error {
	refs, err := a.refs(ctx, ``)
	if err != nil {
		return err
	}
	if a.plan != nil { // an org whose plan ended goes back to the retention of the free one
		for i := range refs {
			l, err := a.limits(ctx, refs[i].OrgID)
			if err != nil {
				return err
			}
			if l.RetentionDays != nil {
				refs[i].RetentionDays = min(refs[i].RetentionDays, *l.RetentionDays)
			}
		}
	}
	return errors.Join(a.sweepDropped(ctx, ""), a.engine.EnforceRetention(ctx, refs))
}

// need is the scope check every operation starts with.
func need(p *core.Principal, scope string) error {
	if p == nil {
		return core.Errorf(401, "unauthorized", "This request needs a token or a session.", "Send Authorization: Bearer <token>.")
	}
	if !p.Has(scope) {
		hint := "Use an API token with the " + scope + " scope. Scopes cannot be added later, so create a new token under Settings, Tokens."
		if p.Kind == "session" {
			hint = "Ask an owner or admin of the organisation to change your role."
		}
		return core.Errorf(403, "missing_scope", "This needs the "+scope+" scope, which the caller does not have.", hint)
	}
	if p.OrgID == "" {
		return core.Errorf(403, "no_org", "This account does not belong to an organisation.", "Accept an invite or create a new account.")
	}
	return nil
}

func notFound(what string) error {
	return core.Errorf(404, "not_found", "This "+what+" does not exist.", "List them first and use an id from the list.")
}

func invalidField(field, msg, hint string) error {
	return core.Errorf(400, "invalid_"+field, msg, hint)
}
