package main

import (
	"context"
	"flag"
	"fmt"
	"strings"
)

func init() {
	commands = []*command{
		{name: "login", summary: "Log in through the browser", run: runLogin,
			flags:    func(fs *flag.FlagSet) { new(loginFlags).flags(fs) },
			examples: "  lens login\n  lens login --no-browser\n  lens login --url https://lens.example.com"},
		{name: "logout", summary: "End the session and delete the local token", run: runLogout},
		{name: "whoami", summary: "Show the account and orgs, or what the token can see", run: runWhoami},
		{name: "query", args: "<LQL | ->", summary: "Run an LQL query", run: runQuery,
			flags: func(fs *flag.FlagSet) { new(queryFlags).flags(fs) },
			examples: `  lens query "['web'] | where level == 'error' | take 20"
  lens query "['web'] | summarize count() by service" --since 24h
  lens query - --ndjson < errors.lql | jq .message`},
		{name: "tail", args: "<dataset>", summary: "Follow new events live", run: runTail,
			flags:    func(fs *flag.FlagSet) { new(tailFlags).flags(fs) },
			examples: "  lens tail web\n  lens tail web --level warn --service api\n  lens tail web --where 'http.status >= 500'"},
		{name: "patterns", args: "<dataset>", summary: "Group messages into patterns", run: runPatterns,
			flags:    func(fs *flag.FlagSet) { new(analyseFlags).flags(fs) },
			examples: "  lens patterns web --where 'level == \"error\"' --since 6h"},
		{name: "compare", args: "<dataset>", summary: "Show what changed against an earlier period", run: runCompare,
			flags:    func(fs *flag.FlagSet) { new(analyseFlags).compareFlags(fs) },
			examples: "  lens compare web --since 15m\n  lens compare web --since 1h --baseline-since now-25h --baseline-until now-24h"},
		{name: "fields", args: "<dataset>", summary: "List the fields of a dataset", run: runFields,
			examples: "  lens fields web"},
		{name: "datasets", args: "[create | delete] [name]", summary: "List, create or delete datasets", run: runDatasets,
			subs:     []string{"list", "create", "delete"},
			flags:    func(fs *flag.FlagSet) { new(datasetFlags).flags(fs) },
			examples: "  lens datasets\n  lens datasets create web --retention 14\n  lens datasets delete web --confirm web"},
		{name: "ingest", args: "<dataset> [file...]", summary: "Send lines from stdin or files", run: runIngest,
			flags: func(fs *flag.FlagSet) { new(ingestFlags).flags(fs) },
			examples: `  ./server 2>&1 | lens ingest web --service api --tee
  lens ingest web old.ndjson
  echo "deploy done" | lens ingest web --level info --field version=1.4.2`},
		{name: "monitors", args: "[list | create | show | test | pause | resume | delete] [id]", summary: "Manage monitors", run: runMonitors,
			subs:  []string{"list", "create", "show", "test", "pause", "resume", "delete"},
			flags: func(fs *flag.FlagSet) { new(monitorFlags).flags(fs) },
			examples: `  lens monitors
  lens monitors create --name "Checkout errors" --when '> 10' \
    --query "['web'] | where service == 'checkout' and level == 'error' | count"`},
		{name: "token", args: "[list | create | revoke] [id]", summary: "Manage API tokens (needs lens login)", run: runToken,
			subs:     []string{"list", "create", "revoke"},
			flags:    func(fs *flag.FlagSet) { new(tokenFlags).flags(fs) },
			examples: "  lens token create --name web --scopes ingest --datasets web\n  lens token create --name agent --scopes query --expires 30"},
		{name: "mcp", args: "install <claude | codex | cursor | vscode>", summary: "Connect an agent to the Lens MCP server", run: runMCP,
			subs:     []string{"install", "url", "claude", "codex", "cursor", "vscode"},
			flags:    func(fs *flag.FlagSet) { new(mcpFlags).flags(fs) },
			examples: "  lens mcp install claude\n  lens mcp install codex --print\n  lens mcp install codex --token-env LENS_TOKEN"},
		{name: "docs", args: "[page]", summary: "Read the docs in the terminal", run: runDocs,
			flags:    func(fs *flag.FlagSet) { new(docsFlags).flags(fs) },
			examples: "  lens docs\n  lens docs query-language"},
		{name: "completion", args: "<bash | zsh | fish>", summary: "Print a shell completion script", run: runCompletion,
			subs: []string{"bash", "zsh", "fish"},
			examples: `  lens completion bash > ~/.local/share/bash-completion/completions/lens
  lens completion zsh > "${fpath[1]}/_lens"
  lens completion fish > ~/.config/fish/completions/lens.fish`},
	}
}

func (c *command) flagNames() []string {
	fs := flag.NewFlagSet(c.name, flag.ContinueOnError)
	if c.flags != nil {
		c.flags(fs)
	}
	names := []string{"--json", "--url", "--org"}
	fs.VisitAll(func(f *flag.Flag) { names = append(names, "--"+f.Name) })
	return names
}

func runCompletion(a *app, _ context.Context, args []string) error {
	if len(args) != 1 {
		return usagef("completion takes bash, zsh or fish")
	}
	var names []string
	for _, c := range commands {
		names = append(names, c.name)
	}
	var b strings.Builder
	switch args[0] {
	case "bash", "zsh":
		// One script for both: zsh runs it through its bash compatibility.
		if args[0] == "zsh" {
			b.WriteString("#compdef lens\nautoload -U +X bashcompinit && bashcompinit\n")
		}
		fmt.Fprintf(&b, "_lens() {\n  local cur=\"${COMP_WORDS[COMP_CWORD]}\" words=\"\"\n  if [ \"$COMP_CWORD\" -eq 1 ]; then\n    words=\"%s help version\"\n  else\n    case \"${COMP_WORDS[1]}\" in\n", strings.Join(names, " "))
		for _, c := range commands {
			fmt.Fprintf(&b, "      %s) words=\"%s\" ;;\n", c.name, strings.Join(append(append([]string{}, c.subs...), c.flagNames()...), " "))
		}
		fmt.Fprintf(&b, "      help) words=\"%s\" ;;\n    esac\n  fi\n  COMPREPLY=($(compgen -W \"$words\" -- \"$cur\"))\n}\ncomplete -o default -F _lens lens\n", strings.Join(names, " "))
	case "fish":
		for _, c := range commands {
			fmt.Fprintf(&b, "complete -c lens -n __fish_use_subcommand -a %s -d '%s'\n", c.name, strings.ReplaceAll(c.summary, "'", `\'`))
			for _, s := range c.subs {
				fmt.Fprintf(&b, "complete -c lens -n '__fish_seen_subcommand_from %s' -a %s\n", c.name, s)
			}
			for _, f := range c.flagNames() {
				fmt.Fprintf(&b, "complete -c lens -n '__fish_seen_subcommand_from %s' -l %s\n", c.name, strings.TrimPrefix(f, "--"))
			}
		}
	default:
		return usagef("completion takes bash, zsh or fish")
	}
	fmt.Fprint(a.out, b.String())
	return nil
}
