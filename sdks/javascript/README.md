# Lens for JavaScript and TypeScript

Logs, spans and errors for [Lens](https://lens.yves.computer). No dependencies. ESM, CommonJS and types.
Runs on Node 20.16+, Bun, Deno, Cloudflare Workers, Vercel (Node and Edge), Convex and in browsers.

## Install

The package is not on npm yet. Install it from the GitHub release, which works with npm, pnpm, yarn and bun:

```sh
npm install https://github.com/yvescomputer/lens/releases/download/v0.1.0/yvescomputer-lens-0.1.0.tgz
```

## Start

```sh
LENS_TOKEN=lens_...      # a token with the ingest scope
LENS_DATASET=web         # default: default
LENS_SERVICE=api
```

```ts
import { lens } from '@yvescomputer/lens'

lens.info('user signed in', { user_id: 42, plan: 'pro' })
lens.error('payment failed', { error, order_id })   // or lens.error('payment failed', error), or lens.error(error)
```

Without `LENS_TOKEN` nothing is sent and events are printed instead: readable text in development, JSON when `NODE_ENV` is `production`.

Levels are `trace debug info warn error fatal`. An error becomes `{ type, message, stack, cause? }`, plus `code` and `digest` when it has them.

### Context

```ts
const log = lens.with({ component: 'billing' })   // child() is the same
log.info('invoice sent')

await withContext({ request_id }, async () => {
  lens.info('every event in here has request_id, also after await')
  addContext({ user_id })                          // once you know it
})
```

`withContext` uses AsyncLocalStorage. In browsers it only runs the function; use `with` there.

### Spans

```ts
const rows = await lens.span('load cart', { user_id }, async (span) => {
  const res = await fetch(url, { headers: { traceparent: span.traceparent } })
  span.set({ http_status: res.status })
  return res.json()
})
```

Records one event with `kind: "span"`, `duration_ms`, `status` and trace ids. Logs inside carry the same ids, nested spans get a
`parent_span_id`, and a thrown error is recorded and passed on. Continue a trace with `{ traceparent: request.headers.get('traceparent') }`.
If the app runs OpenTelemetry, its active span is picked up. `parseTraceparent` and `formatTraceparent` are exported too.

## Options

`configure(options)` sets up the default `lens`. `createLens(options)` makes a separate logger.

| Option | Env | Default |
|---|---|---|
| `token` | `LENS_TOKEN` | none: print only |
| `dataset` | `LENS_DATASET` | `default` |
| `url` | `LENS_URL` | `https://lens.yves.computer` |
| `service`, `env` | `LENS_SERVICE`, `LENS_ENV` | left out |
| `level` | `LENS_LEVEL` | `trace` |
| `fields` | | fields for every event |
| `console` | | `'pretty'`, `'json'` or `false`. Default: only without a token |
| `redact` | | more keys to redact, or `false` for none |
| `flushIntervalMs`, `maxBatchEvents`, `maxQueue` | | 1000, 500, 10000 |
| `closeTimeoutMs` | | 5000 |
| `waitUntil` | | keeps a serverless function alive; found by itself on Vercel |
| `manual` | | no timers, events leave on `flush()` |
| `endpoint` | | send to your own route without a token |

**Redaction** is on by default. The value of any key, at any depth, that contains `password`, `secret`, `token`, `authorization`, `cookie`,
`api_key`, `private_key` or `credit_card` becomes `[redacted]`. Counters such as `input_tokens` stay. Text inside messages is not searched.

**Delivery.** Events are sent in the background, gzipped, every second or 500 events, and retried up to 5 times. Logging never waits for the network.
If more than 10,000 events are waiting, the oldest are dropped and a `lens.dropped` event says how many.

**Shutdown.** On a normal exit, SIGTERM and SIGINT the queue is sent before the process ends. If your app has its own signal handler, that one
decides when to exit; `await lens.close()` in it is the clean way. After `process.exit()` or a crash nothing asynchronous can run, so on Node and
Bun a short-lived child process sends what is left while the exit waits, 3 s at most. If events are lost anyway, stderr says how many.

**Large values.** Strings over 64 KB are cut, objects are recorded to a depth of 10, and one event reads at most 50,000 values, so logging a whole
request or ORM object by accident does not block the app.

## Next.js

```ts
// instrumentation.ts
import { registerLens } from '@yvescomputer/lens/next'

export function register() {
  registerLens({ service: 'web', captureConsole: true })
}
export { onRequestError } from '@yvescomputer/lens/next'
```

`onRequestError` records every error Next.js catches on the server, with route and digest. `captureConsole` also records `console.*` calls;
Next.js prints caught errors with `console.error`, so with both on those errors appear twice.

```ts
// app/api/users/[id]/route.ts
import { lens, withLens } from '@yvescomputer/lens/next'

export const GET = withLens(async (request, { params }: { params: Promise<{ id: string }> }) => {
  lens.info('loading user', { id: (await params).id })
  return Response.json({ ok: true })
}, { route: '/api/users/[id]' })
```

Each request becomes one span event with method, path, status and duration. Logs inside share its `trace_id` and `request_id`. On Vercel
events go out after the response through `waitUntil`.

### Browser events without a public token

```ts
// app/api/lens/route.ts
import { browserRoute } from '@yvescomputer/lens/next'
export const POST = browserRoute({ service: 'web-browser' })
```

```tsx
// app/lens.tsx, rendered once in the root layout
'use client'
import { useReportWebVitals } from 'next/web-vitals'
import { configureBrowser, reportWebVitals } from '@yvescomputer/lens/browser'

if (typeof window !== 'undefined') configureBrowser({ endpoint: '/api/lens' })

export function LensBrowser() {
  useReportWebVitals(reportWebVitals)
  return null
}
```

`configureBrowser` records uncaught errors and sends what is queued when the page is hidden (`sendBeacon`, or fetch with `keepalive`).
The route takes only same-origin requests of up to 256 KB. Anyone can still post to it, so put your rate limit in front.

## Convex

```ts
// convex/lens.ts
import { convexLens } from '@yvescomputer/lens/convex'
import { v } from 'convex/values'
import { internal } from './_generated/api'
import { internalAction } from './_generated/server'

export const log = convexLens({ service: 'backend', ship: (): unknown => internal.lens.ship })
export const ship = internalAction({ args: { lines: v.array(v.string()) }, handler: log.ship })
```

```ts
// convex/orders.ts
import { v } from 'convex/values'
import type { Id } from './_generated/dataModel'
import { action } from './_generated/server'
import { log } from './lens'

export const pay = action({
  args: { id: v.id('orders') },
  handler: log.action('orders:pay', async (ctx, { id }: { id: Id<'orders'> }) => {
    ctx.log.info('paying', { id })
  }),
})
```

Write the type of the arguments as shown, TypeScript cannot infer it through the wrapper.

- `log.action` sends before the action returns, and waits 2 s at most (`closeTimeoutMs`) when Lens cannot be reached.
- `log.mutation` hands the events to `ship` through the scheduler, which costs one function call when the handler logged something and none when it did not. If the mutation throws, Convex rolls the scheduling back, so they are printed to the Convex logs.
- `log.query` only prints: queries can neither use the network nor schedule.
- In an action you can also use `createLens()` and `await log.close()`. In a query or mutation such a logger prints instead of sending.

Set `LENS_TOKEN` and `LENS_DATASET` with `npx convex env set`.

## Cloudflare Workers

Sockets and timers belong to one request there, so make one logger per request:

```ts
export default {
  async fetch(request, env, ctx) {
    const log = createLens({ token: env.LENS_TOKEN, dataset: 'edge', manual: true })
    log.info('hit', { path: new URL(request.url).pathname })
    ctx.waitUntil(log.flush())
    return new Response('ok')
  },
}
```

`withContext` works with a current compatibility date. Older dates may need the `nodejs_compat` flag.

## Other loggers

```ts
// console
import { captureConsole } from '@yvescomputer/lens/console'
const stop = captureConsole({ methods: ['warn', 'error'] })   // still prints

// pino, as a worker transport or in process
pino({ transport: { target: '@yvescomputer/lens/pino', options: { service: 'api' } } })
pino({}, lensStream({ service: 'api' }))

// winston
import { LensTransport } from '@yvescomputer/lens/winston'
winston.createLogger({ transports: [new LensTransport({ service: 'api' })] })
```

## OpenTelemetry

`LensSpanExporter` and `LensLogExporter` turn OpenTelemetry spans and log records into Lens events, without any OTLP package.
Spans are tested with SDK 1.x, 2.x and 3.x, logs with 3.x. `service.name` becomes `service`, other resource attributes go under `resource.*`.

```ts
import { registerOTel } from '@vercel/otel'
import { LensSpanExporter } from '@yvescomputer/lens/otel'

registerOTel({ serviceName: 'web', traceExporter: new LensSpanExporter() })
```

Without options they write through the default `lens`; with options they get their own client. Deliveries to Lens are not traced themselves.

## Development

```sh
npm ci
npm run typecheck && npm run build && npm test   # includes ../conformance
npm run test:bun
npm run load                                     # 100,000 events
```
