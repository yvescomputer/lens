package identity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
)

const (
	auditRetention = 365 * 24 * time.Hour
	maxAudit       = 100_000 // per org
)

// trimAudit keeps the newest records of orgs that have too many, so that nobody can fill the
// disk by repeating an action.
func (s *Service) trimAudit(ctx context.Context) error {
	orgs, err := s.strings(ctx, `SELECT org_id FROM audit GROUP BY org_id HAVING count(*)>?`, maxAudit)
	for _, org := range orgs {
		_, e := s.db.ExecContext(ctx, `DELETE FROM audit WHERE org_id=? AND id<=(SELECT id FROM audit WHERE org_id=? ORDER BY id DESC LIMIT 1 OFFSET ?)`, org, org, maxAudit)
		err = errors.Join(err, e)
	}
	return err
}

// Audit records an action in the principal's org. It never fails the request it belongs to:
// the action already happened, so a write error is logged instead.
func (s *Service) Audit(ctx context.Context, p *core.Principal, r *http.Request, action, target string, meta map[string]any) {
	if p == nil {
		return
	}
	ip := ""
	if r != nil {
		ip = s.ClientIP(r)
	}
	s.audit(ctx, []string{p.OrgID}, p.Name, p.Kind, ip, action, target, meta)
}

// auditUser records something about a person, such as a sign-in, in every org they belong to.
func (s *Service) auditUser(ctx context.Context, u *user, ip, action, target string, meta map[string]any) {
	orgs, err := s.strings(ctx, `SELECT org_id FROM members WHERE user_id=?`, u.id)
	if err != nil {
		slog.ErrorContext(ctx, "audit", "action", action, "error", err)
	}
	s.audit(ctx, orgs, u.email, "session", ip, action, target, meta)
}

func (s *Service) audit(ctx context.Context, orgs []string, actor, kind, ip, action, target string, meta map[string]any) {
	// A client that hangs up must not be able to suppress the record.
	ctx = context.WithoutCancel(ctx)
	if meta == nil {
		meta = map[string]any{}
	}
	b, err := json.Marshal(meta)
	for _, org := range orgs {
		if err == nil {
			_, err = s.db.ExecContext(ctx, `INSERT INTO audit(id, org_id, time, actor, actor_kind, action, target, ip, meta) VALUES(?,?,?,?,?,?,?,?,?)`,
				core.NewIDAt("aud", s.cfg.Now()), org, s.nowMS(), actor, kind, action, target, ip, string(b))
		}
	}
	if err != nil {
		slog.ErrorContext(ctx, "audit", "action", action, "error", err)
	}
}

func (s *Service) listAudit(w http.ResponseWriter, r *http.Request, a *actor) error {
	if !a.manages() {
		return errRole("read the audit log")
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 500 {
			return core.Errorf(400, "invalid_limit", "limit must be a number from 1 to 500.", "Leave it out for 50.")
		}
		limit = n
	}
	type item struct {
		ID     string          `json:"id"`
		Time   time.Time       `json:"time"`
		Actor  string          `json:"actor"`
		Kind   string          `json:"actor_kind"`
		Action string          `json:"action"`
		Target string          `json:"target"`
		IP     string          `json:"ip"`
		Meta   json.RawMessage `json:"meta"`
	}
	// before is the id of the last item seen, or a time.
	before, column := any(r.URL.Query().Get("before")), "id"
	if t, err := time.Parse(time.RFC3339, r.URL.Query().Get("before")); err == nil {
		before, column = t.UnixMilli(), "time"
	}
	items, err := collect(r.Context(), s.db, func(rows *sql.Rows, i *item) error {
		var t int64
		var meta string
		err := rows.Scan(&i.ID, &t, &i.Actor, &i.Kind, &i.Action, &i.Target, &i.IP, &meta)
		i.Time, i.Meta = fromMS(t), json.RawMessage(meta)
		return err
	}, `SELECT id, time, actor, actor_kind, action, target, ip, meta FROM audit
		WHERE org_id=? AND (?='' OR `+column+`<?) ORDER BY id DESC LIMIT ?`, a.OrgID, before, before, limit)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"items": items})
	return nil
}

func errRole(what string) error {
	return core.Errorf(403, "forbidden", "Your role may not "+what+".", "Ask an owner or admin of this org.")
}
