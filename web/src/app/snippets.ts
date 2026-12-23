// Copy-paste setup for apps and agents. The same steps, with more words, are in docs/site.
const HOSTED = 'https://lens.yves.computer'

export interface Target {
  origin: string
  token: string
  dataset: string
}

export interface Snippet {
  id: string
  name: string
  docs: string
  /** Label and code, in the order to run them. */
  steps: (t: Target) => [string, string][]
}

const env = (t: Target, export_ = true) =>
  [`LENS_TOKEN=${t.token}`, `LENS_DATASET=${t.dataset}`, ...(t.origin === HOSTED ? [] : [`LENS_URL=${t.origin}`])].map((l) => (export_ ? `export ${l}` : l)).join('\n')

export const APPS: Snippet[] = [
  {
    id: 'curl', name: 'curl', docs: 'http',
    steps: (t) => [['Run this in a terminal', `curl ${t.origin}/v1/ingest/${t.dataset} \\
  -H "Authorization: Bearer ${t.token}" \\
  -H "Content-Type: application/json" \\
  -d '{"level":"info","service":"terminal","message":"hello from curl"}'`]],
  },
  {
    id: 'javascript', name: 'JavaScript', docs: 'javascript',
    steps: (t) => [
      ['Install', `git clone https://github.com/yvescomputer/lens /tmp/lens
(cd /tmp/lens/sdks/javascript && npm ci && npm pack)
mkdir -p vendor && cp /tmp/lens/sdks/javascript/yvescomputer-lens-0.1.0.tgz vendor/
npm install ./vendor/yvescomputer-lens-0.1.0.tgz`],
      ['Set the environment, for example in .env', env(t, false)],
      ['Log', `import { lens } from '@yvescomputer/lens'

lens.info('user signed in', { user_id: 42 })`],
    ],
  },
  {
    id: 'python', name: 'Python', docs: 'python',
    steps: (t) => [
      ['Install and set the environment', `pip install "lens-logs @ git+https://github.com/yvescomputer/lens#subdirectory=sdks/python"
${env(t)}`],
      ['Log', `import logging, lens_logs

lens_logs.configure(service="api")
logging.getLogger(__name__).info("user signed in", extra={"user_id": 42})`],
    ],
  },
  {
    id: 'go', name: 'Go', docs: 'go',
    steps: (t) => [
      ['Install and set the environment', `go get github.com/yvescomputer/lens/sdks/go
${env(t)}`],
      ['Log', `log := lens.New(lens.Config{Service: "api"})
defer log.Close()

slog.SetDefault(slog.New(log.Handler()))
slog.Info("user signed in", "user_id", 42)`],
    ],
  },
  {
    id: 'otel', name: 'OpenTelemetry', docs: 'opentelemetry',
    steps: (t) => [['Set these for any OpenTelemetry SDK', `OTEL_SERVICE_NAME=api
OTEL_EXPORTER_OTLP_ENDPOINT=${t.origin}
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer%20${t.token},X-Lens-Dataset=${t.dataset}"
OTEL_METRICS_EXPORTER=none`]],
  },
  {
    id: 'pipe', name: 'Any program', docs: 'cli',
    steps: (t) => [
      ['Install the command line client and set the environment', `go install github.com/yvescomputer/lens/cmd/lens@latest
${env(t)}`],
      ['Pipe the output', `./server 2>&1 | lens ingest ${t.dataset} --service api --tee`],
    ],
  },
]

/** `token` is empty for the browser sign-in, which is the normal way. */
export const AGENTS: Snippet[] = [
  {
    id: 'claude-code', name: 'Claude Code', docs: 'agents',
    steps: ({ origin, token }) => token
      ? [['Set the token where Claude Code starts', `export LENS_TOKEN=${token}`], ['Add the server', `claude mcp add --transport http --scope user lens ${origin}/mcp \\
  --header 'Authorization: Bearer \${LENS_TOKEN}'`]]
      : [['Run this in a terminal. It opens the browser to sign in', `claude mcp add --transport http --scope user lens ${origin}/mcp
claude mcp login lens`]],
  },
  {
    id: 'claude', name: 'Claude', docs: 'agents',
    steps: ({ origin }) => [['In Claude, open Customize, Connectors, Add custom connector, and enter this address. Then press Connect', `${origin}/mcp`]],
  },
  {
    id: 'codex', name: 'Codex', docs: 'agents',
    steps: ({ origin, token }) => token
      ? [['Set the token where Codex starts', `export LENS_TOKEN=${token}`], ['Add the server', `codex mcp add lens --url ${origin}/mcp --bearer-token-env-var LENS_TOKEN`]]
      : [['Run this in a terminal. It opens the browser to sign in', `codex mcp add lens --url ${origin}/mcp
codex mcp login lens`]],
  },
  {
    id: 'cursor', name: 'Cursor', docs: 'agents',
    steps: ({ origin, token }) => [
      ...(token ? [['Set the token where Cursor starts', `export LENS_TOKEN=${token}`] as [string, string]] : []),
      ['Add this to ~/.cursor/mcp.json, then connect lens in the MCP settings', JSON.stringify({ mcpServers: { lens: { url: `${origin}/mcp`, ...(token ? { headers: { Authorization: 'Bearer ${env:LENS_TOKEN}' } } : {}) } } }, null, 2)],
    ],
  },
  {
    id: 'vscode', name: 'VS Code', docs: 'agents',
    steps: ({ origin }) => [['Run this in a terminal, then start the server with the command MCP: List Servers', `code --add-mcp '${JSON.stringify({ name: 'lens', type: 'http', url: `${origin}/mcp` })}'`]],
  },
  {
    id: 'other', name: 'Other', docs: 'agents',
    steps: ({ origin, token }) => [['Any MCP client over streamable HTTP. Sign in with OAuth, or send a token as a header', `${origin}/mcp${token ? `\nAuthorization: Bearer ${token}` : ''}`]],
  },
]
export const NO_TOKEN = new Set(['claude', 'vscode'])
