package monitor

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/store"
)

// Sealer encrypts database fields. *keys.Ring implements it.
type Sealer interface {
	Seal(context string, plaintext []byte) ([]byte, error)
	Open(context string, sealed []byte) ([]byte, error)
}

type Deps struct {
	DB       *store.DB
	Engine   core.Engine
	Identity core.Identity
	Sealer   Sealer
	// SecretKey derives each monitor's webhook signing secret from its id.
	SecretKey []byte
	Origin    string
	// Transport sends webhooks. nil = the SSRF-safe transport; only tests should set it.
	Transport http.RoundTripper
	Logger    *slog.Logger
	Now       func() time.Time
}

type Service struct {
	db        *store.DB
	engine    core.Engine
	identity  core.Identity
	sealer    Sealer
	secretKey []byte
	origin    string
	client    *http.Client
	log       *slog.Logger
	now       func() time.Time
	resolver  func(orgID string) core.Resolver
	retryWait time.Duration
	grace     time.Duration // for notifications after a shutdown; the container is killed after a minute

	slots   chan struct{}
	rounds  sync.Map       // org ids with a round going
	running sync.WaitGroup // rounds and notifications

	mailMu sync.Mutex
	mails  map[string][]time.Time // recent notification mails per org
}

func New(d Deps) (*Service, error) {
	if err := d.DB.Migrate(context.Background(), "monitor", migrations); err != nil {
		return nil, err
	}
	s := &Service{db: d.DB, engine: d.Engine, identity: d.Identity, sealer: d.Sealer, secretKey: d.SecretKey, origin: d.Origin,
		log: d.Logger, now: d.Now, retryWait: 2 * time.Second, grace: 10 * time.Second, slots: make(chan struct{}, workers), mails: map[string][]time.Time{}}
	if d.Transport == nil {
		d.Transport = safeTransport()
	}
	s.client = &http.Client{Transport: d.Transport, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s, nil
}

// SetResolver connects dataset lookup. The API owns datasets and is built after the monitors.
func (s *Service) SetResolver(f func(orgID string) core.Resolver) { s.resolver = f }

var migrations = []string{`
CREATE TABLE monitors (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  name TEXT NOT NULL,
  dataset TEXT NOT NULL,
  query TEXT NOT NULL,
  time_window TEXT NOT NULL,
  check_interval TEXT NOT NULL,
  op TEXT NOT NULL,
  threshold REAL NOT NULL,
  notify BLOB NOT NULL,        -- encrypted JSON: webhook URLs often contain a secret
  enabled INTEGER NOT NULL,
  state TEXT NOT NULL,
  last_value REAL,
  last_error TEXT NOT NULL DEFAULT '',
  last_checked_at INTEGER,
  state_since INTEGER,
  alerting INTEGER NOT NULL DEFAULT 0,
  last_notified_at INTEGER NOT NULL DEFAULT 0,
  next_check_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL,
  revision INTEGER NOT NULL DEFAULT 0  -- changes with every edit, so a running check cannot overwrite one
);
CREATE INDEX monitors_org ON monitors (org_id);
CREATE INDEX monitors_due ON monitors (next_check_at) WHERE enabled = 1;
CREATE TABLE monitor_checks (
  monitor_id TEXT NOT NULL REFERENCES monitors (id) ON DELETE CASCADE,
  time INTEGER NOT NULL,
  state TEXT NOT NULL,
  value REAL,
  error TEXT NOT NULL,
  notified INTEGER NOT NULL
);
CREATE INDEX monitor_checks_time ON monitor_checks (monitor_id, time);
`}

// record is a monitor with the scheduler's own fields.
type record struct {
	Monitor
	alerting     bool
	lastNotified time.Time
	revision     int64
}

const columns = `id, org_id, name, dataset, query, time_window, check_interval, op, threshold, notify, enabled, state, last_value, last_error,
	last_checked_at, state_since, alerting, last_notified_at, created_at, revision`

func (s *Service) load(ctx context.Context, where string, args ...any) ([]record, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM monitors `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []record
	for rows.Next() {
		var r record
		var notify []byte
		var checked, since *int64
		var notified, created int64
		if err := rows.Scan(&r.ID, &r.OrgID, &r.Name, &r.Dataset, &r.Query, &r.Window, &r.Interval, &r.Op, &r.Threshold, &notify, &r.Enabled, &r.State, &r.LastValue, &r.LastError,
			&checked, &since, &r.alerting, &notified, &created, &r.revision); err != nil {
			return nil, err
		}
		plain, err := s.sealer.Open(notifyContext(r.ID), notify)
		if err != nil {
			return nil, fmt.Errorf("monitor %s: %w", r.ID, err)
		}
		if err := json.Unmarshal(plain, &r.Notify); err != nil {
			return nil, fmt.Errorf("monitor %s: %w", r.ID, err)
		}
		r.LastCheckedAt, r.StateSince = fromMillis(checked), fromMillis(since)
		r.lastNotified, r.CreatedAt = time.UnixMilli(notified), time.UnixMilli(created).UTC()
		if r.Notify.Webhook != "" {
			r.WebhookSecret = s.secret(r.ID)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func notifyContext(id string) string { return "monitor/" + id + "/notify" }

func fromMillis(ms *int64) *time.Time {
	if ms == nil {
		return nil
	}
	t := time.UnixMilli(*ms).UTC()
	return &t
}

func (s *Service) secret(id string) string {
	h := hmac.New(sha256.New, s.secretKey)
	h.Write([]byte(id))
	return "whsec_" + base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

func (s *Service) List(ctx context.Context, orgID string) ([]Monitor, error) {
	records, err := s.load(ctx, `WHERE org_id=? ORDER BY name, id`, orgID)
	out := make([]Monitor, len(records))
	for i, r := range records {
		out[i] = r.Monitor
	}
	return out, err
}

func (s *Service) get(ctx context.Context, orgID, id string) (*record, error) {
	records, err := s.load(ctx, `WHERE org_id=? AND id=?`, orgID, id)
	if err != nil || len(records) == 0 {
		return nil, err
	}
	return &records[0], nil
}

// Get returns nil when the org has no such monitor.
func (s *Service) Get(ctx context.Context, orgID, id string) (*Monitor, error) {
	r, err := s.get(ctx, orgID, id)
	if r == nil {
		return nil, err
	}
	return &r.Monitor, nil
}

// Create stores a monitor. dataset is the name the query reads, already checked by the caller.
func (s *Service) Create(ctx context.Context, orgID, dataset string, in Input) (*Monitor, error) {
	now := s.now().UTC().Truncate(time.Millisecond)
	m := Monitor{ID: core.NewID("mon"), OrgID: orgID, Dataset: dataset, Name: in.Name, Query: in.Query, Window: or(in.Window, "5m"), Interval: or(in.Interval, "1m"),
		Op: or(in.Op, ">"), Threshold: in.Threshold, Notify: in.Notify, Enabled: in.Enabled == nil || *in.Enabled, State: StatePending, CreatedAt: now}
	if err := s.validate(ctx, &m, true); err != nil {
		return nil, err
	}
	if err := s.tryQuery(ctx, &m); err != nil {
		return nil, err
	}
	notify, err := s.seal(&m)
	if err != nil {
		return nil, err
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM monitors WHERE org_id=?`, orgID).Scan(&n); err != nil {
			return err
		}
		if n >= maxPerOrg {
			return core.Errorf(403, "limit_reached", fmt.Sprintf("This organisation already has %d monitors, which is the limit.", n), "Delete some that are no longer used.")
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO monitors (id, org_id, name, dataset, query, time_window, check_interval, op, threshold, notify, enabled, state, next_check_at, created_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, m.ID, orgID, m.Name, m.Dataset, m.Query, m.Window, m.Interval, m.Op, m.Threshold, notify, m.Enabled, m.State, now.UnixMilli(), now.UnixMilli())
		return err
	})
	if err != nil {
		return nil, err
	}
	if m.Notify.Webhook != "" {
		m.WebhookSecret = s.secret(m.ID)
	}
	return &m, nil
}

