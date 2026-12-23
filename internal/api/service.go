// Package api serves the data routes. Every operation is an exported method on *API that
// takes the caller's principal and does its own scope and dataset checks, so the HTTP
// handlers and the MCP server share one set of authorization rules.
package api

import (
	"context"
	"net/http"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/monitor"
)

type Dataset struct {
	Name          string             `json:"name"`
	Description   string             `json:"description"`
	RetentionDays int                `json:"retention_days"`
	CreatedAt     time.Time          `json:"created_at"`
	Stats         *core.DatasetStats `json:"stats"`
}

type DatasetInput struct {
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	RetentionDays int    `json:"retention_days,omitempty"` // 0 = the most the plan allows
}

// DatasetPatch changes only the fields that are set.
type DatasetPatch struct {
	Description   *string `json:"description,omitempty"`
	RetentionDays *int    `json:"retention_days,omitempty"`
}

// QueryInput times are RFC 3339 or relative ("now-15m"). Empty means the last hour.
type QueryInput struct {
	Query string `json:"query"`
	Start string `json:"start,omitempty"`
	End   string `json:"end,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

type PatternsInput struct {
	Dataset string `json:"dataset"`
	Filter  string `json:"filter,omitempty"`
	Start   string `json:"start,omitempty"`
	End     string `json:"end,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

type CompareInput struct {
	Dataset       string `json:"dataset"`
	Filter        string `json:"filter,omitempty"`
	Start         string `json:"start,omitempty"`
	End           string `json:"end,omitempty"`
	BaselineStart string `json:"baseline_start,omitempty"`
	BaselineEnd   string `json:"baseline_end,omitempty"`
	Limit         int    `json:"limit,omitempty"`
}

type SavedQuery struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Query     string    `json:"query"`
	Range     string    `json:"range"`
	CreatedAt time.Time `json:"created_at"`
}

type SavedQueryInput struct {
	Name  string `json:"name"`
	Query string `json:"query"`
	Range string `json:"range,omitempty"` // like "1h", default "1h"
}

type SavedQueryPatch struct {
	Name  *string `json:"name,omitempty"`
	Query *string `json:"query,omitempty"`
	Range *string `json:"range,omitempty"`
}

type Panel struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Query string `json:"query"`
	Viz   string `json:"viz"` // line|bar|area|stat|table|logs
	W     int    `json:"w"`   // 1..12 grid columns
	H     int    `json:"h"`   // 1..12 grid rows
}

type Dashboard struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Range     string    `json:"range"`
	Panels    []Panel   `json:"panels"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type DashboardInput struct {
	Name   string  `json:"name"`
	Range  string  `json:"range,omitempty"`
	Panels []Panel `json:"panels"`
}

type DashboardPatch struct {
	Name   *string  `json:"name,omitempty"`
	Range  *string  `json:"range,omitempty"`
	Panels *[]Panel `json:"panels,omitempty"`
}

type Limits struct {
	IngestBytesMonth *int64 `json:"ingest_bytes_month"` // null = no limit
	RetentionDays    *int   `json:"retention_days"`     // null = no limit
	Datasets         *int   `json:"datasets"`           // null = no limit
}

type Usage struct {
	Period         string `json:"period"` // "2026-12", UTC
	Plan           string `json:"plan"`   // free|pro|ultra|unlimited
	IngestedBytes  int64  `json:"ingested_bytes"`
	IngestedEvents int64  `json:"ingested_events"`
	StoredBytes    int64  `json:"stored_bytes"`
	Limits         Limits `json:"limits"`
}

type (
	Monitor      = monitor.Monitor
	MonitorInput = monitor.Input
	MonitorPatch = monitor.Patch
	MonitorCheck = monitor.Check
	MonitorTest  = monitor.TestResult
)

// Service lists every operation the MCP server may call. *API implements it.
//
// Reads need the query scope, changes the manage scope; creating or editing a monitor needs both. A dataset-limited principal sees and
// touches only its datasets, including monitors, dashboards and saved queries that read
// others. r is the originating request and is used for the audit log only.
type Service interface {
	// Resolve maps a dataset name to a ref the principal may read.
	Resolve(ctx context.Context, p *core.Principal, name string) (core.DatasetRef, error)
	ListDatasets(ctx context.Context, p *core.Principal) ([]Dataset, error)
	GetDataset(ctx context.Context, p *core.Principal, name string) (*Dataset, error)
	CreateDataset(ctx context.Context, p *core.Principal, r *http.Request, in DatasetInput) (*Dataset, error)
	UpdateDataset(ctx context.Context, p *core.Principal, r *http.Request, name string, in DatasetPatch) (*Dataset, error)
	DeleteDataset(ctx context.Context, p *core.Principal, r *http.Request, name, confirm string) error
	Fields(ctx context.Context, p *core.Principal, dataset string) ([]core.Field, error)

	Query(ctx context.Context, p *core.Principal, in QueryInput) (*core.QueryResult, error)
	Tail(ctx context.Context, p *core.Principal, dataset, filter string) (<-chan core.Event, error)
	Patterns(ctx context.Context, p *core.Principal, in PatternsInput) (*core.PatternResult, error)
	Compare(ctx context.Context, p *core.Principal, in CompareInput) (*core.CompareResult, error)
	Surrounding(ctx context.Context, p *core.Principal, dataset, eventID string, before, after int) ([]core.Event, error)
	Trace(ctx context.Context, p *core.Principal, dataset, traceID string) ([]core.Event, error)

	ListSaved(ctx context.Context, p *core.Principal) ([]SavedQuery, error)
	CreateSaved(ctx context.Context, p *core.Principal, r *http.Request, in SavedQueryInput) (*SavedQuery, error)
	UpdateSaved(ctx context.Context, p *core.Principal, r *http.Request, id string, in SavedQueryPatch) (*SavedQuery, error)
	DeleteSaved(ctx context.Context, p *core.Principal, r *http.Request, id string) error

	ListDashboards(ctx context.Context, p *core.Principal) ([]Dashboard, error)
	GetDashboard(ctx context.Context, p *core.Principal, id string) (*Dashboard, error)
	CreateDashboard(ctx context.Context, p *core.Principal, r *http.Request, in DashboardInput) (*Dashboard, error)
	UpdateDashboard(ctx context.Context, p *core.Principal, r *http.Request, id string, in DashboardPatch) (*Dashboard, error)
	DeleteDashboard(ctx context.Context, p *core.Principal, r *http.Request, id string) error

	ListMonitors(ctx context.Context, p *core.Principal) ([]Monitor, error)
	GetMonitor(ctx context.Context, p *core.Principal, id string) (*Monitor, error)
	CreateMonitor(ctx context.Context, p *core.Principal, r *http.Request, in MonitorInput) (*Monitor, error)
	UpdateMonitor(ctx context.Context, p *core.Principal, r *http.Request, id string, in MonitorPatch) (*Monitor, error)
	DeleteMonitor(ctx context.Context, p *core.Principal, r *http.Request, id string) error
	MonitorHistory(ctx context.Context, p *core.Principal, id string) ([]MonitorCheck, error)
	// TestMonitor runs the check now without changing state or notifying anyone.
	TestMonitor(ctx context.Context, p *core.Principal, id string) (*MonitorTest, error)

	Usage(ctx context.Context, p *core.Principal) (*Usage, error)
}

var _ Service = (*API)(nil)
