// Package core holds the types and interfaces shared by every Lens server package.
// It has no dependencies outside the standard library.
package core

import (
	"context"
	"net/http"
	"time"
)

// Event is one stored log record. Known fields are promoted to columns; everything
// else stays in Attrs with its original nesting and JSON types.
type Event struct {
	ID      string         `json:"_id"`
	Time    time.Time      `json:"_time"`
	Level   string         `json:"level,omitempty"` // trace|debug|info|warn|error|fatal, or "" when unknown
	Service string         `json:"service,omitempty"`
	Message string         `json:"message,omitempty"`
	TraceID string         `json:"trace_id,omitempty"`
	SpanID  string         `json:"span_id,omitempty"`
	Attrs   map[string]any `json:"attrs,omitempty"`
}

// DatasetRef identifies a dataset. ID and OrgID are opaque and safe in file paths ([a-z0-9_]).
type DatasetRef struct {
	OrgID         string
	ID            string
	Name          string
	RetentionDays int
}

// Resolver maps a dataset name to a ref inside the caller's org. It must return an
// *Error with code "dataset_not_found" (listing available names in the hint) or
// "forbidden" when the principal may not read it.
type Resolver func(ctx context.Context, name string) (DatasetRef, error)

// KeyProvider returns the 32-byte AES-256 data key for an org.
type KeyProvider interface {
	DataKey(ctx context.Context, orgID string) ([]byte, error)
}

type QueryRequest struct {
	Query   string    // LQL, e.g. ['web'] | where level == "error" | summarize count() by service
	Start   time.Time // inclusive; zero = End-1h
	End     time.Time // exclusive; zero = now
	Limit   int       // row cap, 0 = 1000, max 50000
	Resolve Resolver
}

type Column struct {
	Name string `json:"name"`
	Type string `json:"type"` // datetime|string|long|real|bool|dynamic|timespan
}

type QueryStats struct {
	ElapsedMS    float64 `json:"elapsed_ms"`
	RowsScanned  int64   `json:"rows_scanned"`
	BytesScanned int64   `json:"bytes_scanned"`
	Segments     int     `json:"segments"`
}

