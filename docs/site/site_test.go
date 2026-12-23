package site

import (
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/yvescomputer/lens/internal/lql"
	"github.com/yvescomputer/lens/skills"
)

// texts is everything users read: the pages, the skill and the README.
func texts(t *testing.T) map[string]string {
	t.Helper()
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{"README": string(readme), "SKILL": skills.Lens}
	for _, p := range Pages() {
		out[p.Slug] = p.Body
	}
	return out
}

func TestPagesAreComplete(t *testing.T) {
	orders := map[int]string{}
	section, seen := "", map[string]bool{}
	for _, p := range Pages() {
		if p.Title == "" || p.Description == "" || p.Section == "" || p.Order == 0 || len(p.Body) < 300 {
			t.Errorf("%s is incomplete", p.Slug)
		}
		if other := orders[p.Order]; other != "" {
			t.Errorf("%s and %s have the same order", p.Slug, other)
		}
		orders[p.Order] = p.Slug
		if p.Section != section {
			if seen[p.Section] {
				t.Errorf("%s: section %q is split by other pages", p.Slug, p.Section)
			}
			section, seen[p.Section] = p.Section, true
		}
		if strings.HasPrefix(p.Body, "# ") {
			t.Errorf("%s: the title comes from the frontmatter, so the body needs no # heading", p.Slug)
		}
	}
}

func TestLinks(t *testing.T) {
	other := map[string]bool{"/signup": true, "/skill.md": true, "/llms.txt": true, "/llms-full.txt": true, "/openapi.json": true, "": true}
	link := regexp.MustCompile(`\]\(([^)\s]+)\)`)
	for name, body := range texts(t) {
		for _, m := range link.FindAllStringSubmatch(body, -1) {
			target := strings.TrimPrefix(m[1], PublicOrigin)
			if slug, ok := strings.CutPrefix(target, "/docs/"); ok {
				if _, ok := Get(strings.TrimSuffix(slug, ".md")); !ok {
					t.Errorf("%s links to %s, which does not exist", name, m[1])
				}
				continue
			}
			if anchor, ok := strings.CutPrefix(target, "#"); ok && headings(body)[anchor] {
				continue
			}
			if strings.HasPrefix(target, "http") || other[target] {
				continue
			}
			if name == "README" {
				if _, err := os.Stat("../../" + target); err == nil {
					continue
				}
			}
			t.Errorf("%s has an unknown link: %s", name, m[1])
		}
	}
}

// headings returns the anchors of a page, as GitHub and the web app make them.
func headings(body string) map[string]bool {
	out := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^#+ (.+)$`).FindAllStringSubmatch(body, -1) {
		slug := regexp.MustCompile(`[^a-z0-9 _-]`).ReplaceAllString(strings.ToLower(m[1]), "")
		out[strings.ReplaceAll(slug, " ", "-")] = true
	}
	return out
}

func TestStyle(t *testing.T) {
	for name, body := range texts(t) {
		for _, bad := range []string{"—", "–", "TODO", "placeholder", "blazing", "seamless", "powerful"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s contains %q", name, bad)
			}
		}
	}
}

var fence = regexp.MustCompile("(?ms)^```(\\w+)\n(.*?)^```$")

// Every LQL example must be accepted by the real compiler.
func TestQueries(t *testing.T) {
	n := 0
	for name, body := range texts(t) {
		for _, m := range fence.FindAllStringSubmatch(body, -1) {
			if m[1] != "lql" {
				continue
			}
			n++
			if err := lql.Check(m[2]); err != nil {
				t.Errorf("%s: %v\n%s", name, err, m[2])
			}
		}
	}
	if n < 25 {
		t.Errorf("found only %d queries", n)
	}
}

func TestCodeBlocks(t *testing.T) {
	bash, err := exec.LookPath("bash")
	for name, body := range texts(t) {
		if strings.Count("\n"+body, "\n```")%2 != 0 {
			t.Errorf("%s has an open code block", name)
		}
		for _, m := range fence.FindAllStringSubmatch(body, -1) {
			switch m[1] {
			case "json":
				if !json.Valid([]byte(m[2])) {
					t.Errorf("%s has invalid JSON:\n%s", name, m[2])
				}
			case "sh":
				if err != nil {
					continue
				}
				c := exec.Command(bash, "-n")
				c.Stdin = strings.NewReader(m[2])
				if out, err := c.CombinedOutput(); err != nil {
					t.Errorf("%s: %s\n%s", name, out, m[2])
				}
			}
		}
	}
}

// The settings table and the server's configuration must not drift apart.
func TestEverySettingIsDocumented(t *testing.T) {
	src, err := os.ReadFile("../../cmd/lensd/config.go")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := Get("self-hosting")
	table := regexp.MustCompile("(?m)^\\| `[^\n]*$").FindAllString(page.Body, -1)
	inTable, inCode := map[string]bool{}, map[string]bool{}
	name := regexp.MustCompile(`LENS_[A-Z_]+`)
	for _, row := range table {
		first, _, _ := strings.Cut(strings.TrimPrefix(row, "| "), " | ")
		for _, n := range name.FindAllString(first, -1) {
			inTable[n] = true
		}
	}
	for _, m := range regexp.MustCompile(`"(LENS_[A-Z_]+)"`).FindAllStringSubmatch(string(src), -1) {
		inCode[m[1]] = true
		if !inTable[m[1]] {
			t.Errorf("%s is not in the settings table", m[1])
		}
	}
	for n := range inTable {
		if !inCode[n] {
			t.Errorf("%s is documented, but the server does not read it", n)
		}
	}
}

func TestSelfHostedDocsNameTheirOwnServer(t *testing.T) {
	const own = "https://logs.example.com"
	for name, text := range map[string]string{"llms.txt": LLMsTxt(own), "llms-full.txt": LLMsFullTxt(own), "skill": Localize(skills.Lens, own)} {
		if strings.Contains(text, PublicOrigin) || !strings.Contains(text, own+"/") {
			t.Errorf("%s names the wrong server", name)
		}
	}
	for _, p := range Pages() {
		sets := strings.Count(p.Body, "LENS_TOKEN=lens_...\n")
		if got := strings.Count(p.Markdown(own), "LENS_URL="+own+"\n"); got != sets {
			t.Errorf("%s sets a token %d times and the server %d times, so logs would go to %s", p.Slug, sets, got, PublicOrigin)
		}
		if strings.Contains(p.Markdown(own), "default `"+own) || strings.Contains(p.Markdown(own), "| `"+own+"` |") {
			t.Errorf("%s calls this server the default of a client", p.Slug)
		}
	}
	index := LLMsTxt(own)
	for _, p := range Pages() {
		if !strings.Contains(index, own+"/docs/"+p.Slug+".md") {
			t.Errorf("llms.txt lacks %s", p.Slug)
		}
	}
	if !strings.HasPrefix(skills.Lens, "---\nname: lens\ndescription: ") {
		t.Error("the skill needs its frontmatter")
	}
}
