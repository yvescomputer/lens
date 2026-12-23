package identity

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
)

const (
	inviteLifetime = 7 * 24 * time.Hour
	maxInvites     = 100 // open ones per org
)

func (s *Service) patchOrg(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct{ Name string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	name, err := cleanName(in.Name, "org name")
	if err != nil {
		return err
	}
	ctx, id := r.Context(), r.PathValue("id")
	role, err := roleIn(ctx, s.db, id, a.UserID)
	if err != nil {
		return err
	}
	if role != core.RoleOwner && role != core.RoleAdmin {
		return errRole("rename this org")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE orgs SET name=? WHERE id=?`, name, id); err != nil {
		return err
	}
	s.audit(ctx, []string{id}, a.Name, a.Kind, s.ClientIP(r), "org.renamed", id, map[string]any{"name": name})
	httpx.JSON(w, 200, orgJSON{id, name, role})
	return nil
}

// roleIn returns "" for people who are not members.
func roleIn(ctx context.Context, db querier, orgID, userID string) (string, error) {
	var role string
	err := db.QueryRowContext(ctx, `SELECT role FROM members WHERE org_id=? AND user_id=?`, orgID, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return role, err
}

func (s *Service) listMembers(w http.ResponseWriter, r *http.Request, a *actor) error {
	type item struct {
		UserID    string `json:"user_id"`
		Email     string `json:"email"`
		Name      string `json:"name"`
		Role      string `json:"role"`
		TwoFactor bool   `json:"two_factor"`
	}
	items, err := collect(r.Context(), s.db, func(rows *sql.Rows, i *item) error {
		return rows.Scan(&i.UserID, &i.Email, &i.Name, &i.Role, &i.TwoFactor)
	}, `SELECT u.id, u.email, u.name, m.role, u.totp_secret IS NOT NULL FROM members m JOIN users u ON u.id=m.user_id WHERE m.org_id=? ORDER BY m.created_at, u.id`, a.OrgID)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"items": items})
	return nil
}

var (
	errNoMember  = core.Errorf(404, "not_found", "There is no such member in this org.", "List them with GET /v1/members.")
	errLastOwner = core.Errorf(409, "last_owner", "An org needs at least one owner.", "Make someone else an owner first.")
	errOwners    = core.Errorf(403, "forbidden", "Only owners may manage owners.", "Ask an owner of this org.")
)

func validRole(role string) error {
	if roleScopes(role) == nil {
		return core.Errorf(400, "invalid_role", "role must be owner, admin or member.", "")
	}
	return nil
}

// checkManage reads both roles inside the transaction, so a demotion that happens at the same
// time counts. It returns the target's role.
func checkManage(ctx context.Context, tx *sql.Tx, orgID, actorID, targetID string, removes bool) (string, error) {
	actorRole, err := roleIn(ctx, tx, orgID, actorID)
	if err != nil {
		return "", err
	}
	role, err := roleIn(ctx, tx, orgID, targetID)
	switch {
	case err != nil:
		return "", err
	case actorRole != core.RoleOwner && actorRole != core.RoleAdmin && actorID != targetID:
		return "", errRole("manage members")
	case role == "":
		return "", errNoMember
	case role == core.RoleOwner && actorRole != core.RoleOwner:
		return "", errOwners
	case role == core.RoleOwner && removes:
		var others int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM members WHERE org_id=? AND role='owner' AND user_id<>?`, orgID, targetID).Scan(&others); err != nil {
			return "", err
		}
		if others == 0 {
			return "", errLastOwner
		}
	}
	return role, nil
}

