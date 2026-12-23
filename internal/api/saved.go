package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
	"github.com/yvescomputer/lens/internal/lql"
)

const (
	maxSavedPerOrg      = 1000
	maxDashboardsPerOrg = 200
	maxPanels           = 50
	maxStoredText       = 4 << 20 // saved queries of one org, and the same again for its dashboards
)

var vizKinds = []string{"line", "bar", "area", "stat", "table", "logs"}

// mayRead reports whether the principal may use every dataset the queries read. A stored query
// that no longer parses is hidden from dataset-limited principals, since its dataset is unknown.
func mayRead(p *core.Principal, queries ...string) bool {
	if len(p.Datasets) == 0 {
		return true
	}
	for _, q := range queries {
		if ds, err := lql.DatasetOf(q); err != nil || !p.CanUse(ds) {
			return false
		}
	}
	return true
}

// checkQuery validates a query before it is stored and returns the dataset it reads.
func (a *API) checkQuery(ctx context.Context, p *core.Principal, query string) (dataset string, err error) {
	if len(query) > maxQueryLength {
		return "", invalidField("query", "The query is longer than 32 KB.", "Shorten it.")
	}
	if dataset, err = lql.DatasetOf(query); err != nil {
		return "", err
	}
	_, err = a.lookup(ctx, p, dataset)
	return dataset, err
}

// keep writes the row id after checking, in one transaction, how many other rows and how much text
// the org already has in the table.
func (a *API) keep(ctx context.Context, table, column, orgID, id, text string, limit int, what, stmt string, args ...any) error {
	return a.db.Tx(ctx, func(tx *sql.Tx) error {
		var n, size int
		if err := tx.QueryRowContext(ctx, `SELECT count(*), ifnull(sum(length(CAST(`+column+` AS BLOB))), 0) FROM `+table+` WHERE org_id=? AND id<>?`, orgID, id).Scan(&n, &size); err != nil {
			return err
		}
		if n >= limit {
			return core.Errorf(403, "limit_reached", fmt.Sprintf("This organisation already has %d %s, which is the limit.", n, what), "Delete some that are no longer used.")
		}
		if size+len(text) > maxStoredText {
			return core.Errorf(403, "limit_reached", "The queries in the "+what+" of this organisation would take more than 4 MB.", "Shorten some, or delete some that are no longer used.")
		}
		res, err := tx.ExecContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return notFound(strings.TrimSuffix(strings.Replace(what, "queries", "query", 1), "s"))
		}
		return nil
	})
}

func (a *API) deleteRow(ctx context.Context, table, orgID, id, what string) error {
	res, err := a.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE org_id=? AND id=?`, orgID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return notFound(what)
	}
	return nil
}

// Saved queries

func (a *API) savedRows(ctx context.Context, where string, args ...any) ([]SavedQuery, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT id, name, query, time_range, created_at FROM saved_queries `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SavedQuery{}
	for rows.Next() {
		var s SavedQuery
		var ms int64
		if err := rows.Scan(&s.ID, &s.Name, &s.Query, &s.Range, &ms); err != nil {
			return nil, err
		}
		s.CreatedAt = time.UnixMilli(ms).UTC()
		out = append(out, s)
	}
	return out, rows.Err()
}

