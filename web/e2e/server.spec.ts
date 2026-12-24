// The same first minutes as account.spec.ts, on a real server with its own copy of the web app:
//   make build && cd web && LENSD=../bin/lensd pnpm e2e server
import { execFileSync, spawn, type ChildProcess } from 'node:child_process'
import { createHmac } from 'node:crypto'
import { mkdtempSync, rmSync } from 'node:fs'
import { createServer } from 'node:net'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { sampleLogs } from '../src/demo/data'
import { expect, explore, rows, test } from './test'

const lensd = process.env.LENSD && resolve(process.env.LENSD)
test.skip(!lensd, 'LENSD is not set')
test.setTimeout(90_000)

let server: ChildProcess
let origin = ''
let output = ''
let dir = ''

const freePort = () =>
  new Promise<number>((done) => {
    const s = createServer().listen(0, '127.0.0.1', () => {
      const { port } = s.address() as { port: number }
      s.close(() => done(port))
    })
  })

test.beforeAll(async () => {
  dir = mkdtempSync(join(process.env.LENS_TMP ?? tmpdir(), 'lens-web-'))
  const port = await freePort()
  origin = `http://127.0.0.1:${port}`
  execFileSync(lensd!, ['keygen', join(dir, 'root.key')])
  server = spawn(lensd!, [], { env: { ...process.env, LENS_DATA: join(dir, 'data'), LENS_ROOT_KEY_FILE: join(dir, 'root.key'), LENS_LISTEN: `127.0.0.1:${port}`, LENS_ORIGIN: origin, LENS_MAIL_MODE: 'log', LENS_QUERY_MEMORY_MB: '512', LENS_QUERY_THREADS: '2' } })
  for (const stream of [server.stdout!, server.stderr!]) stream.on('data', (d) => (output += d))
  await expect.poll(() => fetch(`${origin}/healthz`).then((r) => r.ok, () => false), { timeout: 20_000 }).toBe(true)
})
test.afterAll(async () => {
  if (server && server.exitCode === null) {
    const gone = new Promise((done) => server.once('exit', done))
    server.kill()
    await gone
  }
  if (dir) rmSync(dir, { recursive: true, force: true })
})

function totp(secret: string, at = Date.now()): string {
  const bits = [...secret].map((c) => 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(c).toString(2).padStart(5, '0')).join('')
  const key = Buffer.from(bits.match(/.{8}/g)!.map((b) => parseInt(b, 2)))
  const counter = Buffer.alloc(8)
  counter.writeBigUInt64BE(BigInt(Math.floor(at / 30_000)))
  const mac = createHmac('sha1', key).update(counter).digest()
  return String((mac.readUInt32BE(mac[19]! & 15) & 0x7fffffff) % 1e6).padStart(6, '0')
}

