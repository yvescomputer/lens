package identity

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
)

const maxTokens = 200 // per org

var datasetPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// checkOrgHeader refuses a token that is asked to act for another org than its own, instead of
// quietly answering with the wrong org's data.
func checkOrgHeader(r *http.Request, orgID string) error {
	if want := r.Header.Get("X-Lens-Org"); want != "" && want != orgID {
		return core.Errorf(403, "forbidden", "This token belongs to a different org.", "Leave out X-Lens-Org. A token always acts for the org it was made in.")
	}
	return nil
}

func (s *Service) authAPIToken(r *http.Request, token string) (*core.Principal, error) {
	ctx, now := r.Context(), s.nowMS()
	p := &core.Principal{Kind: "token"}
	var scopes, datasets string
	var used sql.NullInt64
	// The join on members is what ties a token to its creator's current role.
	err := s.db.QueryRowContext(ctx, `SELECT t.id, t.name, t.org_id, t.user_id, t.scopes, t.datasets, t.last_used_at, m.role
		FROM api_tokens t JOIN members m ON m.org_id=t.org_id AND m.user_id=t.user_id
		WHERE t.hash=? AND (t.expires_at IS NULL OR t.expires_at>?)`, hashSecret(token), now).
		Scan(&p.ID, &p.Name, &p.OrgID, &p.UserID, &scopes, &datasets, &used, &p.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errUnauthorized("This API token does not exist, was revoked or has expired.")
	}
	if err != nil {
		return nil, err
	}
	if err := checkOrgHeader(r, p.OrgID); err != nil {
		return nil, err
	}
	p.Scopes, p.Datasets = intersect(strings.Fields(scopes), roleScopes(p.Role)), strings.Fields(datasets)
	if now-used.Int64 >= touchEvery.Milliseconds() {
		if _, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at=? WHERE id=?`, now, p.ID); err != nil {
			return nil, err
		}
	}
	return p, nil
}

type creatorJSON struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

type tokenJSON struct {
	Token    string      `json:"token,omitempty"`
	ID       string      `json:"id"`
	Name     string      `json:"name"`
	Prefix   string      `json:"prefix"`
	Scopes   []string    `json:"scopes"`
	Datasets []string    `json:"datasets"`
	Created  time.Time   `json:"created_at"`
	LastUsed *time.Time  `json:"last_used_at"`
	Expires  *time.Time  `json:"expires_at"`
	Creator  creatorJSON `json:"created_by"`
}

// listTokens shows members their own tokens and managers all of them.
func (s *Service) listTokens(w http.ResponseWriter, r *http.Request, a *actor) error {
	items, err := collect(r.Context(), s.db, func(rows *sql.Rows, t *tokenJSON) error {
		var scopes, datasets string
		var created int64
		var used, expires sql.NullInt64
		err := rows.Scan(&t.ID, &t.Name, &t.Prefix, &scopes, &datasets, &created, &used, &expires, &t.Creator.ID, &t.Creator.Name, &t.Creator.Email)
		t.Scopes, t.Datasets = strings.Fields(scopes), strings.Fields(datasets)
		t.Created, t.LastUsed, t.Expires = fromMS(created), fromNullMS(used), fromNullMS(expires)
		return err
	}, `SELECT t.id, t.name, t.prefix, t.scopes, t.datasets, t.created_at, t.last_used_at, t.expires_at, u.id, u.name, u.email
		FROM api_tokens t JOIN users u ON u.id=t.user_id WHERE t.org_id=? AND (? OR t.user_id=?) ORDER BY t.created_at DESC, t.id DESC`, a.OrgID, a.manages(), a.UserID)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"items": items})
	return nil
}

func (s *Service) createToken(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct {
		Name     string
		Scopes   []string
		Datasets []string
		Days     *int `json:"expires_in_days"`
	}
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	name, err := cleanName(in.Name, "token name")
	if err != nil {
		return err
	}
	scopes, err := pickScopes(in.Scopes, a.Scopes)
	if err != nil {
		return err
	}
	slices.Sort(in.Datasets)
	in.Datasets = slices.Compact(in.Datasets)
	if len(in.Datasets) > 100 {
		return core.Errorf(400, "invalid_datasets", "A token can be limited to at most 100 datasets.", "Leave out datasets to allow all.")
	}
	for _, d := range in.Datasets {
		if !datasetPattern.MatchString(d) {
			return core.Errorf(400, "invalid_datasets", fmt.Sprintf("%q is not a dataset name.", cut(d, 80)), "Names use a-z, 0-9, _ and -, for example web-prod.")
		}
	}
	now := s.cfg.Now()
	t := tokenJSON{Token: newSecret(prefixAPIToken), ID: core.NewIDAt("tok", now), Name: name, Scopes: scopes, Datasets: append([]string{}, in.Datasets...),
		Created: fromMS(now.UnixMilli()), Creator: creatorJSON{a.UserID, a.user.name, a.user.email}}
	t.Prefix = t.Token[:len(prefixAPIToken)+6]
	var expires sql.NullInt64
	if in.Days != nil {
		if *in.Days < 1 || *in.Days > 3650 {
			return core.Errorf(400, "invalid_expiry", "expires_in_days must be from 1 to 3650.", "Leave it out for a token that does not expire.")
		}
		expires = sql.NullInt64{Int64: now.AddDate(0, 0, *in.Days).UnixMilli(), Valid: true}
		t.Expires = fromNullMS(expires)
	}
	ctx := r.Context()
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM api_tokens WHERE org_id=?`, a.OrgID).Scan(&n); err != nil {
			return err
		}
		if n >= maxTokens {
			return core.Errorf(409, "too_many_tokens", fmt.Sprintf("This org already has %d tokens.", n), "Delete tokens that are no longer used.")
		}
		_, err := tx.Exec(`INSERT INTO api_tokens(id, hash, org_id, user_id, name, prefix, scopes, datasets, created_at, expires_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			t.ID, hashSecret(t.Token), a.OrgID, a.UserID, name, t.Prefix, strings.Join(scopes, " "), strings.Join(t.Datasets, " "), now.UnixMilli(), expires)
		return err
	}); err != nil {
		return err
	}
	s.Audit(ctx, a.Principal, r, "token.created", t.ID, map[string]any{"name": name, "prefix": t.Prefix, "scopes": scopes, "datasets": t.Datasets})
	s.mailTo(ctx, mailLifetime, core.Mail{
		To: a.user.email, Subject: "New Lens API token", Heading: "An API token was created",
		Body: []string{
			"Name: " + name + " (starts with " + t.Prefix + ")",
			"Scopes: " + strings.Join(scopes, ", "),
			"Time: " + now.UTC().Format("2 January 2006, 15:04 UTC"),
			"If this was not you, delete the token and change your password.",
		},
		Button: "Review tokens", URL: s.cfg.Origin + "/settings/tokens",
	})
	httpx.JSON(w, 201, t)
	return nil
}

// pickScopes validates requested scopes and keeps them in a fixed order.
func pickScopes(want, allowed []string) ([]string, error) {
	const names = "Use one or more of ingest, query and manage."
	for _, w := range want {
		if !slices.Contains(roleScopes(core.RoleOwner), w) {
			return nil, core.Errorf(400, "invalid_scope", fmt.Sprintf("%q is not a scope.", cut(w, 80)), names)
		}
		if !slices.Contains(allowed, w) {
			return nil, core.Errorf(403, "forbidden", "You cannot give out the scope "+w+", because it was not requested or your role does not have it.", "Leave it out, or ask an owner or admin.")
		}
	}
	if len(want) == 0 {
		return nil, core.Errorf(400, "invalid_scope", "At least one scope is needed.", names)
	}
	return intersect(roleScopes(core.RoleOwner), want), nil
}

func (s *Service) deleteToken(w http.ResponseWriter, r *http.Request, a *actor) error {
	ctx, id := r.Context(), r.PathValue("id")
	var name string
	err := s.db.QueryRowContext(ctx, `DELETE FROM api_tokens WHERE id=? AND org_id=? AND (? OR user_id=?) RETURNING name`, id, a.OrgID, a.manages(), a.UserID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return core.Errorf(404, "not_found", "There is no such token.", "List them with GET /v1/tokens.")
	}
	if err != nil {
		return err
	}
	s.Audit(ctx, a.Principal, r, "token.deleted", id, map[string]any{"name": name})
	w.WriteHeader(http.StatusNoContent)
	return nil
}
