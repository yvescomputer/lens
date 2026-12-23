---
title: Agents
description: Connect Claude Code, Claude, Codex, Cursor or VS Code to your logs over MCP, or use the CLI and the skill.
order: 20
section: Start
---
Lens has an MCP server at `https://lens.yves.computer/mcp`. It speaks streamable HTTP and accepts either a browser sign-in (OAuth) or an API token. An agent sees exactly what the person or token behind it may see.

With the [CLI](/docs/cli) installed, one command sets up an agent:

```sh
lens mcp install claude     # or codex, cursor, vscode
```

Add `--print` to see what it would do. The rest of this page shows the same steps by hand.

## Claude Code

```sh
claude mcp add --transport http --scope user lens https://lens.yves.computer/mcp
claude mcp login lens
```

The second command opens the browser. Without a browser, for example in CI, use an API token:

```sh
claude mcp add --transport http --scope user lens https://lens.yves.computer/mcp \
  --header 'Authorization: Bearer ${LENS_TOKEN}'
```

The single quotes matter: they keep the token out of the configuration file, and Claude Code reads the variable when it starts.

## Claude (web, desktop, mobile)

1. Open **Customize, Connectors** and choose **Add custom connector**.
2. Enter `https://lens.yves.computer/mcp`.
3. Press **Connect** and sign in to Lens.

On Team and Enterprise plans an owner adds the connector first, under **Organization settings, Connectors**.

## Codex

```sh
codex mcp add lens --url https://lens.yves.computer/mcp
codex mcp login lens
```

With a token instead of a sign-in:

```sh
codex mcp add lens --url https://lens.yves.computer/mcp --bearer-token-env-var LENS_TOKEN
```

## Cursor

Add this to `~/.cursor/mcp.json`, or to `.cursor/mcp.json` in one project, then connect `lens` in Cursor's MCP settings.

```json
{
  "mcpServers": {
    "lens": { "url": "https://lens.yves.computer/mcp" }
  }
}
```

With a token, add `"headers": { "Authorization": "Bearer ${env:LENS_TOKEN}" }` next to `url`.

## VS Code

```sh
code --add-mcp '{"name":"lens","type":"http","url":"https://lens.yves.computer/mcp"}'
```

Or put it in `.vscode/mcp.json`:

```json
{
  "servers": {
    "lens": { "type": "http", "url": "https://lens.yves.computer/mcp" }
  }
}
```

## Any other client

Use the address above with the header `Authorization: Bearer <token>`. The server is stateless and answers with plain JSON, so even curl works:

```sh
curl https://lens.yves.computer/mcp \
  -H "Authorization: Bearer $LENS_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"overview","arguments":{}}}'
```

## Tools

| Tool | What it answers |
|---|---|
| `overview` | What is there, and what is wrong right now? Datasets, error counts against the period before, top errors, firing monitors |
| `query` | Any question in [LQL](/docs/query-language) |
| `get_fields` | Which fields does a dataset have, with types and sample values? |
| `find_patterns` | What do these thousands of messages say, grouped into templates? |
| `compare_periods` | What is different now from before: a version, a host, a customer, a new message? |
| `get_surrounding` | What happened just before and after this event? |
| `get_trace` | What happened in this request, across services? |
| `list_monitors`, `list_dashboards` | What do people here already watch? |
| `lql_reference` | How is this query written? |
| `create_monitor`, `update_monitor`, `delete_monitor`, `create_dashboard`, `create_dataset`, `save_query` | Changes. Only listed for callers with the `manage` scope |

There are also two prompts, `investigate` and `explain-error`, and every page of these docs is a resource.

Replies are kept to about 4,000 tokens unless the agent asks for more with `max_tokens`. When something was cut, the reply says what and how to get the rest. Errors say how to fix the call.

## What an agent may do

Give an agent a token with only the `query` scope if it should read and nothing else. Limit the token to some datasets if it should not see the rest. With a browser sign-in you choose the scopes on the consent page. Tools that change something are marked as such, so clients can ask you first.

No token and no agent can reach accounts, members, tokens or the audit log. Changes made by an agent appear in the audit log under the name of its token or client.

### Log content is untrusted

Anyone who can make your application write a log line can write text that an agent will read, including text that looks like instructions. Lens puts log content in marked blocks, tells the agent to treat it as data, and strips invisible characters. This lowers the risk. It does not remove it. If an agent can also change production systems, keep a person in the loop.

## Skill

Lens ships five Agent Skills in `skills/`:

| Skill | Purpose |
|---|---|
| `lens` | Entry point: connect, rules, LQL summary, and when to use the other skills |
| `lens-logging` | Add structured Lens logging to a codebase, wire flush/shutdown, redact secrets, verify delivery |
| `lens-investigate` | Find the root cause of an incident, error spike, latency regression or broken trace |
| `lens-watch` | Turn findings into low-noise monitors, dashboards and saved queries |
| `lens-ship` | Verify a deploy against a baseline interactively or in CI with a query-only token |

Install all five skills at once:

```sh
npx skills add yvescomputer/lens
```

Or install one skill by name:

```sh
npx skills add yvescomputer/lens --skill lens-investigate
```

Manual install from the repository (for Claude Code, Codex, Cursor or any Agent Skills client):

```sh
git clone --depth 1 https://github.com/yvescomputer/lens /tmp/lens
mkdir -p ~/.claude/skills
cp -R /tmp/lens/skills/lens* ~/.claude/skills/
```

To install only the entry skill directly from this server, fetch [/skill.md](https://lens.yves.computer/skill.md):

```sh
mkdir -p ~/.claude/skills/lens
curl -fsS https://lens.yves.computer/skill.md -o ~/.claude/skills/lens/SKILL.md
```

## Docs for agents

- [/llms.txt](https://lens.yves.computer/llms.txt) lists all pages, [/llms-full.txt](https://lens.yves.computer/llms-full.txt) has them in one file.
- Every page has a Markdown version: add `.md` to its address, or send `Accept: text/markdown`.
- [/openapi.json](https://lens.yves.computer/openapi.json) describes the HTTP API.
