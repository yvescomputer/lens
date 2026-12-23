package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

const eraseAgain = 10 * time.Minute

// processDeletions erases the data of deleted orgs. The list is in the database, so a crash or
// a failing callback only delays it. Every org is erased twice, at once and after eraseAgain:
// a request that was running when the org was deleted may have written something in between.
func (s *Service) processDeletions(ctx context.Context) error {
	if s.cfg.OnOrgDeleted == nil {
		return nil
	}
	orgs, err := s.strings(ctx, `SELECT org_id FROM org_deletions ORDER BY created_at`)
	if err != nil {
		return err
	}
	var errs []error
	for _, org := range orgs {
		err := s.cfg.OnOrgDeleted(ctx, org)
		if err == nil {
			err = s.cfg.Keys.Destroy(ctx, org)
		}
		if err == nil {
			_, err = s.db.ExecContext(ctx, `DELETE FROM org_deletions WHERE org_id=? AND created_at<=?`, org, s.nowMS()-eraseAgain.Milliseconds())
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("org %s: %w", org, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) cleanupLoop(ctx context.Context) {
	tick := time.NewTicker(10 * time.Minute)
	defer tick.Stop()
	for {
		if err := s.cleanup(ctx); err != nil && ctx.Err() == nil {
			slog.Error("identity cleanup", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Service) cleanup(ctx context.Context) error {
	s.limits.sweep()
	now := s.cfg.Now()
	at := func(ago time.Duration) int64 { return now.Add(-ago).UnixMilli() }
	errs := []error{s.processDeletions(ctx), s.trimAudit(ctx), s.cleanSetups(ctx)}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`DELETE FROM signups WHERE expires_at<=?`, []any{at(0)}},
		{`DELETE FROM login_challenges WHERE expires_at<=?`, []any{at(0)}},
		{`DELETE FROM password_resets WHERE expires_at<=?`, []any{at(0)}},
		{`DELETE FROM invites WHERE expires_at<=?`, []any{at(0)}},
		{`DELETE FROM device_codes WHERE expires_at<=?`, []any{at(0)}},
		{`DELETE FROM oauth_requests WHERE expires_at<=?`, []any{at(0)}},
		{`DELETE FROM sessions WHERE last_seen_at<=? OR created_at<=?`, []any{at(sessionIdle), at(sessionAbsolute)}},
		{`DELETE FROM devices WHERE last_seen_at<=?`, []any{at(deviceLifetime)}},
		{`DELETE FROM api_tokens WHERE expires_at<=?`, []any{at(30 * 24 * time.Hour)}}, // expired ones stay visible for a month
		{`DELETE FROM oauth_tokens WHERE expires_at<=?`, []any{at(0)}},
		{`DELETE FROM oauth_grants WHERE expires_at<=? OR (code_expires_at<=? AND NOT EXISTS (SELECT 1 FROM oauth_tokens t WHERE t.grant_id=oauth_grants.id))`, []any{at(0), at(0)}},
		{`DELETE FROM oauth_clients WHERE created_at<=? AND NOT EXISTS (SELECT 1 FROM oauth_grants g WHERE g.client_id=oauth_clients.id)`, []any{at(90 * 24 * time.Hour)}},
		{`DELETE FROM audit WHERE time<=?`, []any{at(auditRetention)}},
	} {
		if _, err := s.db.ExecContext(ctx, q.sql, q.args...); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
