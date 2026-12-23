package api

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/yvescomputer/lens/docs"
	"github.com/yvescomputer/lens/internal/core"
)

type schema struct {
	Ref        string            `json:"$ref"`
	Properties map[string]schema `json:"properties"`
	Required   []string          `json:"required"`
}

type spec struct {
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas   map[string]schema          `json:"schemas"`
		Responses map[string]json.RawMessage `json:"responses"`
	} `json:"components"`
}

func loadSpec(t *testing.T) spec {
	t.Helper()
	var s spec
	if err := json.Unmarshal(docs.OpenAPI, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOpenAPICoversEveryRoute(t *testing.T) {
	h, s := newHarness(t, nil), loadSpec(t)
	want := []string{"POST /v1/ingest/{dataset}", "POST /v1/datasets/{dataset}/ingest", "POST /v1/logs", "POST /v1/traces", "GET /healthz"}
	for pattern := range h.api.routes() {
		want = append(want, pattern)
	}
	for _, pattern := range want {
		method, path, _ := strings.Cut(pattern, " ")
		if s.Paths[path][strings.ToLower(method)] == nil {
			t.Errorf("%s is not in docs/openapi.json", pattern)
		}
	}
	ids := map[string]bool{}
	for path, methods := range s.Paths {
		for method, raw := range methods {
			var op struct {
				ID         string `json:"operationId"`
				Parameters []struct{ Name, In string }
			}
			if err := json.Unmarshal(raw, &op); err != nil || op.ID == "" || ids[op.ID] {
				t.Errorf("%s %s: operationId %q is missing or used twice (%v)", method, path, op.ID, err)
			}
			ids[op.ID] = true
			for _, m := range regexp.MustCompile(`{(\w+)}`).FindAllStringSubmatch(path, -1) {
				if !slices.ContainsFunc(op.Parameters, func(p struct{ Name, In string }) bool { return p.Name == m[1] && p.In == "path" }) {
					t.Errorf("%s %s does not declare %s", method, path, m[1])
				}
			}
		}
	}
	for _, m := range regexp.MustCompile(`"#/components/(schemas|responses)/(\w+)"`).FindAllSubmatch(docs.OpenAPI, -1) {
		_, isSchema := s.Components.Schemas[string(m[2])]
		if string(m[1]) == "schemas" && !isSchema || string(m[1]) == "responses" && s.Components.Responses[string(m[2])] == nil {
			t.Errorf("%s does not exist", m[0])
		}
	}
}

// The documented properties are exactly the JSON fields of the Go types.
func TestOpenAPIMatchesTypes(t *testing.T) {
	s := loadSpec(t)
	for name, v := range map[string]any{
		"Event": core.Event{}, "DatasetStats": core.DatasetStats{}, "Field": core.Field{}, "QueryResult": core.QueryResult{}, "Pattern": core.Pattern{}, "PatternResult": core.PatternResult{}, "CompareResult": core.CompareResult{},
		"Dataset": Dataset{}, "DatasetInput": DatasetInput{}, "DatasetPatch": DatasetPatch{}, "PatternsInput": PatternsInput{}, "CompareInput": CompareInput{},
		"SavedQuery": SavedQuery{}, "SavedQueryInput": SavedQueryInput{}, "SavedQueryPatch": SavedQueryPatch{}, "Panel": Panel{}, "Dashboard": Dashboard{}, "DashboardInput": DashboardInput{}, "DashboardPatch": DashboardPatch{},
		"Monitor": Monitor{}, "MonitorInput": MonitorInput{}, "MonitorPatch": MonitorPatch{}, "MonitorCheck": MonitorCheck{}, "MonitorTest": MonitorTest{}, "Notify": Monitor{}.Notify, "Usage": Usage{},
	} {
		compare(t, name, s.Components.Schemas[name], reflect.TypeOf(v))
	}
	compare(t, "Usage.limits", s.Components.Schemas["Usage"].Properties["limits"], reflect.TypeFor[Limits]())
	compare(t, "QueryResult.stats", s.Components.Schemas["QueryResult"].Properties["stats"], reflect.TypeFor[core.QueryStats]())
}

func compare(t *testing.T, name string, s schema, typ reflect.Type) {
	t.Helper()
	var got, want []string
	for p := range s.Properties {
		got = append(got, p)
	}
	for i := range typ.NumField() {
		if tag, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ","); tag != "-" {
			want = append(want, tag)
		}
	}
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s: documented %v, in Go %v", name, got, want)
	}
	for _, r := range s.Required {
		if !slices.Contains(got, r) {
			t.Errorf("%s requires %s, which it does not have", name, r)
		}
	}
}