func or(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// tryQuery runs the check once, so a query with a mistake is refused now instead of failing every minute.
func (s *Service) tryQuery(ctx context.Context, m *Monitor) error {
	_, _, err := s.evaluate(ctx, m)
	return err
}

func (s *Service) seal(m *Monitor) ([]byte, error) {
	b, err := json.Marshal(m.Notify)
	if err != nil {
		return nil, err
	}
	return s.sealer.Seal(notifyContext(m.ID), b)
}

// Update applies a patch. dataset names what the new query reads and is ignored when the query stays.
// Changing what is checked, or switching the monitor off or on, starts over at pending.
func (s *Service) Update(ctx context.Context, orgID, id, dataset string, in Patch) (*Monitor, error) {
	r, err := s.get(ctx, orgID, id)
	if r == nil {
		return nil, err
	}
	m, old := &r.Monitor, r.Monitor
	if in.Query != nil {
		m.Query, m.Dataset = *in.Query, dataset
	}
	set(&m.Name, in.Name)
	set(&m.Window, in.Window)
	set(&m.Interval, in.Interval)
	set(&m.Op, in.Op)
	set(&m.Threshold, in.Threshold)
	set(&m.Notify, in.Notify)
	set(&m.Enabled, in.Enabled)
	if err := s.validate(ctx, m, in.Notify != nil); err != nil {
		return nil, err
	}
	if m.Query != old.Query || m.Window != old.Window {
		if err := s.tryQuery(ctx, m); err != nil {
			return nil, err
		}
	}
	if m.Query != old.Query || m.Window != old.Window || m.Op != old.Op || m.Threshold != old.Threshold || m.Enabled != old.Enabled {
		m.State, m.LastValue, m.LastError, m.LastCheckedAt, m.StateSince, r.alerting = StatePending, nil, "", nil, nil, false
	}
	notify, err := s.seal(m)
	if err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE monitors SET name=?, dataset=?, query=?, time_window=?, check_interval=?, op=?, threshold=?, notify=?, enabled=?,
		state=?, last_value=?, last_error=?, last_checked_at=?, state_since=?, alerting=?, next_check_at=?, revision=revision+1 WHERE id=? AND revision=?`,
		m.Name, m.Dataset, m.Query, m.Window, m.Interval, m.Op, m.Threshold, notify, m.Enabled,
		m.State, m.LastValue, m.LastError, millis(m.LastCheckedAt), millis(m.StateSince), r.alerting, s.now().UnixMilli(), id, r.revision)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, core.Errorf(409, "conflict", "The monitor was changed at the same time.", "Load it again and repeat the change.")
	}
	m.WebhookSecret = ""
	if m.Notify.Webhook != "" {
		m.WebhookSecret = s.secret(id)
	}
	return m, nil
}

func set[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

func millis(t *time.Time) *int64 {
	if t == nil {
		return nil
	}
	ms := t.UnixMilli()
	return &ms
}

func (s *Service) Delete(ctx context.Context, orgID, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM monitors WHERE org_id=? AND id=?`, orgID, id)
	return err
}

