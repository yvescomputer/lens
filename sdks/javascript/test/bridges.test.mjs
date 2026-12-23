// The adapters, driven by the real libraries.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { context, SpanStatusCode, trace } from '@opentelemetry/api'
import { isTracingSuppressed } from '@opentelemetry/core'
import { resourceFromAttributes } from '@opentelemetry/resources'
import { BatchLogRecordProcessor, LoggerProvider } from '@opentelemetry/sdk-logs'
import { BatchSpanProcessor, StackContextManager, TracerProvider } from '@opentelemetry/sdk-trace'
import { createLens } from '@yvescomputer/lens'
import { captureConsole } from '@yvescomputer/lens/console'
import { LensLogExporter, LensSpanExporter } from '@yvescomputer/lens/otel'
import { lensStream } from '@yvescomputer/lens/pino'
import { LensTransport } from '@yvescomputer/lens/winston'
import pino from 'pino'
import winston from 'winston'
import { fakeServer, until } from './server.mjs'

async function served(run) {
  const server = await fakeServer()
  try {
    await run({ url: server.url, token: 't', flushIntervalMs: 50 }, server)
  } finally {
    await server.stop()
  }
}

test('console: a captured line is printed once', () =>
  served(async (options) => {
    const { log, info } = console
    const printed = []
    console.log = console.info = (...args) => printed.push(args)
    const lens = createLens({ ...options, console: 'json' })
    const undo = captureConsole({ lens })
    console.log('once')
    undo()
    Object.assign(console, { log, info })
    assert.deepEqual(printed, [['once']])
    await lens.close()
  }))

test('console: prints as before and records text, fields and errors', () =>
  served(async (options, server) => {
    const printed = []
    const original = console.log
    console.log = (...args) => printed.push(args)
    const lens = createLens({ ...options, console: 'pretty' })
    const undo = captureConsole({ lens, methods: ['log'] })
    const shared = [{ password: 'x', id: 1 }]
    try {
      console.log('hello', 'there', 7)
      console.log('user', { id: 1, password: 'x' })
      console.log('list', shared)
      console.log('%s took %d ms %%', 'job', 12, { extra: 1 })
      console.log('%cstyled', 'color: red')
      console.log('state %o of %s', { token: 'x' })
      console.log(new TypeError('boom'))
      console.log('failed:', new TypeError('boom'))
      console.log('\u001b[31mred\u001b[0m')
      console.log({ get bad() { throw new Error('no') } })
    } finally {
      undo()
      assert.equal(console.log('restored'), printed.length)
      console.log = original
    }
    await lens.close()
    assert.equal(printed.length, 11)
    assert.equal(printed[2][1], shared, 'the console gets the original arguments')
    const got = server.delivered().map(({ _id, _time, level, ...rest }) => rest)
    for (const e of got) if (e.error) e.error = e.error.type
    assert.deepEqual(got, [
      { message: 'hello there 7' },
      { message: 'user', id: 1, password: '[redacted]' },
      { message: 'list', args: [[{ password: '[redacted]', id: 1 }]] },
      { message: 'job took 12 ms %', extra: 1 },
      { message: 'styled' },
      { message: 'state [object] of %s', token: '[redacted]' },
      { message: 'boom', error: 'TypeError' },
      { message: 'failed:', error: 'TypeError' },
      { message: 'red' },
    ])
  }))

test('pino in process: levels, time, children and errors', () =>
  served(async (options, server) => {
    const stream = lensStream(options)
    const log = pino({ base: { service: 'api' } }, stream)
    const before = Date.now()
    log.child({ request_id: 'r1' }).warn({ user: { id: 1 }, password: 'x' }, 'careful')
    log.error(new RangeError('bad'), 'failed')
    log.fatal('end')
    await stream.flush()
    const [a, b, c] = server.delivered()
    const { _id, _time, ...rest } = a
    assert.deepEqual(rest, { level: 'warn', message: 'careful', service: 'api', request_id: 'r1', user: { id: 1 }, password: '[redacted]' })
    assert.ok(Date.parse(_time) >= before && Date.parse(_time) <= Date.now())
    assert.deepEqual([b.level, b.message, b.error.type, b.error.message], ['error', 'failed', 'RangeError', 'bad'])
    assert.ok(b.error.stack.includes('RangeError: bad'))
    assert.equal(c.level, 'fatal')
    await new Promise((r) => stream.end(r))
  }))

test('pino times in seconds', () =>
  served(async (options, server) => {
    const stream = lensStream(options)
    pino({ timestamp: pino.stdTimeFunctions.unixTime }, stream).info('x')
    await stream.flush()
    assert.ok(Math.abs(Date.parse(server.delivered()[0]._time) - Date.now()) < 2000)
    await new Promise((r) => stream.end(r))
  }))

