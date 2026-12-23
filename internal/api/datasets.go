package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

const (
	maxRetentionDays = 3650
	maxDescription   = 2000
)

var datasetName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

type datasetRow struct {
	ref         core.DatasetRef
	description string
	created     time.Time
}

func (a *API) rows(ctx context.Context, where string, args ...any) ([]datasetRow, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT org_id, id, name, retention_days, description, created_at FROM datasets `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []datasetRow
	for rows.Next() {
		var d datasetRow
		var ms int64
		if err := rows.Scan(&d.ref.OrgID, &d.ref.ID, &d.ref.Name, &d.ref.RetentionDays, &d.description, &ms); err != nil {
			return nil, err
		}
		d.created = time.UnixMilli(ms).UTC()
		out = append(out, d)
	}
	return out, rows.Err()
}

func (a *API) refs(ctx context.Context, where string, args ...any) ([]core.DatasetRef, error) {
	rows, err := a.rows(ctx, where, args...)
	out := make([]core.DatasetRef, len(rows))
	for i, d := range rows {
		out[i] = d.ref
	}
	return out, err
}

// lookup finds a dataset of the principal's org and checks the principal's dataset list. It does not check scopes.
func (a *API) lookup(ctx context.Context, p *core.Principal, name string) (*datasetRow, error) {
	if !p.CanUse(name) {
		return nil, core.Errorf(403, "forbidden", "This token may not use the dataset "+quote(name)+".", "It is limited to: "+strings.Join(p.Datasets, ", ")+".")
	}
	rows, err := a.rows(ctx, `WHERE org_id=? AND name=?`, p.OrgID, name)
	if err != nil {
		return nil, err
	}
	if len(rows) == 1 {
		return &rows[0], nil
	}
	all, err := a.refs(ctx, `WHERE org_id=? ORDER BY name`, p.OrgID)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, d := range all {
		if p.CanUse(d.Name) {
			names = append(names, d.Name)
		}
	}
	hint := "There are no datasets yet. Send events to /v1/ingest/<name> to create one."
	if len(names) > 0 {
		hint = "Available datasets: " + strings.Join(names, ", ") + "."
	}
	return nil, core.Errorf(404, "dataset_not_found", "There is no dataset named "+quote(name)+".", hint)
}

func (a *API) Resolve(ctx context.Context, p *core.Principal, name string) (core.DatasetRef, error) {
	if err := need(p, core.ScopeQuery); err != nil {
		return core.DatasetRef{}, err
	}
	d, err := a.lookup(ctx, p, name)
	if err != nil {
		return core.DatasetRef{}, err
	}
	return d.ref, nil
}

// OrgResolver resolves names for the server's own checks. It is not limited by a principal, only by the org.
func (a *API) OrgResolver(orgID string) core.Resolver {
	p := &core.Principal{Kind: "system", OrgID: orgID, Scopes: []string{core.ScopeQuery}}
	return a.resolver(p)
}

func (a *API) resolver(p *core.Principal) core.Resolver {
	return func(ctx context.Context, name string) (core.DatasetRef, error) { return a.Resolve(ctx, p, name) }
}

func (a *API) dataset(ctx context.Context, d datasetRow) (*Dataset, error) {
	stats, err := a.engine.Stats(ctx, d.ref)
	if err != nil {
		return nil, err
	}
	return &Dataset{Name: d.ref.Name, Description: d.description, RetentionDays: d.ref.RetentionDays, CreatedAt: d.created, Stats: &stats}, nil
}

func (a *API) ListDatasets(ctx context.Context, p *core.Principal) ([]Dataset, error) {
	if err := need(p, core.ScopeQuery); err != nil {
		return nil, err
	}
	rows, err := a.rows(ctx, `WHERE org_id=? ORDER BY name`, p.OrgID)
	if err != nil {
		return nil, err
	}
	out := []Dataset{}
	for _, row := range rows {
		if !p.CanUse(row.ref.Name) {
			continue
		}
		d, err := a.dataset(ctx, row)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, nil
}

func (a *API) GetDataset(ctx context.Context, p *core.Principal, name string) (*Dataset, error) {
	if err := need(p, core.ScopeQuery); err != nil {
		return nil, err
	}
	row, err := a.lookup(ctx, p, name)
	if err != nil {
		return nil, err
	}
	return a.dataset(ctx, *row)
}

func (a *API) CreateDataset(ctx context.Context, p *core.Principal, r *http.Request, in DatasetInput) (*Dataset, error) {
	if err := need(p, core.ScopeManage); err != nil {
		return nil, err
	}
	if len(p.Datasets) > 0 {
		return nil, core.Errorf(403, "forbidden", "This token is limited to certain datasets and cannot create new ones.", "Use a token without a dataset limit.")
	}
	row, created, err := a.insertDataset(ctx, p.OrgID, in)
	if err != nil {
		return nil, err
	}
	if !created {
		return nil, core.Errorf(409, "dataset_exists", "A dataset named "+quote(in.Name)+" already exists.", "Use it as it is, or pick another name.")
	}
	a.identity.Audit(ctx, p, r, "dataset.create", in.Name, map[string]any{"retention_days": row.ref.RetentionDays})
	return a.dataset(ctx, *row)
}

// insertDataset returns created=false with the existing row when the name is taken.
func (a *API) insertDataset(ctx context.Context, orgID string, in DatasetInput) (row *datasetRow, created bool, err error) {
	if !datasetName.MatchString(in.Name) {
		return nil, false, core.Errorf(400, "invalid_dataset_name", "The dataset name "+quote(in.Name)+" is not valid.", "Use 1 to 63 characters: lowercase letters, digits, - and _, starting with a letter or digit.")
	}
	if err := validDescription(in.Description); err != nil {
		return nil, false, err
	}
	limits, err := a.limits(ctx, orgID)
	if err != nil {
		return nil, false, err
	}
	days := in.RetentionDays
	if days == 0 {
		days = a.cfg.FreeRetentionDays
	}
	if err := validRetention(days, limits); err != nil {
		return nil, false, err
	}
	d := datasetRow{
		ref:         core.DatasetRef{OrgID: orgID, ID: core.NewID("ds"), Name: in.Name, RetentionDays: days},
		description: in.Description, created: a.now().UTC().Truncate(time.Millisecond),
	}
	err = a.db.Tx(ctx, func(tx *sql.Tx) error {
		var ms int64
		err := tx.QueryRowContext(ctx, `SELECT id, retention_days, description, created_at FROM datasets WHERE org_id=? AND name=?`, orgID, in.Name).
			Scan(&d.ref.ID, &d.ref.RetentionDays, &d.description, &ms)
		if err == nil {
			d.created = time.UnixMilli(ms).UTC()
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM datasets WHERE org_id=?`, orgID).Scan(&n); err != nil {
			return err
		}
		if limits.Datasets != nil && n >= *limits.Datasets {
			return core.Errorf(403, "dataset_limit", fmt.Sprintf("This organisation already has %d datasets, which is the limit.", n), "Send events to an existing dataset, or delete one that is not needed.")
		}
		created = true
		_, err = tx.ExecContext(ctx, `INSERT INTO datasets (id, org_id, name, description, retention_days, created_at) VALUES (?,?,?,?,?,?)`,
			d.ref.ID, orgID, d.ref.Name, d.description, d.ref.RetentionDays, d.created.UnixMilli())
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return &d, created, nil
}

