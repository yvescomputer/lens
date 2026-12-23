import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { addContext, configure, createLens, currentContext, formatTraceparent, lens, parseTraceparent, version, withContext } from '@yvescomputer/lens'
import { fakeServer, until, watchWarnings } from './server.mjs'

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

async function collect(run, options = {}) {
  const server = await fakeServer()
  const log = createLens({ url: server.url, token: 't', service: 's', ...options })
  try {
    await run(log, server)
    await log.close()
    return server.delivered()
  } finally {
    await server.stop()
  }
}

test('version matches package.json', () => {
  assert.equal(version, JSON.parse(readFileSync(new URL('../package.json', import.meta.url), 'utf8')).version)
})

test('context follows awaits and stays separate between concurrent requests', async () => {
  const events = await collect((log) =>
    Promise.all(
      Array.from({ length: 50 }, (_, i) =>
        withContext({ request: i }, async () => {
          await sleep(Math.random() * 10)
          addContext({ user: `u${i}` })
          await sleep(1)
          assert.equal(currentContext().request, i)
          log.info('done', { i })
        }),
      ),
    ),
  )
  assert.equal(events.length, 50)
  for (const e of events) assert.deepEqual([e.request, e.user], [e.i, `u${e.i}`])
})

test('spans nest, time their work and carry ids into logs', async () => {
  const events = await collect(async (log) => {
    const value = await log.span('outer', { a: 1, traceparent: '00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01' }, async (outer) => {
      log.info('inside')
      assert.equal(log.traceparent(), outer.traceparent)
      log.span('inner', (inner) => inner.set({ rows: 3 }))
      await sleep(20)
      return 42
    })
    assert.equal(value, 42)
  })
  const by = Object.fromEntries(events.map((e) => [e.message, e]))
  assert.equal(by.outer.kind, 'span')
  assert.equal(by.outer.name, 'outer')
  assert.equal(by.outer.status, 'ok')
  assert.equal(by.outer.level, 'info')
  assert.equal(by.outer.a, 1)
  assert.equal(by.outer.traceparent, undefined)
  assert.equal(by.outer.trace_id, '4bf92f3577b34da6a3ce929d0e0e4736')
  assert.equal(by.outer.parent_span_id, '00f067aa0ba902b7')
  assert.ok(by.outer.duration_ms >= 18 && by.outer.duration_ms < 500)
  assert.ok(Date.parse(by.outer._time) <= Date.parse(by.inside._time), 'a span starts when it starts')
  assert.equal(by.inside.trace_id, by.outer.trace_id)
  assert.equal(by.inside.span_id, by.outer.span_id)
  assert.equal(by.inner.parent_span_id, by.outer.span_id)
  assert.equal(by.inner.rows, 3)
  assert.deepEqual(parseTraceparent(formatTraceparent({ traceId: by.inner.trace_id, spanId: by.inner.span_id }))?.spanId, by.inner.span_id)
})

test('a failing span records the error and rethrows it unchanged', async () => {
  const boom = new TypeError('boom')
  const events = await collect(async (log) => {
    assert.throws(() => log.span('sync', () => { throw boom }), (e) => e === boom)
    await assert.rejects(log.span('async', async () => { throw boom }), (e) => e === boom)
  })
  assert.equal(events.length, 2)
  for (const e of events) {
    assert.equal(e.level, 'error')
    assert.equal(e.status, 'error')
    assert.equal(e.error.type, 'TypeError')
  }
})

test('redirects thrown by Next.js are not failures', async () => {
  const [event] = await collect((log) => {
    assert.throws(() => log.span('action', () => { throw Object.assign(new Error('NEXT_REDIRECT'), { digest: 'NEXT_REDIRECT;push;/x;307;' }) }))
  })
  assert.equal(event.status, 'ok')
  assert.equal(event.error, undefined)
})