type QueryResult struct {
	Dataset   string    `json:"dataset"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	Columns   []Column  `json:"columns"`
	Rows      [][]any   `json:"rows"`
	Truncated bool      `json:"truncated"` // more rows existed than the limit
	// Warnings are plain sentences about a query that ran but may not mean what was
	// intended, such as a field no event has. Every surface shows them.
	Warnings []string   `json:"warnings,omitempty"`
	Stats    QueryStats `json:"stats"`
}

type Field struct {
	Name     string   `json:"name"` // dotted path usable directly in LQL
	Type     string   `json:"type"` // string|long|real|bool|dynamic|datetime
	Count    int64    `json:"count"`
	Examples []string `json:"examples,omitempty"` // up to 5 short sample values
}

type DatasetStats struct {
	Events          int64      `json:"events"`
	StoredBytes     int64      `json:"stored_bytes"` // on disk, compressed
	RawBytes        int64      `json:"raw_bytes"`    // as ingested
	FirstEvent      *time.Time `json:"first_event"`
	LastEvent       *time.Time `json:"last_event"`
	PendingInMemory int64      `json:"pending_in_memory"`
}

// PatternRequest clusters messages into templates ("user <*> logged in").
type PatternRequest struct {
	Dataset DatasetRef
	Filter  string // optional LQL boolean expression, the part after "where"
	Start   time.Time
	End     time.Time
	Limit   int // default 20
}

type Pattern struct {
	Template string    `json:"template"`
	Count    int64     `json:"count"`
	Share    float64   `json:"share"` // 0..1 of matched events
	Levels   []string  `json:"levels"`
	Services []string  `json:"services"`
	First    time.Time `json:"first_seen"`
	Last     time.Time `json:"last_seen"`
	SampleID string    `json:"sample_id"`
	Sample   string    `json:"sample"`
	Histo    []int64   `json:"histogram"` // 24 equal buckets over the range
}

type PatternResult struct {
	Patterns []Pattern `json:"patterns"`
	Matched  int64     `json:"matched"`
	Sampled  bool      `json:"sampled"` // true when only part of the matched events was clustered
}

// CompareRequest finds what is different in [Start,End) against the baseline window.
type CompareRequest struct {
	Dataset       DatasetRef
	Filter        string
	Start         time.Time
	End           time.Time
	BaselineStart time.Time // zero = the window of equal length just before Start
	BaselineEnd   time.Time
	Limit         int
}

type Difference struct {
	Field         string  `json:"field"`
	Value         string  `json:"value"`
	Count         int64   `json:"count"`
	BaselineCount int64   `json:"baseline_count"`
	Share         float64 `json:"share"`
	BaselineShare float64 `json:"baseline_share"`
	Score         float64 `json:"score"` // higher = more surprising
	Kind          string  `json:"kind"`  // new|more|less|gone
}

type CompareResult struct {
	Matched         int64        `json:"matched"`
	BaselineMatched int64        `json:"baseline_matched"`
	Differences     []Difference `json:"differences"`
	NewPatterns     []Pattern    `json:"new_patterns"`
}

// Engine stores and queries events. Implemented by internal/engine.
type Engine interface {
	// Append returns only after the events are durable. rawBytes is the uncompressed request size.
	Append(ctx context.Context, ds DatasetRef, events []Event, rawBytes int64) error
	Query(ctx context.Context, req QueryRequest) (*QueryResult, error)
	// Tail streams new events matching filter until ctx ends. Slow readers lose events, never block ingest.
	Tail(ctx context.Context, ds DatasetRef, filter string) (<-chan Event, error)
	Fields(ctx context.Context, ds DatasetRef) ([]Field, error)
	Stats(ctx context.Context, ds DatasetRef) (DatasetStats, error)
	Patterns(ctx context.Context, req PatternRequest) (*PatternResult, error)
	Compare(ctx context.Context, req CompareRequest) (*CompareResult, error)
	// Surrounding returns events around the given event in time order, the event itself included.
	Surrounding(ctx context.Context, ds DatasetRef, eventID string, before, after int) ([]Event, error)
	DropDataset(ctx context.Context, ds DatasetRef) error
	// EnforceRetention deletes segments older than each dataset's RetentionDays.
	EnforceRetention(ctx context.Context, datasets []DatasetRef) error
	// DiskBytes is the total size of all segments and write-ahead logs.
	DiskBytes() int64
	Close() error
}

// Scopes for API tokens and OAuth grants. Sessions hold every scope their role allows.
const (
	ScopeIngest = "ingest" // write events
	ScopeQuery  = "query"  // read events, fields, patterns, monitors, dashboards, saved queries
	ScopeManage = "manage" // create/edit/delete datasets, monitors, dashboards, saved queries
	// Account, security, members, tokens and audit are session-only: no token can reach them.
)

const (
	RoleOwner  = "owner"
	RoleAdmin  = "admin"
	RoleMember = "member"
)

// Plan is what an org has paid for. 0 = the limit of the free plan.
type Plan struct {
	Name          string
	IngestBytes   int64 // this month, extra usage included
	RetentionDays int
	Datasets      int
}

// Principal is the authenticated caller.
type Principal struct {
	Kind     string // session|token|oauth
	ID       string // session, token or grant id
	Name     string // token/client name, for the audit log
	UserID   string // empty for org tokens whose creator was removed
	OrgID    string
	Role     string
	Scopes   []string
	Datasets []string // dataset names the token is limited to; empty = all
}

func (p *Principal) Has(scope string) bool {
	for _, s := range p.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

func (p *Principal) CanUse(dataset string) bool {
	if len(p.Datasets) == 0 {
		return true
	}
	for _, d := range p.Datasets {
		if d == dataset {
			return true
		}
	}
	return false
}

// Identity is what the API, MCP and monitor packages need from internal/identity.
type Identity interface {
	// Authenticate reads the session cookie or bearer token. Errors are *Error (unauthorized, ...).
	Authenticate(r *http.Request) (*Principal, error)
	// Routes registers /v1/auth/*, /v1/me*, /v1/orgs*, /v1/members*, /v1/invites*, /v1/tokens*,
	// /v1/audit, /oauth/* and /.well-known/oauth-* on mux.
	Routes(mux *http.ServeMux)
	Audit(ctx context.Context, p *Principal, r *http.Request, action, target string, meta map[string]any)
	SendMail(ctx context.Context, m Mail) error
	// OrgEmails returns verified addresses of the org's members, for monitor notifications.
	OrgEmails(ctx context.Context, orgID string) ([]string, error)
	// MemberEmail returns the address of one member, or "" when there is no such member.
	MemberEmail(ctx context.Context, orgID, userID string) (string, error)
}

type Mail struct {
	To      string
	Subject string
	Heading string
	Body    []string // paragraphs of plain text
	Code    string   // optional large code block
	Button  string   // optional button label
	URL     string   // button target
	Footer  string
}

// Error is the only error type that reaches an API caller. Hint must tell an agent
// exactly how to fix the request.
type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	Docs    string `json:"docs,omitempty"`
	// Position is the byte offset in an LQL query for syntax errors.
	Position *int `json:"position,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func Errorf(status int, code, message, hint string) *Error {
	return &Error{Status: status, Code: code, Message: message, Hint: hint}
}

type ctxKey struct{}

func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

func PrincipalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKey{}).(*Principal)
	return p
}
