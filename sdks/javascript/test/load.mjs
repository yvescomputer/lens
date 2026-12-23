// node test/load.mjs: 100,000 events through the real pipeline, paced like a busy server.
import { createLens } from '@yvescomputer/lens'
import { fakeServer } from './server.mjs'

const TOTAL = 100_000
const server = await fakeServer()
const lens = createLens({ url: server.url, token: 't', service: 'load', env: 'test' })
const fields = { method: 'GET', path: '/api/users', http_status: 200, duration_ms: 12.5, user: { id: 42, plan: 'pro' }, tokens_used: 10 }

let inCalls = 0
let worst = 0
const start = performance.now()
for (let i = 0; i < TOTAL; i++) {
  if (i % 200 === 0) await new Promise((r) => setImmediate(r))
  const t = performance.now()
  lens.info('request finished', { ...fields, i })
  const took = performance.now() - t
  inCalls += took
  worst = Math.max(worst, took)
}
const logged = performance.now()
await lens.close()
const done = performance.now()
await server.stop()

const events = server.delivered()
const lost = events.filter((e) => e.message === 'lens.dropped').reduce((n, e) => n + e.dropped, 0)
const seen = new Set(events.filter((e) => e.message !== 'lens.dropped').map((e) => e.i))
console.log({
  per_call_us: +((inCalls / TOTAL) * 1000).toFixed(2), worst_call_ms: +worst.toFixed(2), logging_ms: Math.round(logged - start), drain_ms: Math.round(done - logged),
  requests: server.requests.length, delivered: seen.size, dropped: lost, unaccounted: TOTAL - seen.size - lost, rss_mb: Math.round(process.memoryUsage().rss / 1e6),
})

const off = createLens({ token: '', console: false })
const t = performance.now()
for (let i = 0; i < 1e6; i++) off.info('request finished', fields)
console.log({ unconfigured_ns_per_call: +(performance.now() - t).toFixed(1) })
if (TOTAL !== seen.size + lost) process.exit(1)
