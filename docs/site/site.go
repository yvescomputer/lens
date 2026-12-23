// Package site embeds the user documentation. The web app, /llms.txt, the MCP server and
// the docs tests all read the same markdown files through it.
package site

import (
	"embed"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

//go:embed *.md
var FS embed.FS

// Page is one docs page. Body has no frontmatter and starts with the page's first paragraph.
type Page struct {
	Slug        string
	Title       string
	Description string
	Section     string
	Order       int
	Body        string
}

// PublicOrigin is the origin written in the markdown files. Localize swaps it for the
// origin of a self-hosted server, so its docs show commands that work there.
const PublicOrigin = "https://lens.yves.computer"

func Localize(text, origin string) string {
	if origin == "" || origin == PublicOrigin {
		return text
	}
	// The SDKs and the CLI go to PublicOrigin unless told otherwise, and would send the token there.
	text = setsToken.ReplaceAllString(text, "$0\n${1}LENS_URL="+strings.ReplaceAll(origin, "$", "$$"))
	return strings.ReplaceAll(text, PublicOrigin, origin)
}

var setsToken = regexp.MustCompile(`(?m)^(export )?LENS_TOKEN=lens_\.\.\.$`)

// Markdown is the page as served at /docs/<slug>.md.
func (p Page) Markdown(origin string) string {
	return Localize("# "+p.Title+"\n\n"+p.Body, origin)
}

// Pages returns every page in reading order.
var Pages = sync.OnceValue(func() []Page {
	files, err := FS.ReadDir(".")
	if err != nil {
		panic(err)
	}
	var pages []Page
	for _, f := range files {
		raw, err := FS.ReadFile(f.Name())
		if err != nil {
			panic(err)
		}
		p, err := parse(strings.TrimSuffix(f.Name(), ".md"), string(raw))
		if err != nil {
			panic(err) // a test loads every page, so this never reaches a release
		}
		pages = append(pages, p)
	}
	sort.Slice(pages, func(i, j int) bool { return pages[i].Order < pages[j].Order })
	return pages
})

// Get returns the page with the given slug.
func Get(slug string) (Page, bool) {
	for _, p := range Pages() {
		if p.Slug == slug {
			return p, true
		}
	}
	return Page{}, false
}

func parse(slug, raw string) (Page, error) {
	p := Page{Slug: slug}
	rest, ok := strings.CutPrefix(raw, "---\n")
	head, body, ok2 := strings.Cut(rest, "\n---\n")
	if !ok || !ok2 {
		return p, fmt.Errorf("docs/site/%s.md: missing frontmatter", slug)
	}
	for _, line := range strings.Split(head, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			return p, fmt.Errorf("docs/site/%s.md: bad frontmatter line %q", slug, line)
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "title":
			p.Title = v
		case "description":
			p.Description = v
		case "section":
			p.Section = v
		case "order":
			n, err := strconv.Atoi(v)
			if err != nil {
				return p, fmt.Errorf("docs/site/%s.md: order is not a number", slug)
			}
			p.Order = n
		default:
			return p, fmt.Errorf("docs/site/%s.md: unknown frontmatter key %q", slug, k)
		}
	}
	p.Body = strings.TrimSpace(body) + "\n"
	return p, nil
}

const summary = `> Lens is an open source log platform for people and their agents. Send JSON logs from any language, search them with LQL (a Kusto/APL dialect), and let agents investigate over MCP or the CLI.`

// LLMsTxt is the content of /llms.txt: an index of the docs for language models.
func LLMsTxt(origin string) string {
	var b strings.Builder
	b.WriteString("# Lens\n\n" + summary + "\n\n")
	fmt.Fprintf(&b, "- MCP server: %s/mcp (streamable HTTP, OAuth or API token). Setup: %s/docs/agents.md. Start with the `overview` tool.\n", origin, origin)
	fmt.Fprintf(&b, "- Send logs: POST JSON to %s/v1/ingest/<dataset> with `Authorization: Bearer <token>`.\n", origin)
	fmt.Fprintf(&b, "- Query: POST {\"query\": \"['web'] | where level == \\\"error\\\"\", \"start\": \"now-1h\"} to %s/v1/query.\n", origin)
	fmt.Fprintf(&b, "- Agent skill: %s/skill.md\n- All docs in one file: %s/llms-full.txt\n- OpenAPI: %s/openapi.json\n", origin, origin, origin)
	section := ""
	for _, p := range Pages() {
		if p.Section != section {
			section = p.Section
			b.WriteString("\n## " + section + "\n\n")
		}
		fmt.Fprintf(&b, "- [%s](%s/docs/%s.md): %s\n", p.Title, origin, p.Slug, p.Description)
	}
	return b.String()
}

// LLMsFullTxt is the content of /llms-full.txt: every page in reading order.
func LLMsFullTxt(origin string) string {
	var b strings.Builder
	b.WriteString("# Lens documentation\n\n" + summary + "\n")
	for _, p := range Pages() {
		fmt.Fprintf(&b, "\n\n---\nSource: %s/docs/%s\n\n%s", origin, p.Slug, p.Markdown(origin))
	}
	return b.String()
}
