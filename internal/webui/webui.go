// Package webui serves the web app, the docs in every format, and the files agents look for.
package webui

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/yvescomputer/lens/docs"
	"github.com/yvescomputer/lens/docs/site"
	"github.com/yvescomputer/lens/skills"
)

// dist is a copy of web/dist, made by "make web". The all: prefix keeps .gitkeep, so the
// package compiles without a web build.
//
//go:embed all:dist
var dist embed.FS

const (
	immutable  = "public, max-age=31536000, immutable" // file names with a content hash
	daily      = "public, max-age=86400"
	hourly     = "public, max-age=3600"
	revalidate = "no-cache" // stored, but checked with the ETag every time
)

// file is one response body, compressed once at startup.
type file struct {
	contentType, cache, etag string
	plain, gzip, zstd        []byte
}

type UI struct {
	files map[string]*file // by URL path
	index []byte
	pages map[string]*file // docs pages as HTML, by slug
	shell *file            // index.html for every other route of the app
}

var title = regexp.MustCompile(`<title>[^<]*</title>`)
var description = regexp.MustCompile(`<meta name="description" content="[^"]*" ?/?>`)

func New(origin string) (*UI, error) {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		return nil, err
	}
	return build(sub, origin)
}

func build(dist fs.FS, origin string) (*UI, error) {
	u := &UI{files: map[string]*file{}, pages: map[string]*file{}}
	err := fs.WalkDir(dist, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Base(name) == ".gitkeep" {
			return err
		}
		body, err := fs.ReadFile(dist, name)
		if err != nil {
			return err
		}
		if name == "index.html" {
			// Link previews need the whole address of the picture.
			u.index = bytes.Replace(body, []byte(`content="/og.png"`), []byte(`content="`+html.EscapeString(origin)+`/og.png"`), 1)
			return nil
		}
		cache := hourly
		switch {
		case strings.HasPrefix(name, "assets/"):
			cache = immutable
		case strings.HasPrefix(name, "fonts/"):
			cache = daily
		}
		u.files["/"+name] = newFile(contentType(name), cache, body)
		return nil
	})
	if err != nil {
		return nil, err
	}
	text := func(p, contentType, body string) { u.files[p] = newFile(contentType, hourly, []byte(body)) }
	const markdown = "text/markdown; charset=utf-8"
	for _, p := range site.Pages() {
		text("/docs/"+p.Slug+".md", markdown, p.Markdown(origin))
		if u.index != nil {
			u.pages[p.Slug] = newFile("text/html; charset=utf-8", revalidate, docsHTML(u.index, p))
		}
	}
	text("/llms.txt", "text/plain; charset=utf-8", site.LLMsTxt(origin))
	text("/llms-full.txt", "text/plain; charset=utf-8", site.LLMsFullTxt(origin))
	text("/skill.md", markdown, site.Localize(skills.Lens, origin))
	text("/openapi.json", "application/json; charset=utf-8", site.Localize(string(docs.OpenAPI), origin))
	text("/robots.txt", "text/plain; charset=utf-8", "User-agent: *\nDisallow: /v1/\nDisallow: /oauth/\nDisallow: /mcp\nAllow: /\n")
	if u.index != nil {
		u.shell = newFile("text/html; charset=utf-8", revalidate, u.index)
	}
	return u, nil
}

// docsHTML gives a docs page its own title and description, and points to its markdown version.
func docsHTML(index []byte, p site.Page) []byte {
	out := title.ReplaceAllLiteral(index, []byte("<title>"+html.EscapeString(p.Title)+" - Lens docs</title>"))
	return description.ReplaceAllLiteral(out, []byte(`<meta name="description" content="`+html.EscapeString(p.Description)+`" />`+
		"\n    "+`<link rel="alternate" type="text/markdown" href="/docs/`+p.Slug+`.md" />`))
}

func contentType(name string) string {
	switch path.Ext(name) {
	case ".woff2":
		return "font/woff2"
	case ".webmanifest":
		return "application/manifest+json"
	case ".ico":
		return "image/x-icon"
	case ".js":
		return "text/javascript; charset=utf-8"
	}
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}