func (s *Service) patchMember(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct{ Role string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	if err := validRole(in.Role); err != nil {
		return err
	}
	ctx, target := r.Context(), r.PathValue("user_id")
	var old string
	if err := s.db.Tx(ctx, func(tx *sql.Tx) (err error) {
		actorRole, err := roleIn(ctx, tx, a.OrgID, a.UserID)
		if err != nil {
			return err
		}
		if actorRole != core.RoleOwner && actorRole != core.RoleAdmin {
			return errRole("manage members")
		}
		if in.Role == core.RoleOwner && actorRole != core.RoleOwner {
			return errOwners
		}
		if old, err = checkManage(ctx, tx, a.OrgID, a.UserID, target, in.Role != core.RoleOwner); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE members SET role=? WHERE org_id=? AND user_id=?`, in.Role, a.OrgID, target)
		return err
	}); err != nil {
		return err
	}
	u, err := findUser(ctx, s.db, `u.id=?`, target)
	if err != nil {
		return err
	}
	if u == nil {
		return errNoMember
	}
	s.Audit(ctx, a.Principal, r, "member.role_changed", u.email, map[string]any{"from": old, "to": in.Role})
	httpx.JSON(w, 200, map[string]any{"user_id": u.id, "email": u.email, "name": u.name, "role": in.Role, "two_factor": u.twoFactor()})
	return nil
}

// deleteMember also lets people leave. Their tokens, connected apps and open invites for this
// org go with them.
func (s *Service) deleteMember(w http.ResponseWriter, r *http.Request, a *actor) error {
	ctx, target := r.Context(), r.PathValue("user_id")
	u, err := findUser(ctx, s.db, `u.id=? AND EXISTS (SELECT 1 FROM members WHERE org_id=? AND user_id=u.id)`, target, a.OrgID)
	if err != nil {
		return err
	}
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := checkManage(ctx, tx, a.OrgID, a.UserID, target, true); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM members WHERE org_id=? AND user_id=?`, a.OrgID, target); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM invites WHERE org_id=? AND invited_by=?`, a.OrgID, target); err != nil {
			return err
		}
		return s.ensureOrg(ctx, tx, target)
	}); err != nil {
		return err
	}
	if u != nil {
		s.Audit(ctx, a.Principal, r, "member.removed", u.email, nil)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type inviteJSON struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	InvitedBy string    `json:"invited_by"`
	Created   time.Time `json:"created_at"`
	Expires   time.Time `json:"expires_at"`
}

func (s *Service) listInvites(w http.ResponseWriter, r *http.Request, a *actor) error {
	if !a.manages() {
		return errRole("see invites")
	}
	items, err := collect(r.Context(), s.db, func(rows *sql.Rows, i *inviteJSON) error {
		var created, expires int64
		err := rows.Scan(&i.ID, &i.Email, &i.Role, &i.InvitedBy, &created, &expires)
		i.Created, i.Expires = fromMS(created), fromMS(expires)
		return err
	}, `SELECT i.id, i.email, i.role, u.email, i.created_at, i.expires_at FROM invites i JOIN users u ON u.id=i.invited_by
		WHERE i.org_id=? AND i.expires_at>? ORDER BY i.created_at DESC, i.id DESC`, a.OrgID, s.nowMS())
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"items": items})
	return nil
}

func (s *Service) createInvite(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct{ Email, Role string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	if in.Role == "" {
		in.Role = core.RoleMember
	}
	if err := validRole(in.Role); err != nil {
		return err
	}
	if !a.manages() {
		return errRole("invite people")
	}
	if in.Role == core.RoleOwner && a.Role != core.RoleOwner {
		return errOwners
	}
	email, err := normalEmail(in.Email)
	if err != nil {
		return err
	}
	if _, err := s.limits.take(limitKey{"invite:" + a.UserID, policy{free: 20, base: 30 * time.Second, max: time.Hour, forget: 12 * time.Hour}}); err != nil {
		return err
	}
	ctx, now := r.Context(), s.nowMS()
	token := newSecret(prefixInvite)
	inv := inviteJSON{core.NewIDAt("inv", s.cfg.Now()), email, in.Role, a.user.email, fromMS(now), fromMS(now + inviteLifetime.Milliseconds())}
	var org string
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var member bool
		var open int
		if err := tx.QueryRow(`SELECT o.name, EXISTS (SELECT 1 FROM members m JOIN users u ON u.id=m.user_id WHERE m.org_id=o.id AND u.email=?),
			(SELECT count(*) FROM invites WHERE org_id=o.id AND expires_at>?) FROM orgs o WHERE o.id=?`, email, now, a.OrgID).Scan(&org, &member, &open); err != nil {
			return err
		}
		if member {
			return core.Errorf(409, "already_member", "This person is already in the org.", "Change their role with PATCH /v1/members/{user_id}.")
		}
		if open >= maxInvites {
			return core.Errorf(409, "too_many_invites", "There are too many open invites.", "Delete some, or wait until they are accepted.")
		}
		// A new invite replaces an older one to the same address, and its link stops working.
		if _, err := tx.Exec(`DELETE FROM invites WHERE org_id=? AND email=?`, a.OrgID, email); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO invites(id, org_id, email, role, hash, invited_by, created_at, expires_at) VALUES(?,?,?,?,?,?,?,?)`,
			inv.ID, a.OrgID, email, in.Role, hashSecret(token), a.UserID, now, inv.Expires.UnixMilli())
		return err
	}); err != nil {
		return err
	}
	if err := s.queueMail(ctx, core.Mail{
		To: email, Subject: "You are invited to " + org + " on Lens", Heading: "Join " + org,
		Body: []string{
			a.user.email + " invited you to the org " + org + " on Lens, a log platform. Your role would be: " + in.Role + ".",
			"Sign in or sign up with this email address to accept. The invite is valid for 7 days.",
		},
		Button: "Accept invite", URL: s.cfg.Origin + "/invite?" + url.Values{"token": {token}}.Encode(),
		Footer: "If you do not know the sender, ignore this mail.",
	}, mailLifetime); err != nil {
		return err
	}
	s.Audit(ctx, a.Principal, r, "invite.created", email, map[string]any{"role": in.Role})
	httpx.JSON(w, 201, inv)
	return nil
}

