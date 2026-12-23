# Lens SDKs and Transports Reference

All Lens SDKs share the same environment variables (`LENS_TOKEN`, `LENS_DATASET`, `LENS_SERVICE`, `LENS_ENV`, `LENS_URL`, and `LENS_LEVEL` where supported) and delivery behavior (1s / 500 events / 1 MB gzip batching, 5 retries on network/408/429/5xx, 10,000-event queue dropping oldest with a `lens.dropped` event, console fallback when `LENS_TOKEN` is unset).

Packages are not published to public registries yet; install from GitHub as shown below.

## JavaScript / TypeScript (`@yvescomputer/lens`)

Requires Node 20.16+, Bun, Deno, Cloudflare Workers, Vercel, Convex or browser.

```sh
npm install https://github.com/yvescomputer/lens/releases/download/v0.1.0/yvescomputer-lens-0.1.0.tgz
```

- Default logger: `import { lens, configure, createLens, withContext, addContext } from '@yvescomputer/lens'`
- Bound logger: `const log = lens.with({ component: 'billing' })`
- Spans and outbound trace propagation: `await lens.span('load cart', { user_id }, async (span) => { await fetch(url, { headers: { traceparent: span.traceparent } }); span.set({ http_status: res.status }) })`
- Next.js (`@yvescomputer/lens/next`): `registerLens({ service: 'web', captureConsole: true })` and `export { onRequestError }` in `instrumentation.ts` (note: Next.js also logs caught errors via `console.error`, so enabling both logs caught errors twice). Wrap handlers with `withLens(handler, { route: '/api/users/[id]' })`. Proxy browser events with `export const POST = browserRoute({ service: 'web-browser' })`.
- Browser (`@yvescomputer/lens/browser`): `configureBrowser({ endpoint: '/api/lens' })` and `reportWebVitals`.
- Convex (`@yvescomputer/lens/convex`): `convexLens({ service: 'backend', ship: () => internal.lens.ship })`, export `internalAction` with `handler: log.ship`, wrap handlers with `log.action`, `log.mutation`, `log.query`. Set env via `npx convex env set LENS_TOKEN ...`.
- Cloudflare Workers: one `createLens({ token: env.LENS_TOKEN, dataset: 'edge', manual: true })` per request + `ctx.waitUntil(log.flush())`.
- Existing loggers: `@yvescomputer/lens/console` (`captureConsole`), `@yvescomputer/lens/pino` (transport target), `@yvescomputer/lens/winston` (`LensTransport`), `@yvescomputer/lens/otel` (`LensSpanExporter`).
- Shutdown: `await lens.close()` in custom signal handlers and before `process.exit()`.

## Python (`lens-logs`)

Requires Python 3.10+.

```sh
pip install "lens-logs @ git+https://github.com/yvescomputer/lens#subdirectory=sdks/python"
```

- Standard `logging`: `lens_logs.configure(service="api", env="production", level="info", console="auto", redact=["ssn"])`. Or attach `lens_logs.LensHandler(service="api")` / `lens_logs.JsonFormatter` in `dictConfig`.
- Direct API: `from lens_logs import Lens`; `log = Lens(service="worker")`; `log.child(component="db")`; `with log.span("import", source="s3") as span: span.set(rows=1200)`.
- Context: `with lens_logs.bind(request_id="r1"):` and `lens_logs.add_context(user_id=42)`.
- FastAPI / Starlette: `from lens_logs.asgi import LensMiddleware`; `app.add_middleware(LensMiddleware, skip=["/health"])`. Run uvicorn with `--no-access-log`. Pass `lens_logs.traceparent()` in outbound `traceparent` headers.
- structlog: `from lens_logs.structlog import LensProcessor`, placed before the renderer.
- Shutdown / async / serverless: `log.flush()`, `await log.aflush()`, `await log.aclose()`. Fork-safe with gunicorn (`--preload`), `multiprocessing` and `os.fork()`.

## Go (`github.com/yvescomputer/lens/sdks/go`)

Requires Go 1.23+.

```sh
go get github.com/yvescomputer/lens/sdks/go
```

- Direct API: `log := lens.New(lens.Config{Service: "web"})`, `defer log.Close()`. Log with `log.Info(ctx, "msg", lens.Fields{"user_id": 42})` and `log.Error(ctx, "msg", lens.Err(err), lens.Fields{"order": 7})`.
- `log/slog`: `slog.SetDefault(slog.New(log.Handler()))`.
- `net/http`: `log.Middleware(mux)` emits one `kind: "span"` event per request and propagates `traceparent`. Read outbound header with `lens.Traceparent(ctx)`.
- Bound / scoped fields: `log.With(lens.Fields{...})` and `ctx = lens.ContextWith(ctx, lens.Fields{...})`.
- Shutdown: call `log.Close()` before `os.Exit` or `log.Fatal`; use `log.Flush(ctx)` to wait for delivery.

## Rust (`lens-logs`)

Requires Rust 1.85+.

```sh
cargo add lens-logs --git https://github.com/yvescomputer/lens
cargo add serde_json
```

- Direct API: `Logger::builder().service("web").build()` or `Logger::from_env()`. Errors: `lens_logs::error(&e)`. Bound fields: `log.with(Fields::new().set("component", "db"))`.
- `tracing`: attach `.with(log.layer())` to `tracing_subscriber::registry()` alongside a `LevelFilter` and `fmt::layer()`. Disable `tracing` with `--no-default-features`.
- `log` crate caution: keep `ureq_proto` above `trace` so full HTTP requests (with token) are not logged.
- Shutdown: `log.close()` at the end of `main`; in async runtimes call `flush`/`close` via `tokio::task::spawn_blocking` or after the runtime ends.

## Swift (`Lens`)

