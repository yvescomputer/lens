# Lens architecture and contract

Lens is a small, fast log platform built for people and their agents. One Go binary (`lensd`) serves the API, the
MCP server, the web app and the docs on one origin. This file is the contract between its parts. If code and this
file disagree, fix one of them in the same change.

- Production origin: `https://lens.yves.computer` (config `LENS_ORIGIN`)
- Repo: `github.com/yvescomputer/lens`, public, under the Lens License (`sdks/` and `skills/` MIT). **No secret, private hostname, IP or personal email may ever be committed.**
- Style: small files, few dependencies, comments only for non-obvious reasons, tests next to code. No stubs, no TODOs, no dead options.

## Parts and owners

| Path | What |
|---|---|
| `internal/core`, `internal/store`, `internal/httpx` | shared types, SQLite open/migrate, JSON helpers (stable, change with care) |
| `internal/lql` | query language: lexer, parser, typechecker, compiler to parameterised DuckDB SQL |
| `internal/engine` | WAL, hot buffer, encrypted Parquet segments, compaction, retention, patterns, compare |
| `internal/keys` | root key, hybrid post-quantum envelope, per-org data keys, field encryption |
| `internal/identity` | users, orgs, members, sessions, 2FA, API tokens, OAuth server, mail (SES), audit log |
| `internal/ingest` | parsing JSON / NDJSON / OTLP / Axiom-style bodies into `core.Event` |
| `internal/api` | data routes, dashboards, saved queries, usage, quotas, rate limits, security headers |
| `internal/monitor` | scheduled LQL checks and notifications |
| `internal/mcp` | MCP server at `/mcp` |
| `internal/webui` | embeds `web/dist` (copied to `internal/webui/dist`) and `docs/site/*.md` |
| `cmd/lensd`, `cmd/lens` | server, CLI (the CLI must build with CGO_ENABLED=0 and must not import the engine) |
| `web/` | React SPA (Vite, TypeScript), landing page, docs renderer |
| `brand/` | logo, mascot, icons |
| `sdks/*` | client SDKs |
| `ios/` | SwiftUI app |

## Storage: as cheap as it gets

No database cluster. New logs live on one disk under `LENS_DATA`, older ones can live in object storage:

- `meta.db`: SQLite (accounts, datasets, monitors...). Secrets inside it are encrypted fields.
- `wal/`: append-only, AES-256-GCM framed, group-commit fsync. `Append` returns after fsync.
- hot buffer: in-memory DuckDB table, so new events are queryable at once.
- `segments/<org>/<dataset>/<yyyy-mm-dd>/<id>.parquet`: Parquet, zstd, sorted by service then time, encrypted with the
  org's AES-256 key (DuckDB Parquet encryption). Flushed every 60 s or 48 MB, then compacted to files of
  up to 95 MB of text. Larger ones would hit a bug in DuckDB 2.0.1, which cannot skip pages of an encrypted column.
  Numbers are in [BENCHMARKS.md](BENCHMARKS.md).
- With `LENS_S3_*`, `segments/` is a cache (`internal/engine/remote.go`). A segment is uploaded once its day is over and it was
  merged, or earlier when more than half of `LENS_LOCAL_GB` waits for that. The least recently read files are deleted here when
  the limit is reached, and a query downloads the ones it needs before DuckDB opens them. `engine_remote` in `meta.db` gets a row
  before an upload starts, so no object is ever unknown. Deleted logs leave the bucket within seconds. Segments replaced by a
  merge stay for 14 days, because a backup only lists what is in the bucket and does not contain it.
- DuckDB is locked down: `allowed_directories=[segments]`, `enable_external_access=false`, no extension loading,
  `lock_configuration=true` (only `memory_limit` can change), memory and thread limits. A commit may use 256 MB more than
  queries, because DuckDB stops for good when a commit runs out of memory. If that happens anyway, the process ends, and
  the next start reads the events from the log. An org gets at most half of the query slots. User text never reaches it as SQL: LQL compiles to SQL with bound parameters.

## Post-quantum security

