package main

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/yvescomputer/lens/docs"
	"github.com/yvescomputer/lens/internal/api"
	"github.com/yvescomputer/lens/internal/keys"
)

func testServer(t *testing.T) *server {
	t.Helper()
	dir := t.TempDir()
	rootKey := filepath.Join(dir, "root.key")
	if err := keys.Generate(rootKey); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LENS_DATA", filepath.Join(dir, "data"))
	t.Setenv("LENS_ROOT_KEY_FILE", rootKey)
	t.Setenv("LENS_MAIL_MODE", "log")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	s, err := newServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := newServer(cfg); err == nil || !strings.Contains(err.Error(), "another lensd") {
		t.Errorf("a second server opened the same data: %v", err)
	}
	return s
}

// Every documented operation reaches a real route of the assembled server, and the ones that
// need a sign-in refuse a caller without one.
func TestDocumentedRoutesExist(t *testing.T) {
	s := testServer(t)
	var spec struct {
		Paths map[string]map[string]struct {
			Security *[]map[string][]string `json:"security"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(docs.OpenAPI, &spec); err != nil {
		t.Fatal(err)
	}
	param := regexp.MustCompile(`{\w+}`)
	n := 0
	for path, methods := range spec.Paths {
		for method, op := range methods {
			n++
			r := httptest.NewRequest(strings.ToUpper(method), param.ReplaceAllString(path, "x"), nil)
			r.RemoteAddr = "192.0.2.1:1000"
			w := httptest.NewRecorder()
			s.handler.ServeHTTP(w, r)
			want := strings.ToUpper(method) + " " + path
			if _, pattern := s.mux.Handler(r); pattern != want {
				t.Errorf("%s is served by the pattern %q", want, pattern)
			}
			// Signing out twice is fine.
			if public := op.Security != nil && len(*op.Security) == 0; !public && w.Code != 401 && path != "/v1/auth/logout" {
				t.Errorf("%s without a sign-in: %d", want, w.Code)
			}
		}
	}
	if n < 60 {
		t.Errorf("only %d operations are documented", n)
	}
}

var _ api.Service = (*api.API)(nil)
