package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/yvescomputer/lens/internal/core"
)

type access struct {
	path, body string   // $web, $secret, $mon.. are replaced; paths below use the "secret" dataset variant too
	scopes     []string // needed scopes, checked in this order
	ok         int      // status when allowed
	create     bool     // makes a new dataset, which limited tokens may not do
}

// Every route of the API with what it needs. TestEveryRouteHasAnAccessRule fails when a route is missing here.
var accessRules = map[string]access{
	"GET /v1/datasets":                                {path: "/v1/datasets", scopes: []string{"query"}, ok: 200},
	"POST /v1/datasets":                               {path: "/v1/datasets", body: `{"name":"new-#"}`, scopes: []string{"manage"}, ok: 201, create: true},
	"GET /v1/datasets/{name}":                         {path: "/v1/datasets/@", scopes: []string{"query"}, ok: 200},
	"PATCH /v1/datasets/{name}":                       {path: "/v1/datasets/@", body: `{"description":"x"}`, scopes: []string{"manage"}, ok: 200},
	"DELETE /v1/datasets/{name}":                      {path: "/v1/datasets/@?confirm=@", scopes: []string{"manage"}, ok: 204},
	"GET /v1/datasets/{name}/fields":                  {path: "/v1/datasets/@/fields", scopes: []string{"query"}, ok: 200},
	"GET /v1/datasets/{name}/events/{id}/surrounding": {path: "/v1/datasets/@/events/abc/surrounding", scopes: []string{"query"}, ok: 200},
	"GET /v1/datasets/{name}/traces/{trace_id}":       {path: "/v1/datasets/@/traces/abc", scopes: []string{"query"}, ok: 200},
	"POST /v1/query":                                  {path: "/v1/query", body: `{"query":"['@']"}`, scopes: []string{"query"}, ok: 200},
	"GET /v1/tail":                                    {path: "/v1/tail?dataset=@", scopes: []string{"query"}, ok: 200},
	"POST /v1/patterns":                               {path: "/v1/patterns", body: `{"dataset":"@"}`, scopes: []string{"query"}, ok: 200},
	"POST /v1/compare":                                {path: "/v1/compare", body: `{"dataset":"@"}`, scopes: []string{"query"}, ok: 200},
	"GET /v1/saved":                                   {path: "/v1/saved", scopes: []string{"query"}, ok: 200},
	"POST /v1/saved":                                  {path: "/v1/saved", body: `{"name":"s","query":"['@']"}`, scopes: []string{"manage"}, ok: 201},
	"PATCH /v1/saved/{id}":                            {path: "/v1/saved/$saved", body: `{"name":"t"}`, scopes: []string{"manage"}, ok: 200},
	"DELETE /v1/saved/{id}":                           {path: "/v1/saved/$saved", scopes: []string{"manage"}, ok: 204},
	"GET /v1/dashboards":                              {path: "/v1/dashboards", scopes: []string{"query"}, ok: 200},
	"POST /v1/dashboards":                             {path: "/v1/dashboards", body: `{"name":"d","panels":[{"title":"p","query":"['@']","viz":"stat"}]}`, scopes: []string{"manage"}, ok: 201},
	"GET /v1/dashboards/{id}":                         {path: "/v1/dashboards/$dashboard", scopes: []string{"query"}, ok: 200},
	"PATCH /v1/dashboards/{id}":                       {path: "/v1/dashboards/$dashboard", body: `{"name":"e"}`, scopes: []string{"manage"}, ok: 200},
	"DELETE /v1/dashboards/{id}":                      {path: "/v1/dashboards/$dashboard", scopes: []string{"manage"}, ok: 204},
	"GET /v1/monitors":                                {path: "/v1/monitors", scopes: []string{"query"}, ok: 200},
	"POST /v1/monitors":                               {path: "/v1/monitors", body: `{"name":"m","query":"['@']","threshold":1}`, scopes: []string{"manage", "query"}, ok: 201},
	"GET /v1/monitors/{id}":                           {path: "/v1/monitors/$monitor", scopes: []string{"query"}, ok: 200},
	"PATCH /v1/monitors/{id}":                         {path: "/v1/monitors/$monitor", body: `{"threshold":2}`, scopes: []string{"manage", "query"}, ok: 200},
	"DELETE /v1/monitors/{id}":                        {path: "/v1/monitors/$monitor", scopes: []string{"manage"}, ok: 204},
	"GET /v1/monitors/{id}/history":                   {path: "/v1/monitors/$monitor/history", scopes: []string{"query"}, ok: 200},
	"POST /v1/monitors/{id}/test":                     {path: "/v1/monitors/$monitor/test", scopes: []string{"query"}, ok: 200},
	"GET /v1/usage":                                   {path: "/v1/usage", scopes: []string{"query"}, ok: 200},
	"POST /v1/ingest/{dataset}":                       {path: "/v1/ingest/@", body: `{"message":"x"}`, scopes: []string{"ingest"}, ok: 200},
	"POST /v1/datasets/{dataset}/ingest":              {path: "/v1/datasets/@/ingest", body: `[{"message":"x"}]`, scopes: []string{"ingest"}, ok: 200},
	"POST /v1/logs":                                   {path: "/v1/logs", body: `{}`, scopes: []string{"ingest"}, ok: 200},
	"POST /v1/traces":                                 {path: "/v1/traces", body: `{}`, scopes: []string{"ingest"}, ok: 200},
}