test('signs up, sends logs, explores, watches and protects the account', async ({ page }) => {
  const [email, password] = ['ada@example.com', 'correct horse battery staple']
  const started = Date.now()
  await page.goto(`${origin}/signup`)
  await page.getByLabel('Name').fill('Ada')
  await page.getByLabel('Email').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Create account' }).click()
  await expect(page.getByRole('heading', { name: 'Check your mail' })).toBeVisible()
  const code = () => /\b\d{6}\b/.exec(output.slice(output.indexOf(email)))?.[0]
  await expect.poll(code).toBeTruthy()
  await page.getByLabel('Code').fill(code()!)

  // An agent on this machine follows the link that the page shows.
  await expect(page.locator('.prompt-line')).toContainText('/setup/lenst_')
  const link = /http\S+/.exec(await page.locator('.prompt-line').innerText())![0]
  const guide = await (await fetch(link)).text()
  expect(guide).toContain('monitors and dashboards')
  expect(guide).toContain(`${origin}/v1/setups/claim`)
  const send = (path: string, body: unknown, bearer = '') =>
    fetch(origin + path, { method: 'POST', headers: { 'Content-Type': 'application/json', ...(bearer && { Authorization: `Bearer ${bearer}` }) }, body: JSON.stringify(body) })
  const env = await (await send('/v1/setups/claim', { code: link.split('/').pop(), app: 'cart', agent: 'Codex' })).text()
  const value = (name: string) => new RegExp(`^${name}=(.+)$`, 'm').exec(env)![1]!
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Codex is in.')
  const report = (step: string, note: string, more = {}) => send('/v1/setups/steps', { step, note, ...more }, value('LENS_AGENT_TOKEN'))
  await report('look', 'A Go service with 3 routes')
  await report('install', 'slog goes to Lens now')
  expect((await send('/v1/ingest/cart', [{ level: 'info', service: 'cart', message: 'request finished', duration_ms: 12 }], value('LENS_TOKEN'))).status).toBe(200)
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('First log arrived.')
  await report('event', 'GET /cart arrived')
  expect((await send('/v1/monitors', { name: 'Cart errors', query: "['cart'] | where level == 'error' | count", window: '5m', interval: '1m', op: '>', threshold: 5 }, value('LENS_AGENT_TOKEN'))).status).toBe(201)
  await report('watch', 'Mails you above 5 errors')
  await expect(page.getByRole('link', { name: 'Cart errors' })).toBeVisible()
  await report('done', 'All set', { questions: [{ ask: 'How slow is it?', query: "['cart'] | summarize p95 = percentile(duration_ms, 95)" }] })
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('cart is talking.')
  await expect(page.getByRole('link', { name: /How slow is it/ })).toBeVisible()
  await page.getByRole('button', { name: 'End this setup' }).click()
  await page.getByRole('button', { name: 'End setup' }).click()
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Hand it to your agent.')
  expect((await send('/v1/ingest/cart', [{ message: 'too late' }], value('LENS_TOKEN'))).status).toBe(401)

  await page.getByRole('tab', { name: 'Do it yourself' }).click()
  await page.getByLabel('Dataset').fill('web')
  await page.getByRole('button', { name: 'Create token' }).click()
  await expect(page.locator('.code pre').first()).not.toContainText('YOUR_TOKEN')
  const token = /lens_[\w-]+/.exec(await page.locator('.code pre').first().innerText())![0]
  await page.getByRole('button', { name: 'Send a test log from here' }).click()
  await expect(page.getByRole('heading', { name: 'It works' })).toBeVisible()
  await page.getByRole('link', { name: /in Explore/ }).click()
  await expect(rows(page)).toHaveCount(1)
  expect(Date.now() - started).toBeLessThan(60_000)

  // This server sells nothing.
  await page.goto(`${origin}/app/settings/plan`)
  await expect(page.getByText('This server does not sell plans.')).toBeVisible()

  const events = sampleLogs(Date.now(), 2 * 36e5, 6000).map(({ _id, attrs, ...e }) => ({ ...e, ...attrs }))
  const sent = await fetch(`${origin}/v1/ingest/shop`, { method: 'POST', headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' }, body: JSON.stringify(events) })
  expect(await sent.json()).toMatchObject({ failed: 0, ingested: events.length })

  await page.goto(origin + explore("['shop']\n| where level == \"error\""))
  await rows(page).first().click()
  await page.getByRole('button', { name: 'Trace', exact: true }).click()
  await expect(page.getByRole('complementary', { name: 'Trace' })).toContainText('3 services')
  await page.getByRole('tab', { name: 'Patterns' }).click()
  await expect(page.getByRole('button', { name: /charge failed for/ })).toBeVisible()
  await page.goto(origin + explore("['shop']", '&range=30m&tab=compare'))
  await expect(page.getByRole('row', { name: /error\.type: ProviderTimeout/ })).toContainText('new')
  await page.goto(origin + explore("['shop']\n| wher level"))
  await expect(page.getByRole('alert')).toContainText('Did you mean where?')

  await page.goto(origin + explore("['shop']\n| where level == \"error\"", '&live=1'))
  await expect(page.locator('.explore-status')).toContainText('Live')
  await fetch(`${origin}/v1/ingest/shop`, { method: 'POST', headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' }, body: JSON.stringify([{ level: 'error', message: 'sent while watching' }, { level: 'info', message: 'not an error' }]) })
  await expect(rows(page).first()).toContainText('sent while watching')

  await page.goto(`${origin}/app/dashboards`)
  await page.getByRole('button', { name: 'New dashboard' }).first().click()
  await page.getByLabel('Name').fill('Shop')
  await page.getByRole('button', { name: 'Create', exact: true }).click()
  await expect(page.locator('.board .chart').first()).toBeVisible()
  await expect(page.locator('.board').getByRole('alert')).toHaveCount(0)

  await page.goto(`${origin}/app/monitors/new?q=${encodeURIComponent("['shop']\n| where level == \"error\"")}`)
  await page.getByLabel('Name').fill('Any error')
  await expect(page.getByText(/Would have alerted/)).toBeVisible()
  await page.getByRole('button', { name: 'Start watching' }).click()
  await expect(page.getByRole('heading', { name: 'Any error' })).toBeVisible()

  await page.goto(`${origin}/app/settings/security`)
  await page.getByRole('button', { name: 'Turn on' }).click()
  await page.getByLabel('Your password').fill(password)
  await page.getByRole('button', { name: 'Continue' }).click()
  const secret = (await page.locator('.secret code').innerText()).replace(/\s/g, '')
  await page.getByLabel('6 digits from the app').fill(totp(secret))
  await page.getByRole('button', { name: 'I saved them' }).click()
  await page.getByRole('button', { name: 'Account' }).click()
  await page.getByRole('button', { name: 'Sign out' }).click()
  await page.getByLabel('Email').fill(email)
  await page.getByLabel('Password').fill(password)
  await page.getByRole('button', { name: 'Sign in' }).click()
  // The code of this half minute is used up.
  await page.getByLabel('Code').fill(totp(secret, Date.now() + 30_000))
  await expect(page).toHaveURL(/\/app/)

  await page.goto(`${origin}/app/datasets/web`)
  await page.getByRole('button', { name: 'Delete web' }).click()
  await page.getByLabel('Type web to confirm').fill('web')
  await page.getByRole('button', { name: 'Delete for good' }).click()
  await expect(page.getByRole('link', { name: 'web' })).toHaveCount(0)

  await page.goto(`${origin}/docs/security`)
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Security')
})