test('winston: levels, metadata, errors and the end of the logger', () =>
  served(async (options, server) => {
    const log = winston.createLogger({ level: 'info', transports: [new LensTransport({ ...options, service: 'api' })] })
    log.debug('hidden')
    log.info('hello', { user: 1, token: 'x' })
    log.child({ request_id: 'r1' }).warn('child')
    log.error('failed', new RangeError('bad'))
    log.error(new RangeError('alone'))
    log.end()
    await until(() => server.delivered().length === 4)
    const [a, b, c, d] = server.delivered()
    const { _id, _time, ...rest } = a
    assert.deepEqual(rest, { level: 'info', message: 'hello', service: 'api', user: 1, token: '[redacted]' })
    assert.deepEqual([b.level, b.message, b.request_id], ['warn', 'child', 'r1'])
    assert.deepEqual([c.level, c.error.type, c.error.message], ['error', 'RangeError', 'bad'])
    assert.deepEqual([d.message, d.error.message], ['alone', 'alone'])
  }))

test('winston: the transport has its own level', () =>
  served(async (options, server) => {
    const transport = new LensTransport({ ...options, level: 'error' })
    const log = winston.createLogger({ level: 'silly', transports: [transport] })
    log.info('hidden')
    log.error('shown')
    await transport.flush()
    assert.deepEqual(server.delivered().map((e) => e.message), ['shown'])
  }))

const resource = resourceFromAttributes({ 'service.name': 'shop', 'service.version': '3' })

test('OpenTelemetry spans', () =>
  served(async (options, server) => {
    const provider = new TracerProvider({ resource, spanProcessors: [new BatchSpanProcessor({ exporter: new LensSpanExporter(options) })] })
    const tracer = provider.getTracer('checkout')
    const start = Date.now() - 1000
    const parent = tracer.startSpan('GET /cart', { kind: 1, startTime: start, attributes: { 'http.route': '/cart', 'db.password': 'x' } })
    const child = tracer.startSpan('SELECT', { kind: 2, startTime: [Math.floor(start / 1000), 123_456_789] }, trace.setSpan(context.active(), parent))
    child.recordException(new Error('timeout'))
    child.setStatus({ code: SpanStatusCode.ERROR, message: 'timeout' })
    child.end()
    parent.end(start + 250)
    await provider.forceFlush()
    await provider.shutdown()
    const [c, p] = server.delivered()
    // OpenTelemetry times have fractions of a millisecond.
    assert.match(c._id, /^[0-9a-hjkmnp-tv-z]{26}$/)
    const { _id, _time, ...rest } = p
    assert.equal(Date.parse(_time), start)
    assert.ok(Math.abs(rest.duration_ms - 250) < 0.01)
    assert.deepEqual({ ...rest, duration_ms: 250 }, {
      level: 'info', message: 'GET /cart', service: 'shop', kind: 'span', name: 'GET /cart', span_kind: 'server', status: 'unset', duration_ms: 250,
      trace_id: parent.spanContext().traceId, span_id: parent.spanContext().spanId,
      'http.route': '/cart', 'db.password': '[redacted]', 'resource.service.version': '3', 'scope.name': 'checkout',
    })
    assert.deepEqual([c.level, c.status, c.status_message, c.span_kind], ['error', 'error', 'timeout', 'client'])
    assert.deepEqual([c.trace_id, c.parent_span_id], [p.trace_id, p.span_id])
    assert.equal(c.events[0].name, 'exception')
    assert.equal(c.events[0].attributes['exception.message'], 'timeout')
  }))

test('OpenTelemetry logs', () =>
  served(async (options, server) => {
    const provider = new LoggerProvider({ resource, processors: [new BatchLogRecordProcessor({ exporter: new LensLogExporter(options) })] })
    const logger = provider.getLogger('app')
    const span = trace.wrapSpanContext({ traceId: 'a'.repeat(32), spanId: 'b'.repeat(16), traceFlags: 1 })
    logger.emit({ severityNumber: 13, severityText: 'WARN', body: 'slow', attributes: { ms: 9 }, context: trace.setSpan(context.active(), span) })
    logger.emit({ severityText: 'Error', body: { message: 'inner', code: 5 } })
    await provider.shutdown()
    const [a, b] = server.delivered()
    const { _id, _time, ...rest } = a
    assert.ok(Math.abs(Date.parse(_time) - Date.now()) < 5000)
    assert.deepEqual(rest, {
      level: 'warn', message: 'slow', service: 'shop', ms: 9, trace_id: 'a'.repeat(32), span_id: 'b'.repeat(16), 'resource.service.version': '3', 'scope.name': 'app',
    })
    assert.deepEqual([b.level, b.message, b.body], ['error', 'inner', { message: 'inner', code: 5 }])
  }))

test('deliveries are not traced: with an instrumented fetch, each would cause the next one', async () => {
  context.setGlobalContextManager(new StackContextManager().enable())
  const seen = []
  const fetch = async (_url, init) => {
    seen.push([isTracingSuppressed(context.active()), init.opentelemetry])
    return new Response('{}')
  }
  const lens = createLens({ url: 'https://example.com', token: 't', fetch })
  lens.info('x')
  await lens.close()
  context.disable()
  assert.deepEqual(seen, [[true, { ignore: true }]])
})
