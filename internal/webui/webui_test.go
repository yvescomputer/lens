package webui

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/klauspost/compress/zstd"

	"github.com/yvescomputer/lens/docs/site"
)

const index = `<!doctype html><html><head><title>Lens</title><meta name="description" content="Logs." /><meta property="og:image" content="/og.png" /></head><body><div id="root"></div>` + "<!-- " + `padding padding padding padding padding padding padding padding padding padding padding padding padding padding padding
padding padding padding padding padding padding padding padding padding padding padding padding padding padding padding padding padding padding padding
padding padding padding padding padding padding padding padding padding padding padding padding padding padding padding --></body></html>`

func newUI(t *testing.T) http.Handler {
	t.Helper()
	u, err := build(fstest.MapFS{
		"index.html":         {Data: []byte(index)},
		"assets/app-Ab12.js": {Data: []byte(strings.Repeat("console.log(1);\n", 100))},
		"fonts/mono.woff2":   {Data: make([]byte, 2000)},
		"site.webmanifest":   {Data: []byte("{}")},
		".gitkeep":           {},
	}, "https://logs.example.com")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	u.Routes(mux)
	mux.HandleFunc("/v1/", func(http.ResponseWriter, *http.Request) {}) // must not conflict
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	return mux
}

func get(h http.Handler, path string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestFiles(t *testing.T) {
	h := newUI(t)
	slug := site.Pages()[0].Slug
	for _, c := range []struct {
		path, accept string
		status       int
		kind, cache  string
		contains     string
	}{
		{"/", "text/html", 200, "text/html", revalidate, `id="root"`},
		{"/", "text/html", 200, "text/html", revalidate, `content="https://logs.example.com/og.png"`},
		{"/app/explore", "text/html", 200, "text/html", revalidate, `id="root"`},
		{"/oauth/consent", "text/html", 200, "text/html", revalidate, `id="root"`},
		{"/index.html", "text/html", 404, "text/plain", "", ""},
		{"/assets/app-Ab12.js", "", 200, "text/javascript", immutable, "console"},
		{"/assets/app-old.js", "", 404, "text/plain", "", "Not found."},
		{"/fonts/mono.woff2", "", 200, "font/woff2", daily, ""},
		{"/site.webmanifest", "", 200, "application/manifest+json", hourly, "{}"},
		{"/.gitkeep", "", 404, "text/plain", "", ""},
		{"/.well-known/nothing", "", 404, "text/plain", "", ""},
		{"/docs", "text/html", 200, "text/html", revalidate, `id="root"`},
		{"/docs/" + slug, "text/html", 200, "text/html", revalidate, `<link rel="alternate" type="text/markdown" href="/docs/` + slug + `.md" />`},
		{"/docs/" + slug, "text/markdown, text/html;q=0.5", 200, "text/markdown", hourly, "# "},
		{"/docs/" + slug + ".md", "", 200, "text/markdown", hourly, "# "},
		{"/docs", "text/markdown", 200, "text/plain", hourly, "# Lens"},
		{"/docs/nope", "text/html", 404, "text/html", revalidate, `id="root"`},
		{"/docs/nope", "text/markdown", 404, "text/plain", "", "llms.txt"},
		{"/docs/nope.md", "", 404, "text/plain", "", ""},
		{"/llms.txt", "", 200, "text/plain", hourly, "https://logs.example.com/mcp"},
		{"/llms-full.txt", "", 200, "text/plain", hourly, "https://logs.example.com"},
		{"/skill.md", "", 200, "text/markdown", hourly, ""},
		{"/openapi.json", "", 200, "application/json", hourly, `"url": "https://logs.example.com"`},
		{"/robots.txt", "", 200, "text/plain", hourly, "Disallow: /v1/"},
	} {
		w := get(h, c.path, "Accept", c.accept)
		if w.Code != c.status || !strings.HasPrefix(w.Header().Get("Content-Type"), c.kind) || c.cache != "" && w.Header().Get("Cache-Control") != c.cache || !strings.Contains(w.Body.String(), c.contains) {
			t.Errorf("%s (%s): %d %s %q", c.path, c.accept, w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
		}
		if strings.Contains(w.Body.String(), site.PublicOrigin) {
			t.Errorf("%s names another server", c.path)
		}
	}
	r := httptest.NewRequest("POST", "/", nil)
	w := httptest.NewRecorder()
	if h.ServeHTTP(w, r); w.Code != 405 {
		t.Errorf("POST /: %d", w.Code)
	}
}

func TestCompressionAndCaching(t *testing.T) {
	h := newUI(t)
	const path = "/assets/app-Ab12.js"
	plain := get(h, path)
	tags := map[string]bool{plain.Header().Get("ETag"): true}
	for accept, want := range map[string]string{"gzip, deflate, br, zstd": "zstd", "gzip": "gzip", "br": "", "zstd;q=0, gzip;q=0.5": "gzip"} {
		w := get(h, path, "Accept-Encoding", accept)
		if got := w.Header().Get("Content-Encoding"); got != want {
			t.Errorf("%q: got %q", accept, got)
		}
		var body io.Reader = w.Body
		switch want {
		case "gzip":
			body, _ = gzip.NewReader(w.Body)
		case "zstd":
			body, _ = zstd.NewReader(w.Body)
		}
		if b, err := io.ReadAll(body); err != nil || string(b) != plain.Body.String() {
			t.Errorf("%q: wrong body, %v", accept, err)
		}
		tags[w.Header().Get("ETag")] = true
		if again := get(h, path, "Accept-Encoding", accept, "If-None-Match", w.Header().Get("ETag")); again.Code != 304 || again.Body.Len() != 0 {
			t.Errorf("%q: revalidation gives %d", accept, again.Code)
		}
	}
	if len(tags) != 3 {
		t.Errorf("each encoding needs its own ETag: %v", tags)
	}
}

func TestWithoutWebBuild(t *testing.T) {
	u, err := build(fstest.MapFS{}, "https://logs.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if w := get(u, "/"); w.Code != 503 || !strings.Contains(w.Body.String(), "make web") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := get(u, "/llms.txt"); w.Code != 200 {
		t.Errorf("%d", w.Code)
	}
}

func TestShortcuts(t *testing.T) {
	u, err := build(fstest.MapFS{"index.html": {Data: []byte(index)}}, "https://logs.example.com")
	if err != nil {
		t.Fatal(err)
	}
	for from, to := range shortcuts {
		w := httptest.NewRecorder()
		u.ServeHTTP(w, httptest.NewRequest("GET", from, nil))
		if w.Code != 302 || w.Header().Get("Location") != to {
			t.Errorf("%s: %d %q", from, w.Code, w.Header().Get("Location"))
		}
		if slug, ok := strings.CutPrefix(to, "/docs/"); ok {
			if _, ok := site.Get(slug); !ok {
				t.Errorf("%s leads to %s, which does not exist", from, to)
			}
		}
	}
}
