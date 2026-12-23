// Page life cycle with a small stand-in for the DOM. It is set up before the import, as in a real page.
import assert from 'node:assert/strict'
import { afterEach, beforeEach, test } from 'node:test'

const page = new EventTarget()
globalThis.window = globalThis
globalThis.document = { visibilityState: 'visible' }
globalThis.location = { pathname: '/cart' }
globalThis.addEventListener = page.addEventListener.bind(page)
let beacons
let accept = true
Object.defineProperty(globalThis, 'navigator', {
  configurable: true,
  value: { userAgent: 'test-browser', sendBeacon: (url, blob) => accept && beacons.push({ url, blob }) > 0 },
})
const { configureBrowser, lens, reportWebVitals } = await import('@yvescomputer/lens/browser')

let requests
beforeEach(() => {
  beacons = []
  requests = []
  accept = true
  document.visibilityState = 'visible'
  globalThis.fetch = async (url, init) => {
    requests.push({ url, ...init })
    return new Response('{}')
  }
})
afterEach(() => lens.close())

const lines = (text) => text.split('\n').map((l) => JSON.parse(l))
const hide = () => {
  document.visibilityState = 'hidden'
  page.dispatchEvent(new Event('visibilitychange'))
}

test('with an endpoint: no token anywhere, a beacon when the page is hidden', async () => {
  configureBrowser({ endpoint: '/api/lens', service: 'web', captureErrors: false })
  lens.info('a')
  lens.info('b')
  hide()
  assert.equal(requests.length, 0)
  assert.equal(beacons.length, 1)
  assert.equal(beacons[0].url, '/api/lens')
  assert.equal(beacons[0].blob.type, 'application/x-ndjson')
  assert.deepEqual(lines(await beacons[0].blob.text()).map((e) => e.message), ['a', 'b'])
  lens.info('c')
  await lens.flush()
  assert.deepEqual(requests[0].headers, { 'Content-Type': 'application/x-ndjson' })
  assert.equal(requests[0].keepalive, true)
})

test('with a token: fetch with keepalive, also when the page goes away', async () => {
  configureBrowser({ token: 'lens_x', url: 'https://example.com', captureErrors: false })
  lens.info('a')
  page.dispatchEvent(new Event('pagehide'))
  assert.equal(beacons.length, 0)
  assert.equal(requests.length, 1)
  assert.equal(requests[0].keepalive, true)
  assert.equal(requests[0].headers.Authorization, 'Bearer lens_x')
  assert.equal(requests[0].headers['User-Agent'], undefined)
  assert.equal(lines(requests[0].body)[0].message, 'a')
})

test('what does not fit in a beacon goes the normal way', async () => {
  configureBrowser({ endpoint: '/api/lens', captureErrors: false })
  for (let i = 0; i < 10; i++) lens.info('big', { i, pad: 'a'.repeat(10_000) })
  hide()
  await lens.flush()
  const seen = [...lines(await beacons[0].blob.text()), ...requests.flatMap((r) => lines(r.body))]
  assert.ok(beacons[0].blob.size <= 60_000)
  assert.deepEqual(seen.map((e) => e.i), Array.from({ length: 10 }, (_, i) => i))
})

test('uncaught errors, rejections and web vitals', async () => {
  configureBrowser({ endpoint: '/api/lens' })
  page.dispatchEvent(Object.assign(new Event('error'), { message: 'Uncaught TypeError: x', error: new TypeError('x'), filename: 'app.js', lineno: 3, colno: 7 }))
  page.dispatchEvent(Object.assign(new Event('unhandledrejection'), { reason: new Error('later') }))
  reportWebVitals({ id: 'v1', name: 'LCP', value: 1200, rating: 'good', navigationType: 'navigate' })
  await lens.flush()
  const [a, b, c] = lines(requests[0].body)
  assert.deepEqual([a.level, a.message, a.error.type, a.source, a.line, a.page], ['error', 'Uncaught TypeError: x', 'TypeError', 'app.js', 3, '/cart'])
  assert.deepEqual([b.message, b.error.message], ['Unhandled promise rejection', 'later'])
  assert.deepEqual([c.message, c.kind, c.name, c.value, c.rating], ['web vital LCP', 'web_vital', 'LCP', 1200, 'good'])
})
