// The Convex helpers without timers, the way the Convex runtime runs queries and mutations.
import assert from 'node:assert/strict'
import { afterEach, beforeEach, test } from 'node:test'
import { gunzipSync } from 'node:zlib'
import { convexLens } from '@yvescomputer/lens/convex'

const original = { setTimeout: globalThis.setTimeout, log: console.log, info: console.info }
let sent
let answers
const fetch = async (url, init) => {
  sent.push(...gunzipSync(init.body).toString().split('\n').map((l) => JSON.parse(l)))
  return new Response('{}', { status: answers.shift() ?? 200 })
}
const setup = (more) => convexLens({ url: 'https://example.com', token: 't', env: 'test', fetch, ...more })

beforeEach(() => {
  sent = []
  answers = []
  globalThis.setTimeout = () => {
    throw new Error("Can't use setTimeout in queries and mutations.")
  }
})
afterEach(() => (globalThis.setTimeout = original.setTimeout))

test('an action sends before it returns, also when it throws', async () => {
  const lens = setup()
  const run = lens.action('orders:pay', async (ctx, args) => {
    ctx.log.info('paying', { amount: args.amount, token: 'x' })
    if (args.amount > 10) throw new Error('declined')
    return ctx.db
  })
  assert.equal(await run({ db: 'kept' }, { amount: 5 }), 'kept')
  assert.equal(sent.length, 2)
  const [log, span] = sent
  assert.deepEqual([log.message, log.amount, log.token, log.service, log.function, log.function_type], ['paying', 5, '[redacted]', 'convex', 'orders:pay', 'action'])
  assert.deepEqual([span.kind, span.name, span.status], ['span', 'orders:pay', 'ok'])
  await assert.rejects(run({}, { amount: 50 }), /declined/)
  assert.deepEqual([sent.length, sent[3].status, sent[3].error.message], [4, 'error', 'declined'])
})

test('a failed delivery is retried even without timers', async () => {
  answers = [500, 503]
  await setup().action('a', async (ctx) => ctx.log.info('x'))({}, {})
  assert.equal(sent.length, 6)
  assert.equal(new Set(sent.map((e) => e._id)).size, 2)
})

test('a mutation hands its events to the ship action', async () => {
  const lens = setup({ ship: () => 'internal.lens.ship' })
  const jobs = []
  const ctx = { scheduler: { runAfter: async (...job) => jobs.push(job) } }
  const result = await lens.mutation('orders:create', async (c, args) => {
    c.log.info('created', args)
    return 'id1'
  })(ctx, { n: 1 })
  assert.equal(result, 'id1')
  assert.equal(sent.length, 0)
  assert.deepEqual(jobs.map((j) => j.slice(0, 2)), [[0, 'internal.lens.ship']])
  assert.equal(await lens.ship({}, jobs[0][2]), null)
  assert.deepEqual(sent.map((e) => [e.message, e.function_type]), [['created', 'mutation'], ['orders:create', 'mutation']])
})

test('a mutation that throws prints instead, because scheduling is rolled back', async () => {
  const printed = []
  console.log = (line) => printed.push(line)
  const jobs = []
  const run = setup({ ship: () => 'x' }).mutation('m', async () => {
    throw new Error('conflict')
  })
  await assert.rejects(run({ scheduler: { runAfter: async (...j) => jobs.push(j) } }, {}), /conflict/).finally(() => (console.log = original.log))
  assert.equal(jobs.length, 0)
  assert.equal(JSON.parse(printed[0]).error.message, 'conflict')
})

test('a query only prints', async () => {
  const out = globalThis[Symbol.for('@yvescomputer/lens/1')].console
  const lines = []
  const info = out.info
  out.info = (line) => lines.push(JSON.parse(line))
  const result = await setup().query('q', async (ctx) => {
    ctx.log.info('read')
    return 1
  })({}, {})
  out.info = info
  assert.equal(result, 1)
  assert.deepEqual([lines.length, lines[0].message, lines[0].function], [1, 'read', 'q'])
  assert.equal(sent.length, 0)
})