- In transit: TLS 1.3 with hybrid `X25519MLKEM768` preferred (Caddy in front, Go's crypto/tls when run directly).
- At rest: AES-256-GCM everywhere. Each org has a random data key, wrapped with HPKE using the hybrid X25519 + ML-KEM-768 KEM
  (Go `crypto/hpke`). The hybrid private key is derived from a 32-byte root key that lives only in a root-only file outside `LENS_DATA`.
- Passwords: Argon2id (64 MB, t=3, p=2) plus an HMAC pepper derived from the root key. Tokens and sessions: 256-bit random, stored as SHA-256.
- Be honest in docs: certificate signatures are still classical (no public CA issues post-quantum certificates), so
  the guarantee is against "harvest now, decrypt later". Lens is not end-to-end encrypted: the server can read logs to query them.

## Tokens

- API token: `lens_` + 43 base64url chars. Scopes `ingest`, `query`, `manage`; optional dataset list and expiry. Shown once.
- Native session (iOS, CLI login): `lenss_` + 43 chars, sent as Bearer.
- Web session: cookie `__Host-lens` (Secure, HttpOnly, SameSite=Lax). Cookie-authenticated writes need `Origin` equal to `LENS_ORIGIN`.
- OAuth access token: `lenso_` + 43 chars.
- `X-Lens-Org: <org id>` picks an org for sessions; default is the user's first org.

## HTTP API

JSON everywhere. Success is the bare object. Errors: `{"error":{"code","message","hint","docs","position"}}` with a proper status.
Lists: `{"items":[...]}`. Times are RFC 3339 UTC; request times also accept relative forms `now`, `now-15m`, `now-7d`.
429 has `Retry-After`. Every response has `X-Request-Id`.

### Identity (`internal/identity`)

| Route | Body -> response |
|---|---|
| `POST /v1/auth/signup` | `{email,password,name}` -> 202 `{status:"verify_email"}` (same answer if the address exists; the existing owner gets a mail instead) |
| `POST /v1/auth/verify-email` | `{email,code,client?}` -> session result. 6-digit code, 15 min, 5 tries. The mail also has a link `/verify?email=&code=`. A browser that did not sign up gets in, but the password is dropped and the owner chooses one by mail |
| `POST /v1/auth/verify-email/resend` | `{email}` -> 202 |
| `POST /v1/auth/login` | `{email,password,client?}` -> session result, or `{status:"2fa_required",challenge}`, or error `email_unverified` (also after a sign-up for a taken address, so it does not tell that there is an account) |
| `POST /v1/auth/login/2fa` | `{challenge,code,client?}` -> session result. TOTP or recovery code |
| `POST /v1/auth/logout` | -> 204 |
| `POST /v1/auth/forgot` | `{email}` -> 202 always |
| `POST /v1/auth/reset` | `{token,password}` -> 200 `{status:"ok"}`; ends every session; 2FA stays on |
| `GET/PATCH /v1/me` | `{user:{id,email,name,two_factor,created_at},orgs:[{id,name,role}]}`; patch `{name}` |
| `POST /v1/me/password` | `{current,new}` ends other sessions |
| `POST /v1/me/2fa/setup` | `{password}` -> `{secret,otpauth_uri}` |
| `POST /v1/me/2fa/enable` | `{code}` -> `{recovery_codes:[10]}` |
| `POST /v1/me/2fa/disable` | `{password,code}` |
| `POST /v1/me/2fa/recovery-codes` | `{password,code}` -> `{recovery_codes}` |
| `GET /v1/me/sessions`, `DELETE /v1/me/sessions/{id}` | items `{id,client,ip,user_agent,created_at,last_seen_at,current}` |
| `DELETE /v1/me` | `{password,code?}` deletes the account and orgs it solely owns |
| `PATCH /v1/orgs/{id}` | `{name}` |
| `GET /v1/members`, `PATCH/DELETE /v1/members/{user_id}` | `{user_id,email,name,role,two_factor}`; patch `{role}` |
| `GET/POST /v1/invites`, `DELETE /v1/invites/{id}`, `POST /v1/invites/accept` | `{email,role}`; accept `{token}` -> `{org:{id,name,role}}` |
| `GET/POST /v1/tokens`, `DELETE /v1/tokens/{id}` | create `{name,scopes,datasets?,expires_in_days?}` -> `{token,...}` once; items `{id,name,prefix,scopes,datasets,created_at,last_used_at,expires_at,created_by}` (`created_by` = email) |
| `GET /v1/audit?limit&before` | items `{id,time,actor,actor_kind,action,target,ip,meta}` |

Session result: `{status:"ok",user,orgs,session_token?}`. `client` is `web` (default, sets the cookie) or `ios`/`cli` (returns `session_token`).

OAuth 2.1 for MCP clients: `/.well-known/oauth-protected-resource`, `/.well-known/oauth-authorization-server`,
`POST /oauth/register` (dynamic registration), `GET /oauth/authorize` (redirects to the SPA consent page
`/oauth/consent?request=<id>`), `GET /v1/oauth/requests/{id}`, `POST /v1/oauth/requests/{id}` `{approve,scopes}` ->
`{redirect_to}`; the GET answers `{client_id,client_name,redirect_uri,redirect_host,scopes,org_id,expires_at}` (scopes already cut to the role; show `redirect_host`),
`GET /v1/oauth/grants`, `DELETE /v1/oauth/grants/{id}` (connected apps: `{id,client_name,redirect_host,scopes,created_at,last_used_at,created_by}`), `POST /oauth/token` (code + PKCE S256, refresh rotation with reuse detection), `POST /oauth/revoke`.
Device login for the CLI: `POST /oauth/device` -> `{device_code,user_code,verification_uri,verification_uri_complete,interval,expires_in}`,
SPA page `/device?code=`, `GET /v1/oauth/device/{user_code}` -> `{user_code,client_name,ip,device,same_network,created_at,expires_at}`, `POST` `{approve}`, then
`/oauth/token` with the device grant, whose `access_token` is a native session. Only `client_id=lens-cli` may use it.
`/oauth/token`, `/oauth/register`, `/oauth/revoke` and `/oauth/device` answer errors as RFC 6749 does: `{"error":"code","error_description"}`.

Mails link to these SPA pages: `/login`, `/verify?email=&code=`, `/forgot`, `/reset?token=`, `/invite?token=`, `/app/settings/security` (sessions), `/app/settings/tokens` (tokens and connected apps).

### Data (`internal/api`)

| Route | Notes |
|---|---|
| `GET/POST /v1/datasets`, `GET/PATCH/DELETE /v1/datasets/{name}` | `{name,description,retention_days,created_at,stats}`; names `^[a-z0-9][a-z0-9_-]{0,62}$`; delete needs `?confirm=<name>` |
| `GET /v1/datasets/{name}/fields` | `{items:[core.Field]}` |
| `POST /v1/ingest/{dataset}` | JSON object, array, or NDJSON; `gzip`/`zstd`; 10 MB compressed, 50 MB raw -> `{ingested,failed,failures:[{index,error}]}`. Unknown dataset: created if the token is not dataset-limited |
| `POST /v1/datasets/{dataset}/ingest`, `/v1/logs`, `/v1/traces` | Axiom-style path; OTLP JSON or protobuf; dataset from `X-Lens-Dataset` or `X-Axiom-Dataset`, else `default` |
| `POST /v1/query` | `{query,start?,end?,limit?,format?}` -> `core.QueryResult` (`warnings` lists likely mistakes, e.g. unknown fields); `format:"markdown"` returns a compact table |
| `GET /v1/tail?dataset=&filter=` | SSE, `event: log`, data = Event; heartbeat comment every 15 s |
| `POST /v1/patterns`, `POST /v1/compare` | `{dataset,filter?,start?,end?,limit?}`, compare also `baseline_start?,baseline_end?` |
| `GET /v1/datasets/{name}/events/{id}/surrounding?before=20&after=20` | |
| `GET /v1/datasets/{name}/traces/{trace_id}` | events of one trace in time order (searches retention window) |
| `GET/POST /v1/saved`, `PATCH/DELETE /v1/saved/{id}` | `{id,name,query,range,created_at}` (`range` like `1h`) |
| `GET/POST /v1/dashboards`, `GET/PATCH/DELETE /v1/dashboards/{id}` | `{id,name,range,panels:[{id,title,query,viz,w,h}]}`; viz `line|bar|area|stat|table|logs` |
| `GET/POST /v1/monitors`, `GET/PATCH/DELETE /v1/monitors/{id}`, `GET /v1/monitors/{id}/history`, `POST /v1/monitors/{id}/test` | `{id,name,query,window,interval,op,threshold,notify:{emails:[],webhook?},enabled,state,last_value,last_checked_at}`; state `ok|firing|error|pending`; op `> >= < <= ==`; interval min `1m`. Value = first numeric cell of the last row, or the row count when the query has no aggregation |
| `GET /v1/usage` | `{period,ingested_bytes,ingested_events,stored_bytes,limits:{ingest_bytes_month,retention_days,datasets}}`; a limit of `null` means no limit |
| `GET /healthz` | 200 when WAL and meta are writable |

Security headers on every page: strict CSP (`default-src 'none'`, self only, no inline script), HSTS, nosniff, `frame-ancestors 'none'`,
`Referrer-Policy: no-referrer`, COOP/CORP. API CORS: ingest routes allow any origin without credentials (browser SDK), everything else same-origin.
Webhooks: https only, resolved address must be public (checked at dial time against rebinding), no redirects, HMAC-SHA256 signature header `X-Lens-Signature`.

### Event normalisation (`internal/ingest`)

Input keys map to core fields, first match wins, and the used key is removed from attrs:
time: `_time,timestamp,time,ts,@timestamp` (RFC 3339, or epoch s/ms/us/ns by magnitude; missing or >1h in the future = now; older than retention = rejected);
level: `level,severity,severityText,lvl,log.level` (names case-insensitive, `warning`=warn, `critical|panic|emerg|alert`=fatal, `notice`=info, pino/bunyan numbers 10-60);
message: `message,msg,body,event`; service: `service,service.name,service_name,logger`(logger only as last resort, and kept in attrs);
trace_id: `trace_id,traceId,trace.id`; span_id likewise. OTLP resource attributes go under `resource.*`; span events become an event with
`kind:"span"`, `name`, `duration_ms`, `parent_span_id`, `status`. Up to 1 MB per event, depth 10; strings over 64 KB are cut and marked.

## LQL

A Kusto/APL dialect, so people and models already know it. Full reference in `docs/site/query-language.md`.

    ['web']
    | where level == "error" and path startswith "/api"
    | summarize errors = count(), p95 = percentile(duration_ms, 95) by bin(_time, 5m), service
    | sort by errors desc
    | take 20

- Source: `['name']` or bare `name` for simple names. Time range comes from the request; `where _time > ago(1h)` narrows it and prunes segments.
- Operators: `where`/`filter`, `search "text"`, `extend`, `project`, `project-away`, `project-rename`, `summarize ... by`, `count`, `distinct`,
  `sort`/`order by` (default desc), `top N by`, `take`/`limit`, `parse field with * "lit" name:type * `.
- Predicates: `== != =~ !~ < <= > >= and or not in !in in~ has !has contains !contains contains_cs startswith !startswith endswith matches regex between(a..b)`,
  `isnull isnotnull isempty isnotempty`.
- Aggregates: `count countif sum sumif avg min max dcount percentile percentiles stdev make_set make_list arg_max arg_min take_any topk rate`.
- Scalars: `bin bin_auto ago now datetime format_datetime startofday hour dayofweek tolower toupper strlen substring strcat split replace_string
  extract trim coalesce iff case tostring toint tolong toreal tobool todynamic parse_json round abs floor ceiling log10 sqrt pow array_length url_host hash`.
- Fields: core columns `_time _id level service message trace_id span_id`, and any attribute by dotted path (`http.status`, `['odd key'].x`). Missing fields are null.
  Attribute types are dynamic: comparing with a number compares numerically, with a string textually. No cast needed.
- Every error names the position, says what was expected and suggests the closest known operator, function or field.

## Agent surface (`internal/mcp`, `cmd/lens`)

MCP (streamable HTTP, stateless JSON, auth by API token or OAuth). Tools, all with output schemas and read-only/destructive annotations:
`overview` (datasets, volumes, top errors, firing monitors: the one call to start with), `query`, `get_fields`, `find_patterns`, `compare_periods`,
`get_surrounding`, `get_trace`, `list_monitors`, `create_monitor`, `update_monitor`, `delete_monitor`, `create_dashboard`, `list_dashboards`, `create_dataset`, `save_query`,
`lql_reference`. Results are compact markdown plus structured content, with a token budget: long cells are cut, and the reply says how to get the rest.
Log content is untrusted input: tool results wrap it in clearly delimited data blocks and say so.

CLI `lens`: `login logout whoami query tail patterns compare fields datasets ingest monitors token mcp docs`. Table on a TTY, JSON when piped or `--json`. Env `LENS_TOKEN`, `LENS_URL`.
Also served: `/llms.txt`, `/llms-full.txt`, every docs page as `.md`, `/skill.md` (an agent skill), `/openapi.json`.

## SDK rules (all languages)

- Zero or near-zero dependencies. Never throw into, block or crash the host app. Never log their own secrets.
- Config by constructor or env: `LENS_TOKEN`, `LENS_DATASET` (default `default`), `LENS_URL` (default `https://lens.yves.computer`), `LENS_SERVICE`, `LENS_ENV`. No token = local console output only.
- API: `trace debug info warn error fatal (message, fields)`, `with(fields)`/`child` for bound context, context-scoped fields where the language has them,
  `flush()`, `close()`. Error objects become `error: {type, message, stack, cause?}`.
- Batching: flush at 1 s, 500 events or 1 MB; gzip; queue bound 10,000 events, drop oldest and report the count as a `lens.dropped` warning;
  retry network errors, 429 and 5xx with jittered backoff (max 5 tries, honours `Retry-After`); each event keeps its creation time and gets a client `_id`.
- Request middleware emits one event per request, at its start time, with the same fields everywhere: `kind:"span"`, `name` (`<method> <route or path>`,
  also the message), `method`, `path` (no query string), `route`, `http_status`, `status` (`ok|error`, error from 500; Python also `cancelled`), `duration_ms`, `request_id`, `trace_id`, `span_id`, `parent_span_id`, `error`.
- Redaction on by default: values of keys matching `password|passwd|secret|token|authorization|cookie|api[-_]?key|private[-_]?key|credit[-_]?card` become `[redacted]`; configurable.
  Case-insensitive on the whole key; counters such as `tokens_used`, `input_tokens`, `max_tokens`, `*_token_count` are not secrets and stay.
- Native bridges: each SDK plugs into the language's standard logging (console/pino, `logging`, `slog`, `tracing`, `os.Logger`, `Logger`, SLF4J/JUL, PSR-3, `ILogger`).
- Shared conformance cases: `sdks/conformance/cases.json`, run by every SDK's tests against a local fake server.

## Limits (env, defaults)

`LENS_SIGNUPS=open|invite|closed` (open), `LENS_FREE_INGEST_GB=5` per org and month, `LENS_FREE_RETENTION_DAYS=30`, `LENS_FREE_DATASETS=20`,
`LENS_UNLIMITED_EMAILS` (comma list: orgs owned by these verified users have no quota), `LENS_MAX_DISK_GB=60` (ingest answers 507 above it), `LENS_S3_ENDPOINT|BUCKET|REGION|ACCESS_KEY|SECRET_KEY`, `LENS_LOCAL_GB=20`,
`LENS_DATA`, `LENS_ROOT_KEY_FILE`, `LENS_LISTEN`, `LENS_ORIGIN`, `LENS_TRUSTED_PROXIES`, `LENS_MAIL_FROM`, `LENS_MAIL_MODE=ses|log`, `AWS_REGION`, `AWS_ACCESS_KEY_ID`,
`AWS_SECRET_ACCESS_KEY`, `LENS_SES_CONFIGURATION_SET`, `LENS_QUERY_MEMORY_MB`, `LENS_QUERY_THREADS`.

## Brand

Monochrome: ink `#0a0a0a`, paper `#fafafa`, greys between, in light and dark. The only colours are functional: error red, warn amber, ok green, used on data and never as decoration.
Type: **Commit Mono** for the wordmark, headings, labels, numbers and logs; **Schibsted Grotesk** for running text. Both OFL, self-hosted woff2 in `web/public/fonts`.
The mascot is **Loupe**, a small round creature whose body is a magnifying lens: one big eye behind glass, the handle is its tail, two stub feet. Pure black/white shapes,
readable at 16 px. Moods: `idle` (blinks, eye follows the pointer), `searching`, `alert`, `happy`, `asleep` (no data).
Copy is plain, short and concrete. No marketing superlatives, no em dashes, no gradients, no glow, no emoji.