test('awkward input never throws and never costs the event', async () => {
  const events = await collect((log) => {
    log.info('undefined', undefined)
    log.info('null', null)
    log.info('string', 'text')
    log.info('array', [1, 2])
    log.info(undefined)
    log.info(Symbol('s'))
    log.error(new RangeError('as message'))
    log.info('proxy', new Proxy({}, { ownKeys() { throw new Error('no') } }))
    log.info('getter', { get bad() { throw new Error('no') }, ok: 1 })
    log.info('types', {
      map: new Map([['password', 'x'], ['a', 1]]), set: new Set([1, 2]), fn: function f() {}, sym: Symbol('x'), big: 12n, huge: 2n ** 70n, undef: undefined,
      url: new URL('https://example.com/a'), headers: new Headers({ authorization: 'x', accept: 'y' }), bad: new Date(NaN), re: /a/g, list: [undefined, () => {}],
      json: { toJSON: () => ({ token: 'x', b: 2 }) }, promise: Promise.resolve(),
    })
    log.info('\ud800 lone')
    const loop = new Error('loop')
    loop.cause = loop
    log.error('self cause', loop)
  })
  const by = Object.fromEntries(events.map((e) => [e.message, e]))
  assert.equal(events.length, 12)
  assert.equal(by.string.value, 'text')
  assert.deepEqual(by.array.value, [1, 2])
  assert.equal(by['as message'].error.type, 'RangeError')
  assert.equal(by.getter.bad, '[unserializable]')
  assert.equal(by.getter.ok, 1)
  const { _id, _time, level, message, service, ...types } = by.types
  assert.deepEqual(types, {
    map: { password: '[redacted]', a: 1 }, set: [1, 2], fn: '[function f]', sym: 'Symbol(x)', big: 12, huge: '1180591620717411303424',
    url: 'https://example.com/a', headers: { authorization: '[redacted]', accept: 'y' }, bad: 'Invalid Date', re: '/a/g', list: [null, '[function anonymous]'],
    json: { token: '[redacted]', b: 2 }, promise: '[promise]',
  })
  assert.equal(by['self cause'].error.cause, '[circular]')
})

test('values are read when logged, not when sent', async () => {
  const [event] = await collect((log) => {
    const state = { step: 1 }
    log.info('x', { state })
    state.step = 2
  })
  assert.equal(event.state.step, 1)
})

test('configure swaps the default logger and delivers what the old one held', async () => {
  const server = await fakeServer()
  configure({ url: server.url, token: 'a', service: 'one', fields: { release: 'r1' } })
  lens.info('first')
  configure({ url: server.url, token: 'a', service: 'two' })
  lens.info('second')
  await lens.close()
  await until(() => server.delivered().length === 2)
  await server.stop()
  assert.deepEqual(server.delivered().map((e) => [e.message, e.service, e.release]).sort(), [['first', 'one', 'r1'], ['second', 'two', undefined]])
})

test('no token and no console means no work at all', () => {
  const log = createLens({ token: '', console: false })
  let read = false
  log.info('x', { get expensive() { return (read = true) } })
  assert.equal(read, false)
  assert.equal(log.enabled('fatal'), false)
})

test('local output: pretty and json', () => {
  const out = globalThis[Symbol.for('@yvescomputer/lens/1')].console
  const seen = []
  const original = out.info
  out.info = (line) => seen.push(line)
  try {
    createLens({ token: '', console: 'pretty', service: 'api' }).info('hello there', { user: 'ann', note: 'two words', password: 'x' })
    createLens({ token: '', console: 'json', service: 'api' }).info('hello', { n: 1 })
  } finally {
    out.info = original
  }
  assert.match(seen[0], /^\d\d:\d\d:\d\d\.\d{3} INFO {2}hello there user=ann note="two words" password=\[redacted\]$/)
  assert.deepEqual((({ level, message, service, n }) => ({ level, message, service, n }))(JSON.parse(seen[1])), { level: 'info', message: 'hello', service: 'api', n: 1 })
})

test('other argument orders keep everything', async () => {
  const [a, b, c, d] = await collect((log) => {
    log.info({ user: 1 }, 'pino order')
    log.info({ message: 'from the object', user: 2 })
    log.error(new RangeError('bad'), { user: 3 })
    log.error('text', new RangeError('bad'))
  })
  assert.deepEqual([a.message, a.user], ['pino order', 1])
  assert.deepEqual([b.message, b.user], ['from the object', 2])
  assert.deepEqual([c.message, c.user, c.error.type], ['bad', 3, 'RangeError'])
  assert.deepEqual([d.message, d.error.type], ['text', 'RangeError'])
})

test('a huge object graph is cut instead of blocking the app', async () => {
  let graph = { leaf: 1 }
  for (let i = 0; i < 9; i++) graph = Object.fromEntries(Array.from({ length: 20 }, (_, k) => [`k${k}`, graph]))
  const [event, after, { map }] = await collect((log) => {
    const start = performance.now()
    log.info('graph', { graph })
    assert.ok(performance.now() - start < 1000)
    log.info('after', { list: Array(200_000).fill(1) })
    log.info('map', { map: new Map(Array.from({ length: 200_000 }, (_, i) => [`k${i}`, i])) })
  })
  assert.equal(event.message, 'graph')
  assert.equal(after.list.length, 50_000)
  assert.equal(after.list.at(-1), '[too big]')
  assert.deepEqual([Object.keys(map).length, map.k49999], [50_000, '[too big]'])
})

