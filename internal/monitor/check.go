package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/lql"
)

const checkTimeout = 30 * time.Second

// evaluate runs the query over the monitor's window. value is nil when the query returned no number,
// for example an average over zero events.
func (s *Service) evaluate(ctx context.Context, m *Monitor) (value *float64, warnings []string, err error) {
	window, err := ParseDuration(m.Window)
	if err != nil {
		return nil, nil, err
	}
	aggregated, err := lql.HasAggregation(m.Query)
	if err != nil {
		return nil, nil, err
	}
	query := m.Query
	if !aggregated {
		query += "\n| count" // the exact row count, without the row limit
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	now := s.now()
	res, err := s.engine.Query(ctx, core.QueryRequest{Query: query, Start: now.Add(-window), End: now, Limit: 50_000, Resolve: s.resolver(m.OrgID)})
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, nil, core.Errorf(408, "query_timeout", "The query ran longer than 30 seconds.", "Use a shorter window or a narrower filter.")
		}
		return nil, nil, err
	}
	if len(res.Rows) == 0 {
		return new(float64), res.Warnings, nil // groups that match nothing count as zero
	}
	for _, cell := range res.Rows[len(res.Rows)-1] {
		if f, ok := number(cell); ok {
			return &f, res.Warnings, nil
		}
	}
	return nil, res.Warnings, nil
}

func number(v any) (float64, bool) {
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case float32:
		f = float64(x)
	case int:
		f = float64(x)
	case int32:
		f = float64(x)
	case int64:
		f = float64(x)
	case uint64:
		f = float64(x)
	case json.Number:
		var err error
		if f, err = x.Float64(); err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return f, !math.IsNaN(f) && !math.IsInf(f, 0)
}

func breached(value float64, op string, threshold float64) bool {
	switch op {
	case ">":
		return value > threshold
	case ">=":
		return value >= threshold
	case "<":
		return value < threshold
	case "<=":
		return value <= threshold
	}
	return value == threshold
}

// result turns a check into a state. Internal errors are logged by the caller and not shown.
func (m *Monitor) result(value *float64, err error) (state, message string) {
	if err != nil {
		var e *core.Error
		if errors.As(err, &e) {
			return StateError, e.Message
		}
		return StateError, "The check failed on our side."
	}
	if value != nil && breached(*value, m.Op, m.Threshold) {
		return StateFiring, ""
	}
	return StateOK, ""
}

const (
	kindNone      = ""
	kindFiring    = "firing"
	kindRepeat    = "still_firing"
	kindRecovered = "recovered"
	kindTest      = "test"
)

const (
	repeatAfter = 24 * time.Hour
	// A monitor that flaps around its threshold opens at most one alert in this time.
	quietPeriod = 10 * time.Minute
)

// next decides what to tell people. alerting means the last thing they heard is that it fires.
// A failed check changes neither: it says nothing about the logs.
func next(state string, alerting, repeat bool, lastNotified, now time.Time) (kind string, stillAlerting bool) {
	switch {
	case state == StateFiring && !alerting && now.Sub(lastNotified) >= quietPeriod:
		return kindFiring, true
	case state == StateFiring && alerting && repeat && now.Sub(lastNotified) >= repeatAfter:
		return kindRepeat, true
	case state == StateOK && alerting:
		return kindRecovered, false
	}
	return kindNone, alerting
}

func formatValue(v *float64) string {
	if v == nil {
		return "no value"
	}
	if *v == math.Trunc(*v) && math.Abs(*v) < 1e15 {
		return fmt.Sprintf("%.0f", *v)
	}
	return fmt.Sprintf("%.4g", *v)
}
