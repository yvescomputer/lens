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

test('a dead server delays exit only a little', async () => {
  const r = await child('http://127.0.0.1:9', `lens.info('x')`)
  assert.equal(r.status, 0)
  assert.ok(r.ms < 12_000, `${r.ms} ms`)
})

test('process.exit() with events queued says so', async () => {
  const server = await fakeServer()
  const r = await child(server.url, `lens.info('x'); process.exit(0)`)
  await server.stop()
  assert.match(r.err, /lens: 1 events were not sent/)
})