func validDescription(s string) error {
	if len(s) > maxDescription {
		return invalidField("description", "The description is longer than 2000 bytes.", "Shorten it.")
	}
	return nil
}

func validRetention(days int, limits Limits) error {
	most := maxRetentionDays
	if limits.RetentionDays != nil {
		most = *limits.RetentionDays
	}
	if days < 1 || days > most {
		return invalidField("retention_days", fmt.Sprintf("retention_days must be between 1 and %d.", most), "Pick a number in that range.")
	}
	return nil
}

func (a *API) UpdateDataset(ctx context.Context, p *core.Principal, r *http.Request, name string, in DatasetPatch) (*Dataset, error) {
	if err := need(p, core.ScopeManage); err != nil {
		return nil, err
	}
	row, err := a.lookup(ctx, p, name)
	if err != nil {
		return nil, err
	}
	changed := map[string]any{}
	if in.Description != nil {
		if err := validDescription(*in.Description); err != nil {
			return nil, err
		}
		row.description = *in.Description
		changed["description"] = true
	}
	if in.RetentionDays != nil {
		limits, err := a.limits(ctx, p.OrgID)
		if err != nil {
			return nil, err
		}
		if err := validRetention(*in.RetentionDays, limits); err != nil {
			return nil, err
		}
		row.ref.RetentionDays = *in.RetentionDays
		changed["retention_days"] = *in.RetentionDays
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE datasets SET description=?, retention_days=? WHERE id=?`, row.description, row.ref.RetentionDays, row.ref.ID); err != nil {
		return nil, err
	}
	a.identity.Audit(ctx, p, r, "dataset.update", name, changed)
	return a.dataset(ctx, *row)
}

func (a *API) DeleteDataset(ctx context.Context, p *core.Principal, r *http.Request, name, confirm string) error {
	if err := need(p, core.ScopeManage); err != nil {
		return err
	}
	row, err := a.lookup(ctx, p, name)
	if err != nil {
		return err
	}
	if confirm != name {
		return core.Errorf(400, "confirm_required", "Deleting a dataset removes all its events for good.", "Repeat the request with confirm="+name+".")
	}
	if err := a.drop(ctx, `WHERE id=?`, row.ref.ID); err != nil {
		return err
	}
	a.identity.Audit(ctx, p, r, "dataset.delete", name, nil)
	return nil
}

// drop removes the rows first, so no request can reach the data any more, and remembers the
// refs so the hourly sweep can finish if the process dies or the disk fails halfway.
func (a *API) drop(ctx context.Context, where string, arg any) error {
	err := a.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO dropped_datasets (id, org_id, name, dropped_at) SELECT id, org_id, name, ? FROM datasets `+where, a.now().UnixMilli(), arg); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM datasets `+where, arg)
		return err
	})
	if err != nil {
		return err
	}
	return a.sweepDropped(context.WithoutCancel(ctx), where, arg)
}

// sweepDropped deletes the data of dropped datasets. A row is kept for ten minutes and swept
// again, which catches a request that was already writing when the dataset was deleted.
func (a *API) sweepDropped(ctx context.Context, where string, args ...any) error {
	rows, err := a.db.QueryContext(ctx, `SELECT org_id, id, name, dropped_at FROM dropped_datasets `+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	type dropped struct {
		ref core.DatasetRef
		at  int64
	}
	var all []dropped
	for rows.Next() {
		var d dropped
		if err := rows.Scan(&d.ref.OrgID, &d.ref.ID, &d.ref.Name, &d.at); err != nil {
			return err
		}
		all = append(all, d)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, d := range all {
		if err := a.engine.DropDataset(ctx, d.ref); err != nil {
			errs = append(errs, err)
		} else if d.at < a.now().Add(-10*time.Minute).UnixMilli() {
			_, err := a.db.ExecContext(ctx, `DELETE FROM dropped_datasets WHERE id=?`, d.ref.ID)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (a *API) Fields(ctx context.Context, p *core.Principal, dataset string) ([]core.Field, error) {
	ds, err := a.Resolve(ctx, p, dataset)
	if err != nil {
		return nil, err
	}
	fields, err := a.engine.Fields(ctx, ds)
	if fields == nil {
		fields = []core.Field{}
	}
	return fields, err
}