func (a *API) saved(ctx context.Context, p *core.Principal, id string) (*SavedQuery, error) {
	list, err := a.savedRows(ctx, `WHERE org_id=? AND id=?`, p.OrgID, id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 || !mayRead(p, list[0].Query) {
		return nil, notFound("saved query")
	}
	return &list[0], nil
}

func (a *API) ListSaved(ctx context.Context, p *core.Principal) ([]SavedQuery, error) {
	if err := need(p, core.ScopeQuery); err != nil {
		return nil, err
	}
	list, err := a.savedRows(ctx, `WHERE org_id=? ORDER BY name, id`, p.OrgID)
	return slices.DeleteFunc(list, func(s SavedQuery) bool { return !mayRead(p, s.Query) }), err
}

func (a *API) CreateSaved(ctx context.Context, p *core.Principal, r *http.Request, in SavedQueryInput) (*SavedQuery, error) {
	if err := need(p, core.ScopeManage); err != nil {
		return nil, err
	}
	s := &SavedQuery{ID: core.NewID("sq"), Query: in.Query, CreatedAt: a.now().UTC().Truncate(time.Millisecond)}
	var err error
	if s.Name, err = validName(in.Name); err != nil {
		return nil, err
	}
	if s.Range, err = validRange(in.Range); err != nil {
		return nil, err
	}
	if _, err := a.checkQuery(ctx, p, in.Query); err != nil {
		return nil, err
	}
	if err := a.keep(ctx, "saved_queries", "query", p.OrgID, s.ID, s.Query, maxSavedPerOrg, "saved queries", `INSERT INTO saved_queries (id, org_id, name, query, time_range, created_at) VALUES (?,?,?,?,?,?)`,
		s.ID, p.OrgID, s.Name, s.Query, s.Range, s.CreatedAt.UnixMilli()); err != nil {
		return nil, err
	}
	a.identity.Audit(ctx, p, r, "saved_query.create", s.ID, map[string]any{"name": s.Name})
	return s, nil
}

func (a *API) UpdateSaved(ctx context.Context, p *core.Principal, r *http.Request, id string, in SavedQueryPatch) (*SavedQuery, error) {
	if err := need(p, core.ScopeManage); err != nil {
		return nil, err
	}
	s, err := a.saved(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if in.Name != nil {
		if s.Name, err = validName(*in.Name); err != nil {
			return nil, err
		}
	}
	if in.Range != nil {
		if s.Range, err = validRange(*in.Range); err != nil {
			return nil, err
		}
	}
	if in.Query != nil {
		if _, err := a.checkQuery(ctx, p, *in.Query); err != nil {
			return nil, err
		}
		s.Query = *in.Query
	}
	if err := a.keep(ctx, "saved_queries", "query", p.OrgID, id, s.Query, maxSavedPerOrg, "saved queries", `UPDATE saved_queries SET name=?, query=?, time_range=? WHERE org_id=? AND id=?`, s.Name, s.Query, s.Range, p.OrgID, id); err != nil {
		return nil, err
	}
	a.identity.Audit(ctx, p, r, "saved_query.update", id, map[string]any{"name": s.Name})
	return s, nil
}

func (a *API) DeleteSaved(ctx context.Context, p *core.Principal, r *http.Request, id string) error {
	if err := need(p, core.ScopeManage); err != nil {
		return err
	}
	s, err := a.saved(ctx, p, id)
	if err != nil {
		return err
	}
	if err := a.deleteRow(ctx, "saved_queries", p.OrgID, id, "saved query"); err != nil {
		return err
	}
	a.identity.Audit(ctx, p, r, "saved_query.delete", id, map[string]any{"name": s.Name})
	return nil
}

// Dashboards

func (d *Dashboard) queries() []string {
	out := make([]string, len(d.Panels))
	for i, p := range d.Panels {
		out[i] = p.Query
	}
	return out
}

func (a *API) dashboardRows(ctx context.Context, where string, args ...any) ([]Dashboard, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT id, name, time_range, panels, created_at, updated_at FROM dashboards `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Dashboard{}
	for rows.Next() {
		var d Dashboard
		var panels string
		var created, updated int64
		if err := rows.Scan(&d.ID, &d.Name, &d.Range, &panels, &created, &updated); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(panels), &d.Panels); err != nil {
			return nil, err
		}
		d.CreatedAt, d.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
		out = append(out, d)
	}
	return out, rows.Err()
}

func (a *API) ListDashboards(ctx context.Context, p *core.Principal) ([]Dashboard, error) {
	if err := need(p, core.ScopeQuery); err != nil {
		return nil, err
	}
	list, err := a.dashboardRows(ctx, `WHERE org_id=? ORDER BY name, id`, p.OrgID)
	return slices.DeleteFunc(list, func(d Dashboard) bool { return !mayRead(p, d.queries()...) }), err
}

func (a *API) dashboard(ctx context.Context, p *core.Principal, id string) (*Dashboard, error) {
	list, err := a.dashboardRows(ctx, `WHERE org_id=? AND id=?`, p.OrgID, id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 || !mayRead(p, list[0].queries()...) {
		return nil, notFound("dashboard")
	}
	return &list[0], nil
}

func (a *API) GetDashboard(ctx context.Context, p *core.Principal, id string) (*Dashboard, error) {
	if err := need(p, core.ScopeQuery); err != nil {
		return nil, err
	}
	return a.dashboard(ctx, p, id)
}

// checkPanels fills in defaults and validates. known holds the queries already stored, which
// stay valid even when their dataset is gone, so that such a dashboard can still be edited.
func (a *API) checkPanels(ctx context.Context, p *core.Principal, panels []Panel, known []string) ([]Panel, error) {
	if len(panels) > maxPanels {
		return nil, invalidField("panels", "A dashboard can have at most 50 panels.", "Split it into several dashboards.")
	}
	out := make([]Panel, len(panels))
	seen := map[string]bool{}
	for i, panel := range panels {
		where := fmt.Sprintf("Panel %d", i+1)
		if panel.ID == "" {
			panel.ID = core.NewID("pan")
		}
		if !opaqueID.MatchString(panel.ID) || seen[panel.ID] {
			return nil, invalidField("panels", where+" has an id that is not valid or used twice.", "Leave the id out for new panels.")
		}
		seen[panel.ID] = true
		if len(panel.Title) > 200 {
			return nil, invalidField("panels", where+" has a title longer than 200 bytes.", "Shorten it.")
		}
		if panel.Viz == "" {
			panel.Viz = "table"
		}
		if !slices.Contains(vizKinds, panel.Viz) {
			return nil, invalidField("panels", where+" has an unknown viz "+quote(panel.Viz)+".", "Use one of: "+strings.Join(vizKinds, ", ")+".")
		}
		if panel.W == 0 {
			panel.W = 6
		}
		if panel.H == 0 {
			panel.H = 4
		}
		if panel.W < 1 || panel.W > 12 || panel.H < 1 || panel.H > 12 {
			return nil, invalidField("panels", where+" has a size outside the grid.", "w and h must be between 1 and 12.")
		}
		if !slices.Contains(known, panel.Query) {
			if _, err := a.checkQuery(ctx, p, panel.Query); err != nil {
				var e *core.Error
				if errors.As(err, &e) {
					in := *e
					in.Message = where + ": " + e.Message
					return nil, &in
				}
				return nil, err
			}
		}
		out[i] = panel
	}
	return out, nil
}

func (a *API) CreateDashboard(ctx context.Context, p *core.Principal, r *http.Request, in DashboardInput) (*Dashboard, error) {
	if err := need(p, core.ScopeManage); err != nil {
		return nil, err
	}
	now := a.now().UTC().Truncate(time.Millisecond)
	d := &Dashboard{ID: core.NewID("dash"), CreatedAt: now, UpdatedAt: now}
	var err error
	if d.Name, err = validName(in.Name); err != nil {
		return nil, err
	}
	if d.Range, err = validRange(in.Range); err != nil {
		return nil, err
	}
	if d.Panels, err = a.checkPanels(ctx, p, in.Panels, nil); err != nil {
		return nil, err
	}
	panels, err := httpx.Encode(d.Panels)
	if err != nil {
		return nil, err
	}
	if err := a.keep(ctx, "dashboards", "panels", p.OrgID, d.ID, string(panels), maxDashboardsPerOrg, "dashboards", `INSERT INTO dashboards (id, org_id, name, time_range, panels, created_at, updated_at) VALUES (?,?,?,?,?,?,?)`,
		d.ID, p.OrgID, d.Name, d.Range, string(panels), now.UnixMilli(), now.UnixMilli()); err != nil {
		return nil, err
	}
	a.identity.Audit(ctx, p, r, "dashboard.create", d.ID, map[string]any{"name": d.Name})
	return d, nil
}

func (a *API) UpdateDashboard(ctx context.Context, p *core.Principal, r *http.Request, id string, in DashboardPatch) (*Dashboard, error) {
	if err := need(p, core.ScopeManage); err != nil {
		return nil, err
	}
	d, err := a.dashboard(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if in.Name != nil {
		if d.Name, err = validName(*in.Name); err != nil {
			return nil, err
		}
	}
	if in.Range != nil {
		if d.Range, err = validRange(*in.Range); err != nil {
			return nil, err
		}
	}
	if in.Panels != nil {
		if d.Panels, err = a.checkPanels(ctx, p, *in.Panels, d.queries()); err != nil {
			return nil, err
		}
	}
	d.UpdatedAt = a.now().UTC().Truncate(time.Millisecond)
	panels, err := httpx.Encode(d.Panels)
	if err != nil {
		return nil, err
	}
	if err := a.keep(ctx, "dashboards", "panels", p.OrgID, id, string(panels), maxDashboardsPerOrg, "dashboards", `UPDATE dashboards SET name=?, time_range=?, panels=?, updated_at=? WHERE org_id=? AND id=?`,
		d.Name, d.Range, string(panels), d.UpdatedAt.UnixMilli(), p.OrgID, id); err != nil {
		return nil, err
	}
	a.identity.Audit(ctx, p, r, "dashboard.update", id, map[string]any{"name": d.Name})
	return d, nil
}

func (a *API) DeleteDashboard(ctx context.Context, p *core.Principal, r *http.Request, id string) error {
	if err := need(p, core.ScopeManage); err != nil {
		return err
	}
	d, err := a.dashboard(ctx, p, id)
	if err != nil {
		return err
	}
	if err := a.deleteRow(ctx, "dashboards", p.OrgID, id, "dashboard"); err != nil {
		return err
	}
	a.identity.Audit(ctx, p, r, "dashboard.delete", id, map[string]any{"name": d.Name})
	return nil
}