func (s *Service) deleteInvite(w http.ResponseWriter, r *http.Request, a *actor) error {
	if !a.manages() {
		return errRole("delete invites")
	}
	ctx := r.Context()
	var email string
	err := s.db.QueryRowContext(ctx, `DELETE FROM invites WHERE id=? AND org_id=? AND (role<>'owner' OR ?='owner') RETURNING email`, r.PathValue("id"), a.OrgID, a.Role).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return core.Errorf(404, "not_found", "There is no such invite that you may delete.", "List them with GET /v1/invites.")
	}
	if err != nil {
		return err
	}
	s.Audit(ctx, a.Principal, r, "invite.deleted", email, nil)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Service) acceptInvite(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct{ Token string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	var org orgJSON
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var email string
		var inviterRole sql.NullString
		err := tx.QueryRow(`SELECT i.email, i.role, o.id, o.name, m.role FROM invites i JOIN orgs o ON o.id=i.org_id
			LEFT JOIN members m ON m.org_id=i.org_id AND m.user_id=i.invited_by WHERE i.hash=? AND i.expires_at>?`, hashSecret(in.Token), s.nowMS()).
			Scan(&email, &org.Role, &org.ID, &org.Name, &inviterRole)
		// An invite is worth only what its sender may still do.
		allowed := inviterRole.String == core.RoleOwner || (inviterRole.String == core.RoleAdmin && org.Role != core.RoleOwner)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !allowed) {
			return core.Errorf(400, "invalid_token", "This invite was used already, was withdrawn or has expired.", "Ask for a new one.")
		}
		if err != nil {
			return err
		}
		if email != a.user.email {
			return core.Errorf(403, "wrong_account", "This invite is for a different email address.", "Sign in with the address that received the mail.")
		}
		if _, err := tx.Exec(`DELETE FROM invites WHERE hash=?`, hashSecret(in.Token)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO members(org_id, user_id, role, created_at) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, org.ID, a.UserID, org.Role, s.nowMS()); err != nil {
			return err
		}
		org.Role, err = roleIn(ctx, tx, org.ID, a.UserID)
		return err
	}); err != nil {
		return err
	}
	s.audit(ctx, []string{org.ID}, a.Name, a.Kind, s.ClientIP(r), "invite.accepted", a.user.email, map[string]any{"role": org.Role})
	httpx.JSON(w, 200, map[string]any{"org": org})
	return nil
}