Requires Swift 6+ (iOS 17, macOS 14, Linux with `zlib1g-dev`).

- SPM: `.package(url: "https://github.com/yvescomputer/lens", branch: "main")`, product `Lens`.
- Init: `let log = Lens(service: "worker")` or `Lens(Lens.Configuration(service: "ios"))`.
- Privacy interpolation: `log.info("signed in as \(email, privacy: .private)")`.
- Context & traces: `log.with([...])`, `Lens.withContext([...]) { ... }`, `let trace = TraceContext()` -> `trace.traceparent` and `trace.fields`.
- Shutdown: iOS/macOS apps persist queued events on disk on background (up to 20 MB); CLIs and Linux servers call `await log.close()` or `await log.flush()`.

## Ruby (`lens-logs`)

Requires Ruby 3.2+. Add to `Gemfile`:

```ruby
gem "lens-logs", git: "https://github.com/yvescomputer/lens", glob: "sdks/ruby/*.gemspec"
```

- Direct API: `log = LensLogs::Logger.new(service: "web")`; `log.info("msg", user_id: 42)`; `log.error("msg", e, order: 7)`.
- Bound / scoped fields: `log.with(component: "db")`, `LensLogs.with_context(request_id: "r1") { ... }`.
- Rack / Rails: `use LensLogs::Middleware, log` or `config.middleware.insert_before 0, LensLogs::Middleware, lens`; set `config.logger = ActiveSupport::TaggedLogging.new(lens)` (or `Rails.logger.broadcast_to(lens)` on Rails 7.1+). Outbound trace: `LensLogs.traceparent`.
- Shutdown / forks: fork-safe (Puma, Resque). Call `log.flush` before `Process.daemon` or `exit!`.

## Java and Kotlin (`computer.yves:lens`)

Requires Java 17+. Build once into Maven local (`mvn -f lens/sdks/java/pom.xml install -DskipTests`), then depend on `computer.yves:lens:0.1.0` (or `lens-slf4j:0.1.0`).

- Direct API: `try (Lens log = Lens.builder().service("web").build()) { log.info("msg", Map.of("user_id", 42)); }`. Use `Lens.fields(...)` when values can be null. Pass exceptions under `"error"`.
- Bridges: `lens-slf4j` (SLF4J 2, `LENS_LEVEL` defaults to `info`), Logback `computer.yves.lens.logback.LensAppender`, JUL `computer.yves.lens.jul.LensHandler`.
- Context: `log.with(...)`, `Lens.scope(...)`, `Lens.wrap(...)` for executors. Call `log.flush()` in serverless handlers.

## PHP (`yvescomputer/lens`)

Requires PHP 8.2+ (`curl`, `json`, `zlib`). Add the GitHub zip package repository to `composer.json` and run `composer require yvescomputer/lens:0.1.0`.

- Direct PSR-3 logger: `$log = new YvesComputer\Lens\Logger(service: 'web');`. Pass exceptions under `'exception'` or `'error'`.
- Monolog / Laravel / Symfony: push `YvesComputer\Lens\MonologHandler`. In Laravel, add a `monolog` channel in `config/logging.php`; set real env vars if using `config:cache`.
- Context: `$log->with([...])` and `Logger::scope([...], fn() => ...)`.
- Workers: call `$log->flush(2.0)` after each job.

## .NET (`YvesComputer.Lens`)

Requires .NET 8+. Pack from source (`dotnet pack /tmp/lens/sdks/dotnet/src/YvesComputer.Lens -o vendor`), add local NuGet source, then `dotnet add package YvesComputer.Lens`.

- Direct API: `await using var log = new LensClient(new LensOptions { Service = "web" });`.
- ASP.NET Core / `Microsoft.Extensions.Logging`: `builder.Logging.AddLens(o => o.Service = "web");`. Active `System.Diagnostics.Activity` automatically populates `trace_id` and `span_id`.
- Context: `log.With(...)`, `LensClient.BeginScope(...)`. Call `await log.FlushAsync()` in serverless handlers.

## Elixir (`lens_logs`)

Requires Elixir 1.15+. Add `{:lens_logs, git: "https://github.com/yvescomputer/lens.git", sparse: "sdks/elixir"}` to `mix.exs`.

- Direct API: `LensLogs.info("msg", user_id: 42)` and `LensLogs.exception(e, __STACKTRACE__)`.
- `Logger`: `:logger.add_handler(:lens, LensLogs.Handler, %{level: :info})` in `start/2`. Configure in `config/runtime.exs`.
- Context: `LensLogs.bind(...)`, `LensLogs.with_context([...], fn -> ... end)`, or `Logger.metadata/1`. Call `LensLogs.flush(2000)` when needed.

## OpenTelemetry, HTTP, Vector and CLI Ingest

- **OTLP HTTP**: set `OTEL_SERVICE_NAME`, `OTEL_EXPORTER_OTLP_ENDPOINT=https://lens.yves.computer`, `OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf`, `OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer%20$LENS_TOKEN,X-Lens-Dataset=web"`, `OTEL_METRICS_EXPORTER=none`. Accepts `/v1/logs` and `/v1/traces` (no gRPC, no metrics).
- **Direct HTTP**: `POST https://lens.yves.computer/v1/ingest/<dataset>` with `Authorization: Bearer $LENS_TOKEN` and JSON object, array or NDJSON (supports `Content-Encoding: gzip` or `zstd`).
- **CLI pipe**: `./server 2>&1 | lens ingest web --service api --tee` (JSON lines stay structured; plain lines become `message`).
- **Vector**: use the `http` sink with `encoding.codec = "json"`, `framing.method = "newline_delimited"`, `compression = "gzip"`, and `auth.strategy = "bearer"`.
