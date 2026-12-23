package api

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

const (
	maxQueryLength = 32 << 10
	maxQueryLimit  = 50_000
	maxTraceEvents = 5_000
)

var opaqueID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// slot waits for one of the org's query slots and bounds how long the query may run.
func (a *API) slot(ctx context.Context, p *core.Principal) (context.Context, func(), error) {
	if ok, wait := a.queryRate.allow(p.Kind+p.ID, 1); !ok {
		return nil, nil, &rateLimited{wait, "This caller sends too many queries."}
	}
	if !a.queries.acquire(ctx, p.OrgID, queryWait) {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, &rateLimited{2 * time.Second, "Too many queries of this organisation are running at once."}
	}
	ctx, cancel := context.WithTimeoutCause(ctx, queryTimeout, errQueryTimeout)
	return ctx, func() { cancel(); a.queries.release(p.OrgID) }, nil
}

var errQueryTimeout = core.Errorf(408, "query_timeout", "The query ran longer than 60 seconds and was stopped.", "Use a shorter time range, or filter by service or level first.")

// explain turns a cancelled context into the reason it was cancelled.
func explain(ctx context.Context, err error) error {
	var e *core.Error
	if err != nil && !errors.As(err, &e) && context.Cause(ctx) == error(errQueryTimeout) {
		return errQueryTimeout
	}
	return err
}

func (a *API) Query(ctx context.Context, p *core.Principal, in QueryInput) (*core.QueryResult, error) {
	if err := need(p, core.ScopeQuery); err != nil {
		return nil, err
	}
	if len(in.Query) > maxQueryLength {
		return nil, invalidField("query", "The query is longer than 32 KB.", "Shorten it.")
	}
	if in.Limit < 0 || in.Limit > maxQueryLimit {
		return nil, invalidField("limit", "limit must be between 1 and 50000.", "Leave it out for 1000 rows.")
	}
	from, to, err := window(in.Start, in.End, a.now())
	if err != nil {
		return nil, err
	}
	ctx, release, err := a.slot(ctx, p)
	if err != nil {
		return nil, err
	}
	defer release()
	res, err := a.engine.Query(ctx, core.QueryRequest{Query: in.Query, Start: from, End: to, Limit: in.Limit, Resolve: a.resolver(p)})
	return res, explain(ctx, err)
}

func (a *API) Tail(ctx context.Context, p *core.Principal, dataset, filter string) (<-chan core.Event, error) {
	ds, err := a.Resolve(ctx, p, dataset)
	if err != nil {
		return nil, err
	}
	if len(filter) > maxQueryLength {
		return nil, invalidField("filter", "The filter is longer than 32 KB.", "Shorten it.")
	}
	return a.engine.Tail(ctx, ds, filter)
}

func (a *API) Patterns(ctx context.Context, p *core.Principal, in PatternsInput) (*core.PatternResult, error) {
	ds, limit, err := a.analysis(ctx, p, in.Dataset, in.Filter, in.Limit)
	if err != nil {
		return nil, err
	}
	from, to, err := window(in.Start, in.End, a.now())
	if err != nil {
		return nil, err
	}
	ctx, release, err := a.slot(ctx, p)
	if err != nil {
		return nil, err
	}
	defer release()
	res, err := a.engine.Patterns(ctx, core.PatternRequest{Dataset: ds, Filter: in.Filter, Start: from, End: to, Limit: limit})
	return res, explain(ctx, err)
}

func (a *API) Compare(ctx context.Context, p *core.Principal, in CompareInput) (*core.CompareResult, error) {
	ds, limit, err := a.analysis(ctx, p, in.Dataset, in.Filter, in.Limit)
	if err != nil {
		return nil, err
	}
	now := a.now()
	req := core.CompareRequest{Dataset: ds, Filter: in.Filter, Limit: limit}
	if req.Start, req.End, err = window(in.Start, in.End, now); err != nil {
		return nil, err
	}
	switch {
	case in.BaselineStart != "" && in.BaselineEnd != "":
		if req.BaselineStart, req.BaselineEnd, err = window(in.BaselineStart, in.BaselineEnd, now); err != nil {
			return nil, err
		}
	case in.BaselineStart != "" || in.BaselineEnd != "":
		return nil, invalidField("range", "The baseline needs both baseline_start and baseline_end.", "Leave both out to compare with the period just before.")
	default:
		req.BaselineEnd = req.Start
		req.BaselineStart = req.Start.Add(-req.End.Sub(req.Start))
	}
	ctx, release, err := a.slot(ctx, p)
	if err != nil {
		return nil, err
	}
	defer release()
	res, err := a.engine.Compare(ctx, req)
	return res, explain(ctx, err)
}