func TestEveryRouteHasAnAccessRule(t *testing.T) {
	h := newHarness(t, nil)
	routes := []string{"POST /v1/ingest/{dataset}", "POST /v1/datasets/{dataset}/ingest", "POST /v1/logs", "POST /v1/traces"}
	for pattern := range h.api.routes() {
		routes = append(routes, pattern)
	}
	for _, pattern := range routes {
		if _, ok := accessRules[pattern]; !ok {
			t.Errorf("%s has no access rule", pattern)
		}
	}
	if len(routes) != len(accessRules) {
		t.Errorf("%d routes, %d rules", len(routes), len(accessRules))
	}
}

// Every route, called by every kind of principal, for a dataset a limited token may use and one it may not.
func TestAccessMatrix(t *testing.T) {
	n := 0
	for pattern, rule := range accessRules {
		method, _, _ := strings.Cut(pattern, " ")
		for _, who := range []string{"", "revoked", "owner", "member", "ingest", "query", "manage", "limited", "oauth", "foreign", "orgless"} {
			for _, dataset := range []string{"web", "secret"} {
				t.Run(fmt.Sprintf("%s/%s/%s", pattern, who, dataset), func(t *testing.T) {
					h := newHarness(t, nil)
					close(h.engine.tail) // a tail answers and ends at once
					h.must(201, "owner", "POST", "/v1/datasets", `{"name":"web"}`)
					h.must(201, "owner", "POST", "/v1/datasets", `{"name":"secret"}`)
					q := fmt.Sprintf(`"query":"['%s'] | count"`, dataset)
					ids := map[string]string{
						"$saved":     h.must(201, "owner", "POST", "/v1/saved", `{"name":"s",`+q+`}`)["id"].(string),
						"$dashboard": h.must(201, "owner", "POST", "/v1/dashboards", `{"name":"d","panels":[{"title":"ok","query":"['web']","viz":"table"},{"title":"p",`+q+`,"viz":"table"}]}`)["id"].(string),
						"$monitor":   h.must(201, "owner", "POST", "/v1/monitors", `{"name":"m",`+q+`,"threshold":1}`)["id"].(string),
					}
					n++
					h.engine.touched, h.identity.audits = nil, nil
					path, body := strings.ReplaceAll(rule.path, "@", dataset), strings.ReplaceAll(rule.body, "@", dataset)
					body = strings.ReplaceAll(body, "#", fmt.Sprint(n))
					for k, v := range ids {
						path = strings.ReplaceAll(path, k, v)
					}
					headers := []string{}
					if pattern == "POST /v1/logs" || pattern == "POST /v1/traces" {
						headers = []string{"X-Lens-Dataset", dataset}
					}
					w := h.do(who, method, path, body, headers...)

					p := h.identity.principals[who]
					namesDataset := strings.Contains(rule.path+rule.body, "@") || len(headers) > 0
					namesThing := strings.Contains(rule.path, "$")
					want := []int{rule.ok}
					switch {
					case p == nil:
						want = []int{401}
					case !slices.ContainsFunc(rule.scopes, func(s string) bool { return !p.Has(s) }) && who == "orgless":
						want = []int{403}
					case slices.ContainsFunc(rule.scopes, func(s string) bool { return !p.Has(s) }):
						want = []int{403}
					case who == "limited" && rule.create:
						want = []int{403}
					case who == "limited" && dataset == "secret" && (namesDataset || namesThing):
						want = []int{403, 404}
					case who == "foreign" && rule.scopes[0] == core.ScopeIngest:
						want = []int{200} // creates a dataset of the same name in its own org
					case who == "foreign" && (namesDataset || namesThing):
						want = []int{404}
					}
					if !slices.Contains(want, w.Code) {
						t.Fatalf("got %d, want %v: %s", w.Code, want, w.Body)
					}
					if p == nil {
						return
					}
					for _, touched := range h.engine.touched {
						if org, name, _ := strings.Cut(touched, "/"); org != p.OrgID || !p.CanUse(name) {
							t.Errorf("read %s, which the caller may not see", touched)
						}
					}
					if who == "limited" && dataset == "secret" && !namesDataset && strings.Contains(w.Body.String(), "secret") {
						t.Errorf("the answer mentions a dataset the caller may not see: %s", w.Body)
					}
					changes := slices.Contains(rule.scopes, core.ScopeManage) && w.Code < 300
					if changes != (len(h.identity.audits) == 1) && rule.scopes[0] != core.ScopeIngest {
						t.Errorf("audit entries: %v", h.identity.audits)
					}
				})
			}
		}
	}
}