test('close says how many events it had to leave', async () => {
  const warnings = watchWarnings()
  const log = createLens({ token: 'secret-token', url: 'https://example.com', maxBatchEvents: 2, closeTimeoutMs: 50, fetch: () => new Promise(() => {}) })
  for (let i = 0; i < 5; i++) log.info('x')
  await log.close()
  warnings.stop()
  assert.equal(warnings.lines.length, 1)
  assert.match(warnings.lines[0], /could not deliver 5 events/)
})

test('partial failures and bad urls warn once, never with the token', async () => {
  const warnings = watchWarnings()
  const send = async () => new Response('{"ingested":1,"failed":1,"failures":[{"index":0,"error":"too old"}]}')
  const log = createLens({ token: 'secret-token', url: 'https://example.com', fetch: send })
  for (let i = 0; i < 3; i++) {
    log.info('x')
    await log.flush()
  }
  createLens({ token: 'secret-token', url: 'example.com' }).info('x')
  const bad = createLens({ token: 'secret-token', url: 'https://example.com', retryBaseMs: 1, fetch: () => { throw new Error('secret-token') } })
  bad.info('x')
  await bad.close()
  warnings.stop()
  assert.equal(warnings.lines.length, 3)
  assert.match(warnings.lines[0], /rejected 1 events: too old/)
  assert.match(warnings.lines[1], /must start with https/)
  assert.ok(!warnings.lines.join('').includes('secret-token'))
})

test('waitUntil is asked once per batch and settles after delivery', async () => {
  const server = await fakeServer()
  const promises = []
  const log = createLens({ url: server.url, token: 't', flushIntervalMs: 50, waitUntil: (p) => promises.push(p) })
  log.info('a')
  log.info('b')
  assert.equal(promises.length, 1)
  await promises[0]
  assert.equal(server.delivered().length, 2)
  log.info('c')
  assert.equal(promises.length, 2)
  await log.close()
  await server.stop()
})

test('manual mode holds events until flush', async () => {
  const server = await fakeServer()
  const log = createLens({ url: server.url, token: 't', manual: true, maxBatchEvents: 2, flushIntervalMs: 10 })
  for (let i = 0; i < 5; i++) log.info('x')
  await sleep(50)
  assert.equal(server.requests.length, 0)
  await Promise.all([log.flush(), log.flush()])
  await server.stop()
  assert.equal(server.delivered().length, 5)
})

test('events logged while a request runs are not lost or doubled', async () => {
  const server = await fakeServer()
  const log = createLens({ url: server.url, token: 't', flushIntervalMs: 5, maxBatchEvents: 7 })
  for (let i = 0; i < 400; i++) {
    log.info('x', { i })
    if (i % 10 === 0) await sleep(1)
    if (i % 90 === 0) await log.flush()
  }
  await log.close()
  await server.stop()
  assert.deepEqual(server.delivered().map((e) => e.i), Array.from({ length: 400 }, (_, i) => i))
})

test('a refusal is explained in the words of the server', async () => {
  const quota = JSON.stringify({ error: { code: 'quota_exceeded', message: 'The quota is used up.', hint: 'Wait until January.' } })
  const server = await fakeServer([{ status: 403, body: quota }, { status: 401, body: 'nope' }])
  const warnings = watchWarnings()
  for (let i = 0; i < 2; i++) {
    const log = createLens({ url: server.url, token: 'lens_test' })
    log.info('x')
    await log.close()
  }
  warnings.stop()
  await server.stop()
  assert.match(warnings.lines[0], /status 403\. The quota is used up\. Wait until January\. They were dropped/)
  assert.match(warnings.lines[1], /status 401\. The token is not valid for this dataset/)
})

test('huge events cannot fill the memory while the server is away', async () => {
  const server = await fakeServer([{ hang: true }])
  const log = createLens({ url: server.url, token: 'lens_test', closeTimeoutMs: 1 })
  const warnings = watchWarnings()
  try {
    const parts = Array(15).fill('x'.repeat(60_000))
    for (let i = 0; i < 200; i++) log.info('huge', { parts })
    assert.ok(log.client().unsent <= 72, `${log.client().unsent} events of 0.9 MB are waiting`)
    await log.close()
  } finally {
    warnings.stop()
    await server.stop()
  }
})