func (a *API) analysis(ctx context.Context, p *core.Principal, dataset, filter string, limit int) (core.DatasetRef, int, error) {
	ds, err := a.Resolve(ctx, p, dataset)
	if err != nil {
		return ds, 0, err
	}
	if len(filter) > maxQueryLength {
		return ds, 0, invalidField("filter", "The filter is longer than 32 KB.", "Shorten it.")
	}
	if limit == 0 {
		limit = 20
	}
	if limit < 1 || limit > 200 {
		return ds, 0, invalidField("limit", "limit must be between 1 and 200.", "Leave it out for 20.")
	}
	return ds, limit, nil
}

func (a *API) Surrounding(ctx context.Context, p *core.Principal, dataset, eventID string, before, after int) ([]core.Event, error) {
	ds, err := a.Resolve(ctx, p, dataset)
	if err != nil {
		return nil, err
	}
	if !opaqueID.MatchString(eventID) {
		return nil, notFound("event")
	}
	if before < 0 || before > 500 || after < 0 || after > 500 {
		return nil, invalidField("range", "before and after must be between 0 and 500.", "Leave them out for 20 each.")
	}
	ctx, release, err := a.slot(ctx, p)
	if err != nil {
		return nil, err
	}
	defer release()
	events, err := a.engine.Surrounding(ctx, ds, eventID, before, after)
	return events, explain(ctx, err)
}

// Trace searches the dataset's whole retention window, because a trace id says nothing about its time.
func (a *API) Trace(ctx context.Context, p *core.Principal, dataset, traceID string) ([]core.Event, error) {
	ds, err := a.Resolve(ctx, p, dataset)
	if err != nil {
		return nil, err
	}
	if !opaqueID.MatchString(traceID) {
		return nil, invalidField("trace_id", "The trace id "+quote(traceID)+" is not valid.", "Use the trace_id value of an event.")
	}
	ctx, release, err := a.slot(ctx, p)
	if err != nil {
		return nil, err
	}
	defer release()
	now := a.now()
	res, err := a.engine.Query(ctx, core.QueryRequest{
		Query: `['` + ds.Name + `'] | where trace_id == "` + traceID + `" | sort by _time asc`,
		Start: now.AddDate(0, 0, -ds.RetentionDays), End: now.Add(time.Hour), Limit: maxTraceEvents,
		Resolve: func(context.Context, string) (core.DatasetRef, error) { return ds, nil },
	})
	if err != nil {
		return nil, explain(ctx, err)
	}
	return eventsFrom(res)
}

// eventsFrom turns the rows of an unprojected query back into events. Columns the event type
// does not know are attributes.
func eventsFrom(res *core.QueryResult) ([]core.Event, error) {
	events := make([]core.Event, 0, len(res.Rows))
	for _, row := range res.Rows {
		fields := make(map[string]any, len(row))
		attrs := map[string]any{}
		for i, col := range res.Columns {
			v := row[i]
			switch col.Name {
			case "_id", "_time", "level", "service", "message", "trace_id", "span_id":
				if v != nil {
					fields[col.Name] = v
				}
			case "attrs", "_attrs":
				if m, ok := v.(map[string]any); ok {
					for k, e := range m {
						attrs[k] = e
					}
				}
			default:
				if v != nil {
					attrs[col.Name] = v
				}
			}
		}
		if len(attrs) > 0 {
			fields["attrs"] = attrs
		}
		b, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		var e core.Event
		if err := json.Unmarshal(b, &e); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, nil
}
