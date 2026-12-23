import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { createLens, parseTraceparent, withContext } from '@yvescomputer/lens'
import { fakeServer, until, watchWarnings } from './server.mjs'

const suite = JSON.parse(readFileSync(new URL('../../conformance/cases.json', import.meta.url), 'utf8'))

function build(v) {
  if (Array.isArray(v)) return v.map(build)
  if (typeof v !== 'object' || v === null) return v
  switch (v.$type) {
    case undefined:
      return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, build(x)]))
    case 'error': {
      const Class = { [v.name]: class extends Error {} }[v.name]
      return new Class(v.message, v.cause && { cause: build(v.cause) })
    }
    case 'circular': {
      const o = { id: v.id }
      o.self = o
      return o
    }
    case 'shared': {
      const o = build(v.value)
      return [o, o]
    }
    case 'nan':
      return NaN
    case 'inf':
      return Infinity
    case '-inf':
      return -Infinity
    case 'date':
      return new Date(v.value)
    case 'bytes':
      return new Uint8Array(v.size)
    case 'throws':
      return { toJSON() { throw new Error('no') }, toString() { throw new Error('no') } }
    case 'repeat':
      return v.value.repeat(v.count) + (v.suffix ?? '')
    case 'list':
      return Array.from({ length: v.count }, () => build(v.value))
    case 'nest': {
      let o = v.leaf ?? 1
      for (let i = 0; i < v.depth; i++) o = { n: o }
      return o
    }
  }
  throw new Error(`unknown $type ${v.$type}`)
}

function check(actual, expected, path) {
  if (expected?.$match) {
    const { $match, value, min, max } = expected
    if ($match === 'type_name') assert.match(String(actual), new RegExp(`(^|[.:\\\\/$])${value}$`), path)
    else if ($match === 'stack') assert.ok(typeof actual === 'string' && actual.length > 0, path)
    else if ($match === 'time') assert.equal(Date.parse(actual), Date.parse(value), path)
    else if ($match === 'number') assert.ok(actual >= min && actual <= max, `${path}: ${actual}`)
    else assert.fail(`unknown $match ${$match}`)
    return
  }
  const want = expected?.$type ? build(expected) : expected
  if (Array.isArray(want)) {
    assert.ok(Array.isArray(actual), path)
    assert.equal(actual.length, want.length, `${path}.length`)
    want.forEach((w, i) => check(actual[i], w, `${path}[${i}]`))
  } else if (typeof want === 'object' && want !== null) {
    assert.equal(typeof actual, 'object', path)
    assert.deepEqual(Object.keys(actual).sort(), Object.keys(want).sort(), `keys of ${path}`)
    for (const k of Object.keys(want)) check(actual[k], want[k], `${path}.${k}`)
  } else assert.ok(actual === want, `${path}: got ${String(actual).slice(0, 80)}, want ${String(want).slice(0, 80)}`)
}

function open(config, url) {
  const c = { ...suite.defaults, ...config }
  return createLens({
    url, token: c.token, dataset: c.dataset, service: c.service, env: c.env, level: c.level, redact: c.redact, console: false,
    flushIntervalMs: c.flush_interval_ms, maxBatchEvents: c.max_batch_events, maxQueue: c.max_queue,
    retryBaseMs: c.retry_base_ms, closeTimeoutMs: c.close_timeout_ms,
  })
}

for (const c of suite.events) {
  test(`events: ${c.name}`, async () => {
    const server = await fakeServer()
    const lens = open(c.config, server.url)
    const from = Date.now()
    for (const call of c.calls) {
      let log = lens
      for (const fields of call.with ?? []) log = log.with(build(fields))
      let run = () => log[call.level](call.message, build(call.fields))
      for (const fields of (call.context ?? []).toReversed()) {
        const inner = run
        run = () => withContext(build(fields), inner)
      }
      run()
    }
    await lens.close()
    const events = server.delivered()
    await server.stop()
    assert.equal(events.length, c.expect.length)
    assert.equal(new Set(events.map((e) => e._id)).size, events.length)
    events.forEach(({ _id, _time, ...rest }, i) => {
      assert.match(_id, /^[0-9A-Za-z_-]{16,64}$/)
      assert.match(_time, /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3,9}Z$/)
      assert.ok(Date.parse(_time) >= from && Date.parse(_time) <= Date.now())
      check(rest, c.expect[i], `event ${i}`)
    })
  })
}

