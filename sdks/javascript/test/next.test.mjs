// The Next.js helpers against plain Request and Response objects. AsyncLocalStorage stands in for the host.
import assert from 'node:assert/strict'
import { AsyncLocalStorage } from 'node:async_hooks'
import { beforeEach, afterEach, test } from 'node:test'
import { lens } from '@yvescomputer/lens'
import { browserRoute, onRequestError, registerLens, withLens } from '@yvescomputer/lens/next'
import { fakeServer } from './server.mjs'

const requests = new AsyncLocalStorage()
globalThis[Symbol.for('@next/request-context')] = { get: () => requests.getStore() }

/** Runs fn as one request on a serverless host: only waitUntil promises finish after it. */
async function onHost(fn) {
  const promises = []
  const result = await requests.run({ waitUntil: (p) => promises.push(p) }, fn)
  return { result, promises }
}

let server
beforeEach(async () => {
  server = await fakeServer()
  registerLens({ url: server.url, token: 't', service: 'web', env: 'test', flushIntervalMs: 60_000 })
})
afterEach(() => server.stop())

test('a route becomes one event, its logs share the ids, and waitUntil delivers them', async () => {
  const GET = withLens(
    async (request, { params }) => {
      lens.info('inside', { id: (await params).id })
      return Response.json({ ok: true }, { status: 201 })
    },
    { route: '/api/users/[id]', fields: (_request, { params }) => ({ has_params: Boolean(params) }) },
  )
  const request = new Request('https://example.com/api/users/7?token=abc', {
    headers: { 'x-request-id': 'req-1', traceparent: '00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01' },
  })
  const { result, promises } = await onHost(() => GET(request, { params: Promise.resolve({ id: '7' }) }))
  assert.equal(result.status, 201)
  assert.ok(promises.length >= 1)
  await Promise.all(promises)
  const [log, span] = server.delivered()
  assert.deepEqual([log.message, log.id, log.request_id, log.trace_id, log.span_id], ['inside', '7', 'req-1', span.trace_id, span.span_id])
  const { _id, _time, duration_ms, span_id, ...rest } = span
  assert.deepEqual(rest, {
    level: 'info', message: 'GET /api/users/[id]', service: 'web', env: 'test', request_id: 'req-1', status: 'ok', method: 'GET', path: '/api/users/7',
    route: '/api/users/[id]', has_params: true, http_status: 201, kind: 'span', name: 'GET /api/users/[id]',
    trace_id: '4bf92f3577b34da6a3ce929d0e0e4736', parent_span_id: '00f067aa0ba902b7',
  })
})

test('errors pass through, 5xx counts as an error, a broken fields option does not break the route', async () => {
  const boom = new Error('boom')
  const request = () => new Request('https://example.com/x', { method: 'POST' })
  const { promises } = await onHost(async () => {
    await assert.rejects(withLens(async () => { throw boom })(request()), (e) => e === boom)
    assert.equal((await withLens(() => new Response(null, { status: 503 }))(request())).status, 503)
    await assert.rejects(withLens(async () => { throw Object.assign(new Error('NEXT_REDIRECT'), { digest: 'NEXT_REDIRECT;replace;/login;307;' }) })(request()))
    assert.equal(await withLens(() => 'kept', { fields: () => { throw new Error('mine') } })(request()), 'kept')
  })
  await Promise.all(promises)
  const events = server.delivered()
  assert.deepEqual(events.map((e) => [e.level, e.error?.message, e.http_status]), [['error', 'boom', 500], ['error', undefined, 503], ['info', undefined, 307], ['warn', 'mine', undefined], ['info', undefined, undefined]])
  assert.match(events[0].request_id, /^[0-9a-f]{16}$/)
})

test('events logged later in a long request are covered by waitUntil too', async () => {
  registerLens({ url: server.url, token: 't', flushIntervalMs: 30 })
  const { promises } = await onHost(async () => {
    for (let i = 0; i < 20; i++) {
      lens.info('tick', { i })
      await new Promise((r) => setTimeout(r, 7))
    }
    lens.info('last')
  })
  await Promise.all(promises)
  assert.equal(server.delivered().at(-1).message, 'last')
  assert.equal(server.delivered().length, 21)
})

test('onRequestError records the error and its route, and skips redirects', async () => {
  const context = { routerKind: 'App Router', routePath: '/shop/[id]', routeType: 'render', renderSource: 'react-server-components' }
  const { promises } = await onHost(async () => {
    await onRequestError(Object.assign(new TypeError('no such item'), { digest: '123' }), { path: '/shop/1?key=x', method: 'GET', headers: { cookie: 'secret' } }, context)
    await onRequestError(Object.assign(new Error('NEXT_REDIRECT'), { digest: 'NEXT_REDIRECT;replace;/login;307;' }), { path: '/', method: 'GET', headers: {} }, context)
  })
  await Promise.all(promises)
  const events = server.delivered()
  assert.equal(events.length, 1)
  const [e] = events
  assert.deepEqual([e.level, e.message, e.path, e.route, e.route_type, e.error.type, e.error.digest], ['error', 'no such item', '/shop/1', '/shop/[id]', 'render', 'TypeError', '123'])
  assert.ok(!JSON.stringify(e).includes('secret'))
})

test('browserRoute forwards events, sets the service and keeps strangers out', async () => {
  const POST = browserRoute({ service: 'web-browser' })
  const send = (body, headers) => POST(new Request('https://example.com/api/lens', { method: 'POST', body, headers: { host: 'example.com', ...headers } }))
  const time = new Date(Date.now() - 5000).toISOString()
  const line = JSON.stringify({ _id: 'x', _time: time, level: 'error', message: 'oops', service: 'spoofed', env: 'spoofed', page: '/cart' })
  const { promises } = await onHost(async () => {
    assert.equal((await send(`${line}\nnot json\n`, { 'sec-fetch-site': 'same-origin' })).status, 204)
    assert.equal((await send(line, { origin: 'https://example.com' })).status, 204)
    for (const headers of [{ 'sec-fetch-site': 'cross-site' }, { origin: 'https://evil.example' }, { origin: 'null' }, {}]) {
      assert.equal((await send(line, headers)).status, 403)
    }
    assert.equal((await send('x'.repeat(300_000), { origin: 'https://example.com' })).status, 413)
  })
  await Promise.all(promises)
  const events = server.delivered()
  assert.equal(events.length, 2)
  const { _id, ...rest } = events[0]
  assert.deepEqual(rest, { _time: time, level: 'error', message: 'oops', service: 'web-browser', env: 'test', page: '/cart', source_kind: 'browser' })
})

test('without a token a wrapped route only runs', async () => {
  registerLens({ token: '', console: false })
  assert.equal(await withLens((request) => request.method)(new Request('https://example.com/')), 'GET')
  assert.equal(server.requests.length, 0)
})

test('with a higher level, failed requests are still recorded', async () => {
  registerLens({ url: server.url, token: 't', level: 'warn' })
  await withLens(() => new Response(null, { status: 200 }))(new Request('https://example.com/ok'))
  await withLens(() => new Response(null, { status: 500 }))(new Request('https://example.com/bad'))
  await lens.flush()
  assert.deepEqual(server.delivered().map((e) => e.path), ['/bad'])
})
