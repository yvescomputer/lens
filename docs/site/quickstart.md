---
title: Quickstart
description: Create a token, send the first event and search it. Takes about two minutes.
order: 10
section: Start
---
Lens stores structured logs, lets you search them, and gives your coding agent the same view you have.

## Let your agent do it

Create an account at [lens.yves.computer](https://lens.yves.computer/signup) or [run your own server](/docs/self-hosting). The page that opens has one line for your coding agent:

```text
Set up Lens in this project. Read https://lens.yves.computer/setup/lenst_... and follow it.
```

Paste it into Claude Code, Codex, Cursor or any other agent, in the folder of your project. The agent reads your code, adds logging, starts the app, causes one real event and reads it back. It can also create a monitor and a dashboard. You watch every step on the page, and it ends with three questions about your app that you can run with a click.

The link works once and for 30 minutes. The agent gets a token that only sends logs, and one of its own that ends after two hours.

The rest of this page does the same by hand.

## 1. Get a token

Open **Settings, API tokens** and create a token with the scopes `ingest` and `query`. It starts with `lens_` and is shown once.

```sh
export LENS_TOKEN=lens_...
```

## 2. Send an event

```sh
curl https://lens.yves.computer/v1/ingest/web \
  -H "Authorization: Bearer $LENS_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"level":"error","service":"checkout","message":"card declined","http":{"status":402},"duration_ms":183}'
```

```json
{"failed":0,"failures":[],"ingested":1}
```

`web` is the dataset. It did not exist, so Lens created it. When the answer arrives, the event is on disk and can be searched.

## 3. Search it

In the web app, or over HTTP:

```sh
curl https://lens.yves.computer/v1/query \
  -H "Authorization: Bearer $LENS_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"query":"['\''web'\''] | where http.status >= 400 | project _time, service, message","start":"now-1h","format":"markdown"}'
```

Nested fields are searched by their path, like `http.status`. There is no schema to define. The [query language](/docs/query-language) is a dialect of Kusto (KQL) and Axiom's APL.

## 4. Send logs from your app

Pick your language: [JavaScript](/docs/javascript), [Python](/docs/python), [Go](/docs/go), [Rust](/docs/rust), [Swift](/docs/swift), [Ruby](/docs/ruby), [Java](/docs/java), [PHP](/docs/php), [.NET](/docs/dotnet), [Elixir](/docs/elixir).

Without an SDK, use [plain HTTP](/docs/http), [OpenTelemetry](/docs/opentelemetry), [Vector](/docs/vector), or pipe the output of any program:

```sh
./server 2>&1 | lens ingest web --service api --tee
```

`lens` is the [command line client](/docs/cli).

## 5. Connect your agent

```sh
claude mcp add --transport http --scope user lens https://lens.yves.computer/mcp
claude mcp login lens
```

Then ask: "What went wrong in the last hour? Use Lens." Other agents are set up the same way, see [Agents](/docs/agents).