func (s *Service) DeleteOrg(ctx context.Context, orgID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM monitors WHERE org_id=?`, orgID)
	return err
}

const (
	historyShown = 200
	historyKept  = 1000
)

// History returns the latest checks, newest first.
func (s *Service) History(ctx context.Context, id string) ([]Check, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT time, state, value, error, notified FROM monitor_checks WHERE monitor_id=? ORDER BY time DESC LIMIT ?`, id, historyShown)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Check{}
	for rows.Next() {
		var c Check
		var ms int64
		if err := rows.Scan(&ms, &c.State, &c.Value, &c.Error, &c.Notified); err != nil {
			return nil, err
		}
		c.Time = time.UnixMilli(ms).UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

// Test runs the check now and changes nothing.
func (s *Service) Test(ctx context.Context, m *Monitor) *TestResult {
	value, warnings, err := s.evaluate(ctx, m)
	state, message := m.result(value, err)
	return &TestResult{Value: value, Threshold: m.Threshold, Op: m.Op, State: state, Error: message, Warnings: warnings}
}

// TestNotify also sends the result to every channel, marked as a test, and reports delivery problems.
func (s *Service) TestNotify(ctx context.Context, m *Monitor) (*TestResult, error) {
	if m.Notify.Webhook == "" && len(m.Notify.Emails) == 0 {
		return nil, invalid("notify", "This monitor has no email address and no webhook.", "Add one under notify first.")
	}
	res := s.Test(ctx, m)
	if err := s.notify(ctx, m, kindTest, res.Value); err != nil {
		return nil, core.Errorf(502, "notification_failed", "The test notification could not be delivered: "+err.Error(), "Check the address and try again.")
	}
	return res, nil
}

const (
	tick    = 2 * time.Second
	workers = 4 // checks running at once
)

// Run checks monitors when they are due, until ctx ends and running checks are done.
func (s *Service) Run(ctx context.Context) {
	defer s.running.Wait()
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		if err := s.startDue(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("monitor scheduler failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// startDue starts a round for every org with due monitors, unless its last round is still going.
// An org runs one check at a time, so slow queries of one do not take the workers from the others.
func (s *Service) startDue(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT org_id FROM monitors WHERE enabled=1 AND next_check_at<=?`, s.now().UnixMilli())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var org string
		if err := rows.Scan(&org); err != nil {
			return err
		}
		if _, busy := s.rounds.LoadOrStore(org, true); busy {
			continue
		}
		s.running.Go(func() {
			defer s.rounds.Delete(org)
			if err := s.round(ctx, org); err != nil && ctx.Err() == nil {
				s.log.Error("monitor scheduler failed", "org", org, "error", err)
			}
		})
	}
	return rows.Err()
}

func (s *Service) round(ctx context.Context, orgID string) error {
	due, err := s.load(ctx, `WHERE org_id=? AND enabled=1 AND next_check_at<=? ORDER BY next_check_at`, orgID, s.now().UnixMilli())
	if err != nil {
		return err
	}
	for _, r := range due {
		select {
		case s.slots <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		send, err := s.run(ctx, r)
		<-s.slots
		failed := func(err error) {
			if err != nil && ctx.Err() == nil {
				s.log.Error("monitor check failed", "monitor", r.ID, "org", r.OrgID, "error", err)
			}
		}
		failed(err)
		if send != nil { // a webhook can take a minute, which must not hold up any check
			s.running.Go(func() { failed(send()) })
		}
	}
	return nil
}

// run does one scheduled check: evaluate, store the state, then notify. The state is stored
// first so that an edit during the check wins and nobody is told about an outdated rule.
func (s *Service) run(ctx context.Context, r record) (send func() error, err error) {
	value, _, evalErr := s.evaluate(ctx, &r.Monitor)
	if ctx.Err() != nil {
		return nil, ctx.Err() // shutting down; the check runs again after the restart
	}
	var known *core.Error
	if evalErr != nil && !errors.As(evalErr, &known) {
		s.log.Error("monitor query failed", "monitor", r.ID, "org", r.OrgID, "error", evalErr)
	}
	now := s.now()
	state, message := r.result(value, evalErr)
	kind, alerting := next(state, r.alerting, r.Notify.Repeat, r.lastNotified, now)
	since := now.UnixMilli()
	if state == r.State && r.StateSince != nil {
		since = r.StateSince.UnixMilli()
	}
	notified := r.lastNotified
	if kind != kindNone {
		notified = now
	}
	stored := false
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE monitors SET state=?, last_value=?, last_error=?, last_checked_at=?, state_since=?, alerting=?, last_notified_at=?, next_check_at=? WHERE id=? AND revision=?`,
			state, value, message, now.UnixMilli(), since, alerting, notified.UnixMilli(), s.nextCheck(&r.Monitor, now).UnixMilli(), r.ID, r.revision)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil // edited or deleted meanwhile
		}
		stored = true
		if _, err := tx.ExecContext(ctx, `INSERT INTO monitor_checks (monitor_id, time, state, value, error, notified) VALUES (?,?,?,?,?,?)`, r.ID, now.UnixMilli(), state, value, message, kind != kindNone); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM monitor_checks WHERE monitor_id=? AND time < (SELECT time FROM monitor_checks WHERE monitor_id=? ORDER BY time DESC LIMIT 1 OFFSET ?)`, r.ID, r.ID, historyKept)
		return err
	})
	if err != nil || !stored || kind == kindNone {
		return nil, err
	}
	return func() error { return s.deliver(ctx, r, kind, value, now) }, nil
}

func (s *Service) deliver(ctx context.Context, r record, kind string, value *float64, now time.Time) error {
	// A shutdown must not swallow a notification that the state already counts as sent.
	send, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(s.grace, cancel) })()
	if err := s.notify(send, &r.Monitor, kind, value); err != nil {
		_, _ = s.db.ExecContext(context.WithoutCancel(ctx), `UPDATE monitor_checks SET error=? WHERE monitor_id=? AND time=?`, "Notification failed: "+err.Error(), r.ID, now.UnixMilli())
		return err
	}
	return nil
}

// nextCheck spreads checks by up to a tenth of the interval, so monitors made together drift apart.
func (s *Service) nextCheck(m *Monitor, now time.Time) time.Time {
	interval, err := ParseDuration(m.Interval)
	if err != nil {
		interval = maxInterval
	}
	return now.Add(interval - rand.N(interval/10))
}
