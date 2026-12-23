// node test/load.mjs: 100,000 events through the real pipeline, once as fast as the loop goes and once at 20,000 per second.
// The server runs in a worker, so that the numbers are those of the SDK.
import { Worker, isMainThread, parentPort } from 'node:worker_threads'
import { createLens } from '@yvescomputer/lens'
import { fakeServer } from './server.mjs'

if (!isMainThread) {
  const server = await fakeServer()
  parentPort.on('message', () => {
    const events = server.delivered()
    const own = events.filter((e) => e.message !== 'lens.dropped')
    const dropped = events.reduce((n, e) => n + (e.message === 'lens.dropped' ? e.dropped : 0), 0)
    parentPort.postMessage({ requests: server.requests.length, received: own.length, unique: new Set(own.map((e) => e._id)).size, dropped })
    server.requests.length = 0
  })
  parentPort.postMessage(server.url)
} else {
  const TOTAL = 100_000
  const fields = { method: 'GET', path: '/api/users', http_status: 200, duration_ms: 12.5, user: { id: 42, plan: 'pro' }, tokens_used: 10 }
  const worker = new Worker(new URL(import.meta.url))
  const answer = () => new Promise((resolve) => worker.once('message', resolve))
  const url = await answer()
  let failed = false

  for (const [name, perSecond] of [['burst', Infinity], ['steady', 20_000]]) {
    const lens = createLens({ url, token: 'load', service: 'load', env: 'test' })
    let inCalls = 0
    let worst = 0
    const cpu = process.cpuUsage()
    const start = performance.now()
    for (let i = 0; i < TOTAL; i++) {
      if (i % 200 === 0) {
        const ahead = (i / perSecond) * 1000 - (performance.now() - start)
        await new Promise((r) => (ahead > 1 ? setTimeout(r, ahead) : setImmediate(r)))
      }
      const t = performance.now()
      lens.info('request finished', { ...fields, i })
      const took = performance.now() - t
      inCalls += took
      worst = Math.max(worst, took)
    }
    const logged = performance.now()
    await lens.close()
    const done = performance.now()
    const used = process.cpuUsage(cpu)
    const reply = answer()
    worker.postMessage('report')
    const { requests, received, unique, dropped } = await reply
    const missing = TOTAL - received - dropped
    console.log(name, {
      per_call_us: +((inCalls / TOTAL) * 1000).toFixed(2), worst_call_ms: +worst.toFixed(2), logging_ms: Math.round(logged - start), drain_ms: Math.round(done - logged),
      cpu_us_per_event: +((used.user + used.system) / TOTAL).toFixed(1), requests, received, dropped, missing, rss_mb: Math.round(process.memoryUsage().rss / 1e6),
    })
    if (missing !== 0 || unique !== received || (name === 'steady' && dropped > 0)) failed = true
  }

  const off = createLens({ token: '', console: false })
  const t = performance.now()
  for (let i = 0; i < 1e6; i++) off.info('request finished', fields)
  console.log({ unconfigured_ns_per_call: +(performance.now() - t).toFixed(1) })
  await worker.terminate()
  process.exit(failed ? 1 : 0)
}
