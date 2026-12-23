---
title: Command line
description: Query, tail and send logs from the terminal with the lens command.
order: 30
section: Start
---
## Install

`lens` is one static binary for Linux and macOS, `amd64` or `arm64`:

```sh
curl -fsSL https://github.com/yvescomputer/lens/releases/latest/download/lens_linux_amd64.tar.gz | tar -xz lens
sudo mv lens /usr/local/bin/
```

For macOS on Apple silicon take `lens_darwin_arm64.tar.gz`. The checksums are in `SHA256SUMS` of the [release](https://github.com/yvescomputer/lens/releases). With Go 1.27 or newer you can also build it:

```sh
go install github.com/yvescomputer/lens/cmd/lens@latest
```

## Log in

```sh
lens login
```

This opens the browser, shows a code to compare, and stores a session in `lens/credentials.json` in your config directory (`~/.config` on Linux, `~/Library/Application Support` on macOS), readable only by you. On a remote machine use `lens login --no-browser` and open the address on another device.

For your own server, add its address once: `lens login --url https://lens.example.com`.

In CI, set `LENS_TOKEN` to an API token instead. It wins over the stored session.

| Variable | Meaning |
|---|---|
| `LENS_TOKEN` | API token |
| `LENS_URL` | server, default `lens.yves.computer`, or the one you logged in to |
| `LENS_ORG` | organisation id, if you belong to more than one |
| `NO_COLOR` | turns colors off |

## Search

```sh
lens query "['web'] | where level == 'error' | take 20"
lens query "['web'] | summarize count() by service" --since 24h
lens tail web --level warn --service api
lens tail web --where 'http.status >= 500'
lens patterns web --where 'level == "error"' --since 6h
lens compare web --since 15m
lens fields web
lens datasets
```

Times are `15m`, `2h`, `7d`, `now-1h` or RFC 3339. `lens query -` reads the query from stdin.

## Send

`lens ingest` reads lines from stdin or from files. A line that is a JSON object is sent as it is. Any other line becomes the `message` of an event.

```sh
./server 2>&1 | lens ingest web --service api --tee
lens ingest web old.ndjson
echo "deploy done" | lens ingest web --level info --field version=1.4.2
```

- `--tee` also prints the input, so the program looks the same as before.
- Batches go out every second, or at 500 events or 1 MB, compressed. Failed batches are tried again up to 5 times.
- If Lens refuses the data for good, `lens` says so once and keeps reading, so your program is never stopped by a broken pipe.

## Manage

```sh
lens monitors create --name "Checkout errors" --when '> 10' \
  --query "['web'] | where service == 'checkout' and level == 'error' | count"
lens monitors pause mon_...
lens datasets create web --retention 14
lens token create --name ci --scopes ingest --datasets web
lens mcp install claude
```

`lens help <command>` shows every flag.

## Scripts

Output is a table on a terminal and JSON when piped, or with `--json`. The JSON is the answer of the [HTTP API](/docs/api) and only gains fields. `lens query --ndjson` prints one object per row, and `lens tail` prints one event per line:

```sh
lens query "['web'] | where level == 'error'" --ndjson | jq -r .message
```

With `--json`, errors are JSON on stderr: `{"error":{"code","message","hint"}}`.

| Exit code | Meaning |
|---|---|
| 0 | done |
| 1 | network trouble, server failure or a local error |
| 2 | wrong command, flag or argument |
| 3 | not logged in, or not allowed |
| 4 | the server rejected the request, for example a wrong query or an unknown dataset |
| 5 | rate limit, quota or another limit |
| 130 | interrupted |

## Completion

```sh
lens completion bash > ~/.local/share/bash-completion/completions/lens
lens completion zsh > "${fpath[1]}/_lens"
lens completion fish > ~/.config/fish/completions/lens.fish
```
