package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type mcpFlags struct {
	print    bool
	tokenEnv string
}

func (f *mcpFlags) flags(fs *flag.FlagSet) {
	fs.BoolVar(&f.print, "print", false, "show what would be done and change nothing")
	fs.StringVar(&f.tokenEnv, "token-env", "", "read an API token from this environment `variable` instead of signing in through the browser")
}

// mcpPlan is how one agent learns about the server: a command to run, or an entry in a JSON file.
type mcpPlan struct {
	command []string
	file    string
	entry   map[string]any
	after   string
}

func planMCP(target, server, home, tokenEnv string) (mcpPlan, error) {
	switch target {
	case "claude":
		p := mcpPlan{command: []string{"claude", "mcp", "add", "--transport", "http", "--scope", "user", "lens", server},
			after: "Sign in with: claude mcp login lens"}
		if tokenEnv != "" {
			p.command = append(p.command, "--header", "Authorization: Bearer ${"+tokenEnv+"}")
			p.after = "Claude Code reads the token from $" + tokenEnv + " when it starts."
		}
		return p, nil
	case "codex":
		p := mcpPlan{command: []string{"codex", "mcp", "add", "lens", "--url", server},
			after: "If Codex did not open the browser, sign in with: codex mcp login lens"}
		if tokenEnv != "" {
			p.command = append(p.command, "--bearer-token-env-var", tokenEnv)
			p.after = "Codex reads the token from $" + tokenEnv + " when it starts."
		}
		return p, nil
	case "cursor":
		entry := map[string]any{"url": server}
		p := mcpPlan{file: filepath.Join(home, ".cursor", "mcp.json"), entry: entry,
			after: "Open Cursor's MCP settings and connect lens. In the terminal: cursor-agent mcp login lens"}
		if tokenEnv != "" {
			entry["headers"] = map[string]any{"Authorization": "Bearer ${env:" + tokenEnv + "}"}
			p.after = "Cursor reads the token from $" + tokenEnv + " when it starts."
		}
		return p, nil
	case "vscode":
		if tokenEnv != "" {
			return mcpPlan{}, usagef("VS Code signs in through the browser. Run this without --token-env")
		}
		entry, _ := json.Marshal(struct {
			Name string `json:"name"`
			Type string `json:"type"`
			URL  string `json:"url"`
		}{"lens", "http", server})
		return mcpPlan{command: []string{"code", "--add-mcp", string(entry)},
			after: "Start the server in VS Code with the command MCP: List Servers. It opens the browser to sign in."}, nil
	}
	return mcpPlan{}, usagef("lens mcp install knows claude, codex, cursor and vscode, not %q", target)
}

func runMCP(a *app, ctx context.Context, args []string) error {
	var f mcpFlags
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	f.flags(fs)
	pos, err := a.parse(fs, args)
	if err != nil {
		return err
	}
	server := a.url + "/mcp"
	if len(pos) == 0 || (len(pos) == 1 && pos[0] == "url") {
		return a.done(map[string]any{"url": server}, server)
	}
	if len(pos) != 2 || pos[0] != "install" {
		return usagef("use lens mcp install claude, codex, cursor or vscode")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	plan, err := planMCP(pos[1], server, home, f.tokenEnv)
	if err != nil {
		return err
	}
	if plan.file != "" {
		entry, _ := json.MarshalIndent(map[string]any{"mcpServers": map[string]any{"lens": plan.entry}}, "", "  ")
		if f.print {
			fmt.Fprintf(a.out, "# %s\n%s\n", plan.file, entry)
			return nil
		}
		if err := mergeMCP(plan.file, plan.entry); err != nil {
			return err
		}
		fmt.Fprintf(a.out, "Added lens to %s\n%s\n", plan.file, plan.after)
		return nil
	}
	line := shellJoin(plan.command)
	if f.print {
		fmt.Fprintln(a.out, line)
		return nil
	}
	bin, err := exec.LookPath(plan.command[0])
	if err != nil {
		return fmt.Errorf("%s is not installed or not on PATH. Run this where it is: %s", plan.command[0], line)
	}
	fmt.Fprintln(a.err, a.style(a.errTTY, dim, "$ "+line))
	cmd := exec.CommandContext(ctx, bin, plan.command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = a.in, a.out, a.err
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed: %w", plan.command[0], err)
	}
	fmt.Fprintln(a.out, plan.after)
	return nil
}

// mergeMCP adds the lens entry to an mcpServers file and leaves everything else in place.
func mergeMCP(path string, entry map[string]any) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real // people keep this file in a dotfiles repo
	}
	doc := map[string]any{}
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(strings.TrimSpace(string(b))) > 0 {
		if err := json.Unmarshal(b, &doc); err != nil {
			return fmt.Errorf("%s is not plain JSON (%v), so it was left alone. Add the entry by hand: lens mcp install cursor --print", path, err)
		}
	}
	servers, ok := doc["mcpServers"].(map[string]any)
	if !ok {
		if doc["mcpServers"] != nil {
			return fmt.Errorf("mcpServers in %s is not an object, so the file was left alone", path)
		}
		servers = map[string]any{}
	}
	servers["lens"] = entry
	doc["mcpServers"] = servers
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false) // keep & and < in other servers' URLs readable
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return err
	}
	return writePrivate(path, out.Bytes())
}

func shellJoin(args []string) string {
	out := make([]string, len(args))
	for i, s := range args {
		if strings.ContainsAny(s, " \"'$`\\{}&|;<>()*?#~") || s == "" {
			s = "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
		}
		out[i] = s
	}
	return strings.Join(out, " ")
}

type docsFlags struct{ web bool }

func (f *docsFlags) flags(fs *flag.FlagSet) {
	fs.BoolVar(&f.web, "web", false, "open the page in the browser")
}

func runDocs(a *app, ctx context.Context, args []string) error {
	var f docsFlags
	fs := flag.NewFlagSet("docs", flag.ContinueOnError)
	f.flags(fs)
	pos, err := a.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return usagef("docs takes at most one page name")
	}
	path := "/llms.txt"
	if len(pos) == 1 {
		path = "/docs/" + url.PathEscape(strings.TrimSuffix(pos[0], ".md"))
		if !f.web {
			path += ".md"
		}
	} else if f.web {
		path = "/docs"
	}
	if f.web {
		fmt.Fprintln(a.out, a.url+path)
		openBrowser(a.url + path)
		return nil
	}
	a.token = "" // the docs are public
	r, err := a.request(ctx, "GET", path, nil)
	if err != nil {
		return err
	}
	r.Header.Set("Accept", "text/markdown, text/plain")
	res, err := httpClient.Do(r)
	if err != nil {
		return a.netError(err)
	}
	defer res.Body.Close()
	if res.StatusCode == 404 {
		return usagef("there is no docs page %q. List them with lens docs", pos[0])
	}
	if res.StatusCode != 200 {
		return a.apiError(res)
	}
	_, err = io.Copy(a.out, res.Body)
	return err
}