test('redaction keys', async () => {
  const server = await fakeServer()
  const lens = open({}, server.url)
  const { redacted, kept } = suite.redaction_keys
  lens.info('keys', Object.fromEntries([...redacted, ...kept].map((k) => [k, 1])))
  await lens.close()
  const [event] = server.delivered()
  await server.stop()
  for (const k of redacted) assert.equal(event[k], '[redacted]', k)
  for (const k of kept) assert.equal(event[k], 1, k)
})

for (const c of suite.traceparent) {
  test(`traceparent: ${c.header || '(empty)'}`, () => {
    assert.deepEqual(parseTraceparent(c.header), c.invalid ? undefined : { traceId: c.trace_id, spanId: c.span_id, sampled: c.sampled })
  })
}

for (const c of suite.transport) {
  test(`transport: ${c.name}`, async () => {
    const server = await fakeServer(c.server)
    const warnings = watchWarnings()
    const lens = open(c.config, server.url)
    const events = () => server.delivered().filter((e) => e.message !== 'lens.dropped')
    let n = 0
    try {
      for (const step of c.steps) {
        const start = performance.now()
        for (let i = 0; i < (step.log ?? 0); i++) lens.info('m', { n: n++, ...(step.size && { pad: 'a'.repeat(step.size) }) })
        if (step.flush) await lens.flush()
        if (step.close) await lens.close()
        if (step.wait_delivered) await until(() => events().length >= step.wait_delivered, step.within_ms)
        if (step.within_ms) assert.ok(performance.now() - start < step.within_ms, 'took too long')
      }
      await lens.close()
    } finally {
      warnings.stop()
      await server.stop()
    }
    const e = c.expect
    const { requests } = server
    if (e.requests !== undefined) assert.equal(requests.length, e.requests)
    if (e.min_requests) assert.ok(requests.length >= e.min_requests)
    assert.deepEqual(events().map((x) => x.n), Array.from({ length: e.delivered[1] - e.delivered[0] }, (_, i) => i + e.delivered[0]))
    const dropped = server.delivered().filter((x) => x.message === 'lens.dropped')
    assert.equal(dropped.reduce((sum, x) => sum + x.dropped, 0), e.dropped ?? 0)
    for (const x of dropped) {
      assert.equal(x.level, 'warn')
      assert.equal(x.service, 'conformance')
      assert.equal(x.env, 'test')
    }
    for (const r of requests) {
      assert.ok(r.events.filter((x) => x.message !== 'lens.dropped').length <= (e.max_batch_events ?? 1000))
      assert.ok(r.bytes <= (e.max_batch_bytes ?? 1_048_576))
    }
    if (e.same_ids) for (const r of requests) assert.deepEqual(r.events.map((x) => x._id), requests[0].events.map((x) => x._id))
    if (e.min_gap_ms) assert.ok(requests[1].at - requests[0].at >= e.min_gap_ms)
    if (e.warnings !== undefined) assert.equal(warnings.lines.length, e.warnings, warnings.lines.join(''))
    assert.ok(!warnings.lines.join('').includes(suite.defaults.token))
    if (e.headers) {
      const { method, path, headers } = requests[0]
      assert.equal(`${method} ${path}`, 'POST /v1/ingest/app')
      assert.equal(headers.authorization, 'Bearer lens_test_token')
      assert.equal(headers['content-type'], 'application/x-ndjson')
      assert.equal(headers['content-encoding'], 'gzip')
      assert.match(headers['user-agent'], /^lens-js\/\d+\.\d+\.\d+$/)
    }
  })
}
