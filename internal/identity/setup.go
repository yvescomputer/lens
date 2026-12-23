package identity

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/yvescomputer/lens/internal/core"
	"github.com/yvescomputer/lens/internal/httpx"
)

// A setup lets the person's own agent connect a project to Lens. The person starts it in the web
// app and gives the agent a link. The link shows instructions, which changes nothing, so link
// previews do no harm. Its code can be claimed once, for a token that sends logs and a short-lived
// one for the agent. What the agent reports is shown to the person as text and never trusted.
const (
	setupLife      = 30 * time.Minute // until the code must be claimed
	setupAgentLife = 2 * time.Hour    // of the agent's token
	setupKeep      = 7 * 24 * time.Hour
	maxOpenSetups  = 3 // of one person, not claimed yet
	maxSetupSteps  = 40
	maxSetupNote   = 200 // characters
	maxQuestions   = 5
)

var setupSteps = []string{"look", "install", "event", "watch", "done"}

//go:embed setup.md
var setupGuide string

//go:embed setup_watch.md
var setupWatch string

type setupQuestion struct {
	Ask   string `json:"ask"`
	Query string `json:"query"`
}

type setupStep struct {
	Step string    `json:"step"`
	Note string    `json:"note"`
	Time time.Time `json:"time"`
}

type setupJSON struct {
	ID        string          `json:"id"`
	URL       string          `json:"url,omitempty"`    // only in the answer that creates it
	Prompt    string          `json:"prompt,omitempty"` // only in the answer that creates it
	Manage    bool            `json:"manage"`           // the agent may create monitors and dashboards
	Created   time.Time       `json:"created_at"`
	Expires   time.Time       `json:"expires_at"` // of the link
	Claimed   *time.Time      `json:"claimed_at"`
	Agent     string          `json:"agent"`
	App       string          `json:"app"` // also the dataset
	SameNet   bool            `json:"same_network"`
	Steps     []setupStep     `json:"steps"`
	Questions []setupQuestion `json:"questions"`
}

