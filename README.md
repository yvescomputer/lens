<picture>
  <source media="(prefers-color-scheme: dark)" srcset="brand/banner-dark.svg">
  <img src="brand/banner-light.svg" alt="Lens. Logs for you and your agents." width="640">
</picture>

Lens is a log platform for people and their agents. Send JSON from any language, search it with a Kusto-style query language, and let your coding agent investigate over MCP. The server is one Go binary that stores encrypted Parquet files on one disk.

- **Search**: any field, no schema, new events are visible at once. Live tail, message patterns, and "what changed since the deploy".
- **Watch**: dashboards, and monitors that send mail or a webhook.
- **Agents**: an MCP server and a CLI with short answers, errors that say how to fix the call, and log text marked as untrusted.
- **Privacy**: a separate encryption key per organisation, post-quantum key exchange and key wrapping. [What that does and does not mean](docs/site/security.md).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/explore-dark.webp">
  <img src="docs/images/explore-light.webp" alt="Explore: errors and warnings of the last three hours jump at 12:48. One failed payment is open, and its trace shows the call through three services." width="100%">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/dashboard-dark.webp">
  <img src="docs/images/dashboard-light.webp" alt="A dashboard with events by level, the number of errors, the 95th percentile of duration by service and the slowest routes." width="100%">
</picture>

## Quickstart

Create an account at [lens.yves.computer](https://lens.yves.computer) and give the line it shows to your coding agent. The agent adds logging to your project, proves it with a real event, and you watch.

By hand, with a token from **Connect** (if you [run your own server](docs/site/self-hosting.md), put its address in place of ours):

```sh
export LENS_TOKEN=lens_...

curl https://lens.yves.computer/v1/ingest/web \
  -H "Authorization: Bearer $LENS_TOKEN" \
  -d '{"level":"error","service":"checkout","message":"card declined","http":{"status":402}}'
```

Connect an agent:

```sh
claude mcp add --transport http --scope user lens https://lens.yves.computer/mcp
claude mcp login lens
```

And ask it what went wrong. Codex, Cursor, VS Code and others: [Agents](docs/site/agents.md).

From the terminal:

```sh
go install github.com/yvescomputer/lens/cmd/lens@latest
lens login
lens query "['web'] | where level == 'error' | summarize count() by service"
./server 2>&1 | lens ingest web --service api --tee
```

## SDKs

[JavaScript](docs/site/javascript.md), [Python](docs/site/python.md), [Go](docs/site/go.md), [Rust](docs/site/rust.md), [Swift](docs/site/swift.md), [Ruby](docs/site/ruby.md), [Java and Kotlin](docs/site/java.md), [PHP](docs/site/php.md), [.NET](docs/site/dotnet.md), [Elixir](docs/site/elixir.md).

They [behave the same](docs/site/sdks.md): batch, retry, redact secrets, never throw into your app, and plug into the logging library you already use. They are not on the package registries yet. Each page shows how to install from this repository. [OpenTelemetry](docs/site/opentelemetry.md), [Vector](docs/site/vector.md) and [plain HTTP](docs/site/http.md) work too.

## How it works

1. An ingest request is parsed, written to an encrypted write-ahead log and synced to disk before it is answered.
2. New events sit in an in-memory DuckDB table, so queries see them at once.
3. Every minute they move to compressed, encrypted Parquet files per organisation, dataset and day.
4. A query in LQL is parsed, checked and compiled to DuckDB SQL with bound parameters, and can read one dataset only.
5. Accounts, monitors and dashboards live in SQLite. The root key lives in a file outside the data directory.

More: [architecture](docs/ARCHITECTURE.md) and [benchmarks](docs/BENCHMARKS.md).

## Compared with Axiom

| | Lens | Axiom |
|---|---|---|
| Source | public, may run on your machine. [Free for personal projects](LICENSE) | closed, hosted |
| Scale | one machine, with older logs in object storage if you want | built for very large volumes |
| Availability | no replication, no guarantee | operated by a team, SLA as a paid add-on |
| Query language | LQL, a smaller dialect of the same family. No joins or unions | APL, with joins, unions and time series operators |
| Data | logs and traces | logs, traces and metrics |
| Alerts | thresholds, by mail and webhook | also match and anomaly monitors, Slack, PagerDuty, Teams and others |
| Access | 3 roles, 2FA, no SSO | SSO, SCIM and finer roles as paid add-ons |
| Compliance | no certificates, no external audit | SOC 2 Type II, ISO 27001 |
| Price | 5 GB a month free, 100 GB for $14.99, 1,000 GB for $99.99, or your own server | 500 GB a month free, then $25 a month plus usage |

Axiom's column is from its public pages in December 2026. Choose Axiom if you want a hosted service with a large free plan, or someone to be on call for it. Choose Lens if you want to own the data and the code, and one machine is enough. [Migrating](docs/site/migrating-from-axiom.md) takes a changed address and token in most cases.

## Self-hosting

```sh
docker build -t lens .
docker run --rm -v "$PWD/keys:/keys" lens keygen /keys/root.key
```

The [self-hosting guide](docs/site/self-hosting.md) covers the rest: settings, proxy, backup and updates.

## Development

| Path | What |
|---|---|
| `cmd/lensd`, `internal/` | server |
| `cmd/lens` | CLI |
| `web/` | web app |
| `ios/` | iPhone and iPad app |
| `sdks/` | SDKs, all tested against `sdks/conformance` |
| `skills/` | skills for coding agents: `npx skills add yvescomputer/lens` |
| `docs/site/` | user docs, also served at `/docs` |

```sh
make test
```

## Licence

The source is public, but this is not an open source licence. In short:

- Running Lens yourself for personal projects is free.
- Companies need a licence. It is part of the Ultra plan, or write to legal@yves.computer.
- Nobody may resell Lens or offer it as a hosted service.

The [full text](LICENSE) counts. `sdks/` and `skills/` are MIT licensed, so you can put them into anything.

By sending a change you agree to section 5 of the licence.
