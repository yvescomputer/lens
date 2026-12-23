// What happens to queued events when the process ends, in a real child process.
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { test } from 'node:test'
import { fakeServer } from './server.mjs'

function child(url, code, signalWhen) {
  return new Promise((resolve) => {
    const start = performance.now()
    const p = spawn(process.execPath, ['--input-type=module', '-e', `import { lens } from '@yvescomputer/lens'\n${code}`], {
      cwd: new URL('..', import.meta.url).pathname,
      env: { ...process.env, LENS_URL: url, LENS_TOKEN: 't', LENS_SERVICE: 'child' },
    })
    let out = ''
    let err = ''
    p.stdout.on('data', (d) => {
      out += d
      if (signalWhen && out.includes('ready')) p.kill(signalWhen)
    })
    p.stderr.on('data', (d) => (err += d))
    p.on('exit', (status, signal) => resolve({ status, signal, out, err, ms: performance.now() - start }))
  })
}

test('a script that just ends delivers its events', async () => {
  const server = await fakeServer()
  const r = await child(server.url, `for (let i = 0; i < 3; i++) lens.info('x')`)
  await server.stop()
  assert.equal(r.status, 0, r.err)
  assert.equal(server.delivered().length, 3)
  assert.equal(server.delivered()[0].service, 'child')
})

test('an idle logger does not keep the process alive', async () => {
  const server = await fakeServer()
  const r = await child(server.url, `lens.info('x'); await lens.flush(); lens.enabled('info')`)
  await server.stop()
  assert.equal(r.status, 0)
  assert.ok(r.ms < 1500, `${r.ms} ms`)
})

for (const signal of ['SIGTERM', 'SIGINT']) {
  test(`${signal} delivers, then ends the process with the same signal`, async () => {
    const server = await fakeServer()
    const r = await child(server.url, `setInterval(() => {}, 1000); lens.info('x'); console.log('ready')`, signal)
    await server.stop()
    assert.equal(server.delivered().length, 1)
    assert.equal(r.signal, signal)
  })
}

test('the app keeps control when it handles SIGTERM itself', async () => {
  const server = await fakeServer()
  const r = await child(
    server.url,
    `setInterval(() => {}, 1000); process.on('SIGTERM', async () => { lens.info('bye'); await lens.close(); process.exit(3) }); lens.info('x'); console.log('ready')`,
    'SIGTERM',
  )
  await server.stop()
  assert.deepEqual(server.delivered().map((e) => e.message), ['x', 'bye'])
  assert.equal(r.status, 3)
})

test('an app that exits at once on SIGTERM delivers every event once', async () => {
  const server = await fakeServer()
  const r = await child(server.url, `setInterval(() => {}, 1000); process.on('SIGTERM', () => process.exit(0)); lens.info('x'); console.log('ready')`, 'SIGTERM')
  await server.stop()
  assert.equal(r.status, 0)
  assert.equal(server.delivered().length, 1)
})

test('a dead server delays exit only a little', async () => {
  const r = await child('http://127.0.0.1:9', `lens.info('x')`)
  assert.equal(r.status, 0)
  assert.ok(r.ms < 12_000, `${r.ms} ms`)
})

test('process.exit() and a crash still deliver what is queued', async () => {
  const server = await fakeServer()
  const exited = await child(server.url, `for (let i = 0; i < 1200; i++) lens.info('x', { i }); process.exit(7)`)
  assert.equal(exited.status, 7)
  assert.equal(exited.err, '')
  assert.equal(new Set(server.delivered().map((e) => e._id)).size, 1200)
  assert.ok(server.requests.every((r) => r.headers.authorization === 'Bearer t' && r.events.length <= 500))
  const crashed = await child(server.url, `lens.fatal('last words'); setImmediate(() => { throw new Error('crash') })`)
  await server.stop()
  assert.equal(crashed.status, 1)
  assert.match(crashed.err, /Error: crash/)
  assert.equal(server.delivered().at(-1).message, 'last words')
})

test('process.exit() without a server says what was lost and does not hang', async () => {
  const server = await fakeServer([{ hang: true }])
  const hanging = await child(server.url, `lens.info('x'); process.exit(0)`)
  await server.stop()
  assert.match(hanging.err, /lens: 1 events were not sent/)
  assert.ok(hanging.ms < 5000, `${hanging.ms} ms`)
  const dead = await child('http://127.0.0.1:9', `lens.info('x'); process.exit(0)`)
  assert.match(dead.err, /lens: 1 events were not sent/)
})

// pino blocks the main thread while its worker ends, so this only works from outside that process.
test('the pino worker transport delivers when the script ends', async () => {
  const server = await fakeServer()
  const r = await child(
    server.url,
    `import pino from 'pino'
    const log = pino(pino.transport({ target: '@yvescomputer/lens/pino', options: { flushIntervalMs: 60000 } }))
    for (let i = 0; i < 2000; i++) log.info({ i }, 'x')`,
  )
  await server.stop()
  assert.equal(r.status, 0, r.err)
  assert.deepEqual(server.delivered().map((e) => e.i), Array.from({ length: 2000 }, (_, i) => i))
  assert.equal(server.delivered()[0].service, 'child')
})

test('a once() signal handler of the app stays in charge, and signal-exit style listeners still exit', async () => {
  const server = await fakeServer()
  const once = await child(
    server.url,
    `process.once('SIGTERM', () => setTimeout(() => process.exit(4), 300)); lens.info('x'); console.log('ready'); setInterval(() => {}, 1000)`,
    'SIGTERM',
  )
  assert.equal(once.status, 4)
  assert.equal(server.delivered().length, 1)
  const last = await child(
    server.url,
    `lens.info('y')
    const only = () => { if (process.listeners('SIGTERM').length === 1) { process.removeListener('SIGTERM', only); process.kill(process.pid, 'SIGTERM') } }
    process.on('SIGTERM', only); console.log('ready'); setInterval(() => {}, 1000)`,
    'SIGTERM',
  )
  await server.stop()
  assert.equal(last.signal, 'SIGTERM')
})
