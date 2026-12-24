---
title: JavaScript
description: Node, Bun, Deno, Next.js, Convex, Cloudflare Workers and browsers, with bridges for console, pino, winston and OpenTelemetry.
order: 110
section: Send logs
---
No dependencies, ESM and CommonJS, with types. Runs on Node 20.16+, Bun, Deno, Cloudflare Workers, Vercel, Convex and in browsers.

## Install

The package is not on npm yet. Install it from the GitHub release, which works with npm, pnpm, yarn and bun:

```sh
npm install https://github.com/yvescomputer/lens/releases/download/v0.1.0/yvescomputer-lens-0.1.0.tgz
```

## Start

```sh
LENS_TOKEN=lens_...
LENS_DATASET=web
LENS_SERVICE=api
```

```ts
import { lens } from '@yvescomputer/lens'

lens.info('user signed in', { user_id: 42, plan: 'pro' })

try {
  await charge()
} catch (error) {
  lens.error('payment failed', { error, order_id: 7 })
}
```

Without `LENS_TOKEN` nothing is sent and events are printed: readable text in development, JSON when `NODE_ENV` is `production`.

## Next.js

```ts
// instrumentation.ts
import { registerLens } from '@yvescomputer/lens/next'

export function register() {
  registerLens({ service: 'web', captureConsole: true })
}
export { onRequestError } from '@yvescomputer/lens/next'
```

`onRequestError` records every error that Next.js catches on the server. `captureConsole` also records `console.*` calls. Next.js prints caught errors with `console.error`, so with both on, those errors appear twice.

Wrap route handlers to get one event per request, with status and duration, and a shared `trace_id` for everything logged inside:

```ts
// app/api/users/[id]/route.ts
import { lens, withLens } from '@yvescomputer/lens/next'

export const GET = withLens(async (request, { params }: { params: Promise<{ id: string }> }) => {
  lens.info('loading user', { id: (await params).id })
  return Response.json({ ok: true })
}, { route: '/api/users/[id]' })
```

On Vercel, events are sent after the response through `waitUntil`.

## Express and node:http

One event per request, written when the response is done:

```js
// lens.js
import { configure, lens } from '@yvescomputer/lens'

configure({ service: 'api', fields: { version: process.env.GIT_SHA } }) // on every event

export function logRequests(req, res, next) {
  const start = performance.now()
  req.log = {} // handlers add what they know: req.log.order_id = order.id
  res.once('close', () => {
    const level = res.statusCode >= 500 ? 'error' : 'info'
    lens[level]('request finished', {
      method: req.method,
      route: req.route?.path,
      path: req.originalUrl?.split('?')[0] ?? req.url.split('?')[0],
      http_status: res.statusCode,
      duration_ms: Math.round(performance.now() - start),
      ...req.log,
    })
  })
  next?.()
}
```

In Express, put `app.use(logRequests)` before the routes, and `req.log.error = error` in the error handler. With `node:http`, call `logRequests(req, res)` first in the handler and set `req.log.route` yourself. Query strings are left out, because they often hold secrets. Plain Node reads a `.env` file only with `node --env-file=.env`.

## Browser

Send browser events to a route of your own app, so that no token is public:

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

`configureBrowser` records uncaught errors and sends what is queued when the page is hidden. The route takes only same-origin requests of up to 256 KB. Scripts can still call it, so put your rate limit in front.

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

- `log.action` sends before the action returns, and waits 2 seconds at most (`closeTimeoutMs`) when Lens cannot be reached.
- `log.mutation` hands the events to `ship` through the scheduler, which costs one function call when the handler logged something and none when it did not. If the mutation throws, Convex takes the scheduling back, so the events are printed to the Convex logs instead.
- `log.query` only prints, because queries can neither use the network nor schedule.
- In an action you can also use `createLens()` and `await log.close()`. In a query or mutation such a logger prints instead of sending.

Set the variables with `npx convex env set LENS_TOKEN lens_...`.

## Cloudflare Workers

Make one logger per request, because sockets and timers belong to a request there:

```ts
import { createLens } from '@yvescomputer/lens'

export default {
  async fetch(request, env, ctx) {
    const log = createLens({ token: env.LENS_TOKEN, dataset: 'edge', manual: true })
    log.info('hit', { path: new URL(request.url).pathname })
    ctx.waitUntil(log.flush())
    return new Response('ok')
  },
}
```

## Context and spans

```ts
import { addContext, lens, withContext } from '@yvescomputer/lens'

const log = lens.with({ component: 'billing' })
log.info('invoice sent')

await withContext({ request_id }, async () => {
  lens.info('has request_id, also after await')
  addContext({ user_id }) // once you know it
})

const cart = await lens.span('load cart', { user_id }, async (span) => {
  const res = await fetch(url, { headers: { traceparent: span.traceparent } })
  span.set({ http_status: res.status })
  return res.json()
})
```

A span is one event with `kind: "span"`, `duration_ms`, `status` and trace ids. Logs inside it carry the same ids. A thrown error is recorded and passed on. `status` is `ok` or `error` and belongs to the span, so call the one of a response `http_status`, and set `status: 'error'` for a failure that did not throw. In browsers and Convex, use `with` instead of `withContext`.

## Existing loggers

```ts
// console
import { captureConsole } from '@yvescomputer/lens/console'
captureConsole({ methods: ['warn', 'error'] }) // still prints

// pino
pino({ transport: { target: '@yvescomputer/lens/pino', options: { service: 'api' } } })

// winston
import { LensTransport } from '@yvescomputer/lens/winston'
winston.createLogger({ transports: [new LensTransport({ service: 'api' })] })

// OpenTelemetry, here with @vercel/otel
import { LensSpanExporter } from '@yvescomputer/lens/otel'
registerOTel({ serviceName: 'web', traceExporter: new LensSpanExporter() })
```

## Shutdown

On a normal exit, SIGTERM and SIGINT the queue is sent before the process ends. If your app has its own signal handler, call `await lens.close()` in it. `process.exit()` cannot wait, so call `await lens.close()` before it.

## Settings

`configure({ ... })` sets up the default `lens`, `createLens({ ... })` makes a separate logger. Options: `token`, `dataset`, `url`, `service`, `env`, `level` (also `LENS_LEVEL`), `fields`, `console` (`'pretty'`, `'json'` or `false`), `redact` (more keys, or `false`), `flushIntervalMs`, `maxBatchEvents`, `maxQueue`, `closeTimeoutMs`, `waitUntil`, `manual`, `endpoint`. The delivery rules are the same for all [SDKs](/docs/sdks).