func newFile(contentType, cache string, body []byte) *file {
	sum := sha256.Sum256(body)
	f := &file{contentType: contentType, cache: cache, etag: hex.EncodeToString(sum[:12]), plain: body}
	kind, _, _ := strings.Cut(contentType, ";")
	if !strings.HasPrefix(kind, "text/") && !strings.HasSuffix(kind, "json") && kind != "image/svg+xml" || len(body) < 512 {
		return f
	}
	var b bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
	_, _ = gz.Write(body)
	_ = gz.Close()
	f.gzip = b.Bytes()
	if enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBestCompression), zstd.WithEncoderConcurrency(1)); err == nil {
		f.zstd = enc.EncodeAll(body, nil)
		_ = enc.Close()
	}
	return f
}

func (f *file) serve(w http.ResponseWriter, r *http.Request, status int) {
	h := w.Header()
	h.Set("Content-Type", f.contentType)
	h.Set("Cache-Control", f.cache)
	h.Add("Vary", "Accept-Encoding")
	body, tag := f.plain, f.etag
	accept := r.Header.Get("Accept-Encoding")
	switch {
	case f.zstd != nil && accepts(accept, "zstd"):
		h.Set("Content-Encoding", "zstd")
		body, tag = f.zstd, f.etag+"-zstd"
	case f.gzip != nil && accepts(accept, "gzip"):
		h.Set("Content-Encoding", "gzip")
		body, tag = f.gzip, f.etag+"-gzip"
	}
	h.Set("ETag", `"`+tag+`"`)
	if status != http.StatusOK {
		w.WriteHeader(status)
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
		return
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body)) // handles If-None-Match, ranges and HEAD
}

func accepts(header, encoding string) bool {
	for part := range strings.SplitSeq(header, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(name), encoding) {
			q := strings.ReplaceAll(params, " ", "")
			return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
		}
	}
	return false
}

// wantsMarkdown is true for agents that ask for text/markdown. Browsers never list it.
func wantsMarkdown(r *http.Request) bool {
	for part := range strings.SplitSeq(r.Header.Get("Accept"), ",") {
		mt, params, err := mime.ParseMediaType(part)
		if err == nil && mt == "text/markdown" && params["q"] != "0" {
			return true
		}
	}
	return false
}

// shortcuts are addresses that people guess, and that the Stripe customer portal links to.
var shortcuts = map[string]string{"/pricing": "/#pricing", "/terms": "/docs/terms", "/privacy": "/docs/privacy"}

// Routes takes every path that nothing else handles. The pattern has no method, because
// "GET /" would conflict with patterns such as "/v1/".
func (u *UI) Routes(mux *http.ServeMux) { mux.Handle("/", u) }

func (u *UI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed.", http.StatusMethodNotAllowed)
		return
	}
	p := r.URL.Path
	if to := shortcuts[p]; to != "" {
		http.Redirect(w, r, to, http.StatusFound)
		return
	}
	if f := u.files[p]; f != nil {
		f.serve(w, r, http.StatusOK)
		return
	}
	if slug, ok := strings.CutPrefix(strings.TrimSuffix(p, "/"), "/docs"); ok && (slug == "" || slug[0] == '/') {
		u.docs(w, r, strings.TrimPrefix(slug, "/"))
		return
	}
	// Only app routes fall back to the shell. A missing file is a plain 404, so a stale script
	// tag never receives HTML.
	if path.Ext(p) != "" || strings.HasPrefix(p, "/assets/") || strings.HasPrefix(p, "/.well-known/") {
		http.Error(w, "Not found.", http.StatusNotFound)
		return
	}
	u.app(w, r, u.shell, http.StatusOK)
}

func (u *UI) docs(w http.ResponseWriter, r *http.Request, slug string) {
	w.Header().Add("Vary", "Accept")
	slug, markdown := strings.CutSuffix(slug, ".md")
	if markdown || wantsMarkdown(r) {
		f := u.files["/docs/"+slug+".md"]
		if slug == "" {
			f = u.files["/llms.txt"]
		}
		if f == nil {
			http.Error(w, "There is no such docs page. See /llms.txt for the list.", http.StatusNotFound)
			return
		}
		f.serve(w, r, http.StatusOK)
		return
	}
	switch page := u.pages[slug]; {
	case page != nil:
		u.app(w, r, page, http.StatusOK)
	case slug == "":
		u.app(w, r, u.shell, http.StatusOK)
	default:
		u.app(w, r, u.shell, http.StatusNotFound)
	}
}

func (u *UI) app(w http.ResponseWriter, r *http.Request, f *file, status int) {
	if f == nil {
		http.Error(w, fmt.Sprintf("This build has no web app. Run %q and build again. The API and /llms.txt work.", "make web"), http.StatusServiceUnavailable)
		return
	}
	f.serve(w, r, status)
}