func (s *Service) startSetup(w http.ResponseWriter, r *http.Request, a *actor) error {
	var in struct{ Manage bool }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	if in.Manage && !slices.Contains(a.Scopes, core.ScopeManage) {
		return core.Errorf(403, "forbidden", "Your role cannot create monitors and dashboards, so your agent cannot either.", "Leave out manage.")
	}
	now := s.cfg.Now()
	code := newSecret(prefixSetup)
	out := setupJSON{ID: core.NewIDAt("set", now), URL: s.cfg.Origin + "/setup/" + code, Manage: in.Manage, Created: fromMS(now.UnixMilli()), Expires: fromMS(now.Add(setupLife).UnixMilli()),
		Steps: []setupStep{}, Questions: []setupQuestion{}}
	out.Prompt = "Set up Lens in this project. Read " + out.URL + " and follow it."
	if err := s.db.Tx(r.Context(), func(tx *sql.Tx) error {
		// A second tab must not end the link that was just copied in the first one, but few may be open.
		if _, err := tx.Exec(`DELETE FROM setups WHERE user_id=? AND claimed_at IS NULL AND id NOT IN (SELECT id FROM setups WHERE user_id=? AND claimed_at IS NULL ORDER BY created_at DESC, id DESC LIMIT ?)`, a.UserID, a.UserID, maxOpenSetups-1); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO setups(id, hash, org_id, user_id, manage, created_at, expires_at) VALUES(?,?,?,?,?,?,?)`,
			out.ID, hashSecret(code), a.OrgID, a.UserID, in.Manage, now.UnixMilli(), out.Expires.UnixMilli())
		return err
	}); err != nil {
		return err
	}
	s.Audit(r.Context(), a.Principal, r, "setup.create", out.ID, map[string]any{"manage": in.Manage})
	httpx.JSON(w, 201, out)
	return nil
}

// listSetups returns the person's latest setups, so that the page survives a reload.
func (s *Service) listSetups(w http.ResponseWriter, r *http.Request, a *actor) error {
	here := network(s.ClientIP(r))
	items, err := collect(r.Context(), s.db, func(rows *sql.Rows, v *setupJSON) error {
		var created, expires int64
		var claimed sql.NullInt64
		var ip, steps, questions string
		if err := rows.Scan(&v.ID, &v.Manage, &created, &expires, &claimed, &v.Agent, &v.App, &ip, &steps, &questions); err != nil {
			return err
		}
		v.Created, v.Expires, v.Claimed, v.SameNet = fromMS(created), fromMS(expires), fromNullMS(claimed), ip != "" && network(ip) == here
		return errors.Join(json.Unmarshal([]byte(steps), &v.Steps), json.Unmarshal([]byte(questions), &v.Questions))
	}, `SELECT id, manage, created_at, expires_at, claimed_at, agent, app, ip, steps, questions FROM setups WHERE org_id=? AND user_id=? ORDER BY created_at DESC, id DESC LIMIT 5`, a.OrgID, a.UserID)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"items": items})
	return nil
}

// deleteSetup ends a setup and takes both tokens back.
func (s *Service) deleteSetup(w http.ResponseWriter, r *http.Request, a *actor) error {
	id := r.PathValue("id")
	if err := s.db.Tx(r.Context(), func(tx *sql.Tx) error {
		var ingest, agent string
		err := tx.QueryRow(`DELETE FROM setups WHERE id=? AND org_id=? AND user_id=? RETURNING ingest_token, agent_token`, id, a.OrgID, a.UserID).Scan(&ingest, &agent)
		if errors.Is(err, sql.ErrNoRows) {
			return core.Errorf(404, "not_found", "There is no such setup.", "List them with GET /v1/setups.")
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(`DELETE FROM api_tokens WHERE org_id=? AND id IN (?,?)`, a.OrgID, ingest, agent)
		return err
	}); err != nil {
		return err
	}
	s.Audit(r.Context(), a.Principal, r, "setup.delete", id, nil)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

const setupGone = "# This link does not work any more\n\nIt was used already, or it is older than 30 minutes. Stop here and ask the person you work with for a new one. They get it at %s/app/connect.\n"

func (s *Service) showSetup(w http.ResponseWriter, r *http.Request) error {
	const markdown = "text/markdown; charset=utf-8"
	code := r.PathValue("code")
	var manage bool
	var expires int64
	err := s.db.QueryRowContext(r.Context(), `SELECT manage, expires_at FROM setups WHERE hash=? AND claimed_at IS NULL AND expires_at>?`, hashSecret(code), s.nowMS()).Scan(&manage, &expires)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	w.Header().Set("X-Robots-Tag", "noindex")
	if err != nil {
		httpx.Send(w, 404, markdown, fmt.Appendf(nil, setupGone, s.cfg.Origin))
		return nil
	}
	fill := map[string]string{
		"AGENT_TOKEN": "reads logs and changes nothing.", "WATCH": "", "WATCH_STEP": "", "MCP": "5", "DONE": "6", "URL_VAR": "",
		"ORIGIN": s.cfg.Origin, "CODE": code, "EXPIRES": fromMS(expires).Format("15:04 UTC"),
	}
	if manage {
		fill["AGENT_TOKEN"], fill["WATCH"], fill["WATCH_STEP"] = "reads logs and creates monitors and dashboards.", setupWatch, "`watch` "
		fill["MCP"], fill["DONE"] = "6", "7"
	}
	if s.cfg.Origin != "https://lens.yves.computer" { // what the SDKs use on their own
		fill["URL_VAR"] = ", `LENS_URL`"
	}
	pairs := make([]string, 0, 2*len(fill))
	for k, v := range fill {
		pairs = append(pairs, "{{"+k+"}}", v)
	}
	httpx.Send(w, 200, markdown, []byte(strings.NewReplacer(pairs...).Replace(setupGuide)))
	return nil
}

var appName = regexp.MustCompile(`[^a-z0-9_-]+`)

// claimSetup answers with a file of shell variables, so an agent can store it without ever
// seeing the tokens in its own output.
func (s *Service) claimSetup(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Code, App, Agent string }
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	app := strings.Trim(appName.ReplaceAllString(strings.ToLower(in.App), "-"), "-_")
	if app = cut(app, 63); !datasetPattern.MatchString(app) {
		return core.Errorf(400, "invalid_app", "app must be a short name for the app.", "Use a-z, 0-9, - and _, for example web-shop.")
	}
	agent, err := cleanName(in.Agent, "name of the agent")
	if err != nil {
		return err
	}
	ctx, now := r.Context(), s.cfg.Now()
	ip := s.ClientIP(r)
	ingest, read := newSecret(prefixAPIToken), newSecret(prefixAPIToken)
	ingestID, readID := core.NewIDAt("tok", now), core.NewIDAt("tok", now)
	var id, orgID, userID, email string
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var manage bool
		var role string
		// The update is what makes the code work only once.
		err := tx.QueryRow(`UPDATE setups SET claimed_at=?, agent=?, app=?, ip=?, ingest_token=?, agent_token=? WHERE hash=? AND claimed_at IS NULL AND expires_at>? RETURNING id, org_id, user_id, manage`,
			now.UnixMilli(), agent, app, ip, ingestID, readID, hashSecret(in.Code), now.UnixMilli()).Scan(&id, &orgID, &userID, &manage)
		if errors.Is(err, sql.ErrNoRows) {
			return core.Errorf(410, "setup_gone", "This setup link was used already or has expired.", "Stop and ask the person for a new one from "+s.cfg.Origin+"/app/connect.")
		}
		if err != nil {
			return err
		}
		if err := tx.QueryRow(`SELECT m.role, u.email FROM members m JOIN users u ON u.id=m.user_id WHERE m.org_id=? AND m.user_id=?`, orgID, userID).Scan(&role, &email); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM api_tokens WHERE org_id=?`, orgID).Scan(&n); err != nil {
			return err
		}
		if n+2 > maxTokens {
			return core.Errorf(409, "too_many_tokens", fmt.Sprintf("This org already has %d tokens.", n), "Ask the person to delete tokens that are no longer used.")
		}
		scopes := []string{core.ScopeQuery}
		if manage {
			scopes = append(scopes, core.ScopeManage)
		}
		for _, t := range []struct {
			id, secret, name string
			scopes           []string
			expires          any
		}{
			{ingestID, ingest, app + " logs", []string{core.ScopeIngest}, nil},
			{readID, read, agent + " during setup", scopes, now.Add(setupAgentLife).UnixMilli()},
		} {
			if _, err := tx.Exec(`INSERT INTO api_tokens(id, hash, org_id, user_id, name, prefix, scopes, datasets, created_at, expires_at) VALUES(?,?,?,?,?,?,?,'',?,?)`,
				t.id, hashSecret(t.secret), orgID, userID, cutName(t.name), t.secret[:len(prefixAPIToken)+6], strings.Join(t.scopes, " "), now.UnixMilli(), t.expires); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.audit(ctx, []string{orgID}, email, "setup", ip, "setup.claim", id, map[string]any{"agent": agent, "app": app})
	httpx.Send(w, 200, "text/plain; charset=utf-8", fmt.Appendf(nil,
		"# Made for %s. Keep this file out of git and out of the chat, and delete it when the setup is done.\nLENS_URL=%s\nLENS_DATASET=%s\nLENS_TOKEN=%s\nLENS_AGENT_TOKEN=%s\n",
		app, s.cfg.Origin, app, ingest, read))
	return nil
}

func cutName(s string) string {
	if r := []rune(s); len(r) > 80 {
		return string(r[:80])
	}
	return s
}

// oneLine makes text from an agent safe to show: no control characters, no line breaks, capped.
func oneLine(s string, most int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
	if r := []rune(s); len(r) > most {
		return string(r[:most-1]) + "…"
	}
	return s
}

func (s *Service) reportSetup(w http.ResponseWriter, r *http.Request) error {
	p, err := s.Authenticate(r)
	if err != nil {
		return err
	}
	var in struct {
		Step, Note string
		Questions  []setupQuestion
	}
	if err := httpx.Read(w, r, &in); err != nil {
		return err
	}
	if !slices.Contains(setupSteps, in.Step) {
		return core.Errorf(400, "invalid_step", "There is no such step.", "Use "+strings.Join(setupSteps, ", ")+".")
	}
	if len(in.Questions) > maxQuestions {
		return core.Errorf(400, "too_many_questions", fmt.Sprintf("Send at most %d questions.", maxQuestions), "Keep the ones that matter most.")
	}
	for i := range in.Questions {
		q := &in.Questions[i]
		if q.Ask, q.Query = oneLine(q.Ask, 120), strings.TrimSpace(q.Query); q.Ask == "" || q.Query == "" || len(q.Query) > 2000 {
			return core.Errorf(400, "invalid_question", "A question needs ask and query.", "Keep the query below 2000 characters.")
		}
	}
	err = s.db.Tx(r.Context(), func(tx *sql.Tx) error {
		var id, steps, questions string
		err := tx.QueryRow(`SELECT id, steps, questions FROM setups WHERE agent_token=? AND org_id=?`, p.ID, p.OrgID).Scan(&id, &steps, &questions)
		if p.Kind != "token" || errors.Is(err, sql.ErrNoRows) {
			return core.Errorf(403, "forbidden", "This token does not belong to a setup.", "Use LENS_AGENT_TOKEN from .lens.env.")
		}
		if err != nil {
			return err
		}
		var list []setupStep
		if err := json.Unmarshal([]byte(steps), &list); err != nil {
			return err
		}
		if len(list) >= maxSetupSteps {
			return core.Errorf(409, "too_many_steps", "This setup has too many reports.", "Go on without reporting.")
		}
		list = append(list, setupStep{in.Step, oneLine(in.Note, maxSetupNote), fromMS(s.nowMS())})
		b, err := json.Marshal(list)
		if err != nil {
			return err
		}
		if len(in.Questions) > 0 {
			q, err := json.Marshal(in.Questions)
			if err != nil {
				return err
			}
			questions = string(q)
		}
		_, err = tx.Exec(`UPDATE setups SET steps=?, questions=? WHERE id=?`, string(b), questions, id)
		return err
	})
	if err != nil {
		return err
	}
	return ok(w)
}

func (s *Service) cleanSetups(ctx context.Context) error {
	now := s.nowMS()
	_, err := s.db.ExecContext(ctx, `DELETE FROM setups WHERE claimed_at IS NULL AND expires_at<=? OR created_at<=?`, now, now-setupKeep.Milliseconds())
	return err
}
