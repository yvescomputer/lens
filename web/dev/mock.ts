// The Lens API in memory, for `pnpm dev` and the browser tests. Sign in with any email and
// password; the code is always 123456. The address new@example.com has no data yet.
import { readFileSync } from 'node:fs'
import type { IncomingMessage, ServerResponse } from 'node:http'
import type { Connect } from 'vite'
import { ApiError, type Dashboard, type LogEvent, type LogSource, type Monitor, type NewToken, type SavedQuery, type Setup, type SetupStep, type Token } from '../src/api'
import { INCIDENT_MS, random, sampleLogs } from '../src/demo/data'
import { MemorySource } from '../src/demo/source'
import { statOf } from '../src/charts/model'
import { PLANS } from '../src/lib/plans'
import { duration } from '../src/lib/time'
import { source as datasetOf } from '../src/lql/edit'

type Body = Record<string, any>
interface Req {
  id: string
  sub: string
  body: Body
  query: URLSearchParams
  world: World
}
type Handler = (r: Req, res: ServerResponse) => unknown

const fail = (status: number, code: string, message: string, hint = '') => {
  throw new ApiError(status, code, message, hint)
}
const iso = (ago = 0) => new Date(Date.now() - ago).toISOString()
let serial = 1
const id = (prefix: string) => `${prefix}_${(Date.now().toString(36) + (serial++).toString(36)).padStart(16, '0')}`
const secret = (prefix: string) => prefix + Array.from({ length: 43 }, () => 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789'[Math.floor(Math.random() * 57)]).join('')

interface Stored {
  source: MemorySource
  description: string
  retention: number
  created: string
}

/** Everything one account sees. */
class World {
  datasets = new Map<string, Stored>()
  tokens: Token[] = []
  saved: SavedQuery[] = []
  dashboards: Dashboard[] = []
  monitors: Monitor[] = []
  invites: Body[] = []
  grants: Body[] = []
  audit: Body[] = []
  setups: Setup[] = []
  billing = { plan: 'free' as 'free' | 'pro' | 'ultra', limit: 0 }
  sessions: Body[]
  members: Body[]
  user: Body
  org: Body
  constructor(email: string, full: boolean) {
    this.user = { id: 'usr_ada', email, name: full ? 'Ada Lovelace' : 'New Person', two_factor: false, created_at: iso(4e9) }
    this.org = { id: 'org_shop', name: full ? 'Example Shop' : 'New Person', role: 'owner' }
    this.members = [{ user_id: 'usr_ada', email, name: this.user.name, role: 'owner', two_factor: false }]
    this.sessions = [
      { id: 'ses_1', client: 'web', ip: '203.0.113.7', user_agent: 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/149.0 Safari/537.36', created_at: iso(3e8), last_seen_at: iso(1e4), current: true },
      { id: 'ses_2', client: 'ios', ip: '198.51.100.23', user_agent: 'Lens/1.0 iOS/20.1', created_at: iso(9e8), last_seen_at: iso(7e6), current: false },
    ]
    this.note('session.created', '')
    if (full) this.fill()
  }
  note(action: string, target: string, meta: Body | null = null, ago = 0) {
    this.audit.unshift({ id: id('aud'), time: iso(ago), actor: this.user.email, actor_kind: 'session', action, target, ip: '203.0.113.7', meta })
    this.audit.sort((a, b) => String(b.time).localeCompare(String(a.time)))
  }
  add(name: string, events: LogEvent[], live: boolean, description = '', retention = 30) {
    this.datasets.set(name, { source: new MemorySource(name, events, live), description, retention, created: iso(5e9) })
  }
  fill() {
    const now = Date.now()
    this.add('shop', [...sampleLogs(now - 6 * 36e5, 18 * 36e5, 8000, 3), ...sampleLogs(now, 6 * 36e5, 24_000)].filter((e, i, all) => !i || all[i - 1]!._time <= e._time), true, 'Web shop, all services')
    this.add('staging', sampleLogs(now - INCIDENT_MS * 4, 36e5, 400, 11).map((e) => ({ ...e, _id: `s${e._id}` })), false, 'Preview deployments', 7)
    this.members.push(
      { user_id: 'usr_g', email: 'grace@example.com', name: 'Grace Hopper', role: 'admin', two_factor: true },
      { user_id: 'usr_l', email: 'linus@example.com', name: 'Linus P.', role: 'member', two_factor: false },
    )
    this.tokens.push(
      { id: 'tok_1', name: 'web production', prefix: 'lens_Qm3xZk', scopes: ['ingest'], datasets: ['shop'], created_at: iso(4e9), last_used_at: iso(4e3), expires_at: null, created_by: this.user.email },
      { id: 'tok_2', name: 'claude code', prefix: 'lens_h7TpVa', scopes: ['query'], datasets: [], created_at: iso(1e9), last_used_at: iso(5e6), expires_at: iso(-3e9), created_by: 'grace@example.com' },
    )
    this.grants.push({ id: 'gr_1', client_name: 'Claude', redirect_host: 'claude.ai', scopes: ['query'], created_at: iso(8e8), last_used_at: iso(6e5), created_by: this.user.email })
    this.saved.push(
      { id: 'sav_1', name: 'Failed checkouts', query: "['shop']\n| where level == \"error\" and service == \"checkout\"", range: '6h', created_at: iso(3e9) },
      { id: 'sav_2', name: 'Slow requests by path', query: "['shop']\n| where service == \"web\"\n| summarize p95 = percentile(duration_ms, 95), n = count() by http.path\n| sort by p95 desc", range: '24h', created_at: iso(2e9) },
    )
    this.dashboards.push({
      id: 'dash_1', name: 'Shop health', range: '6h', panels: [
        { id: 'p1', title: 'Events by level', query: "['shop']\n| summarize n = count() by bin_auto(_time), level", viz: 'bar', w: 8, h: 3 },
        { id: 'p2', title: 'Failed checkouts', query: "['shop']\n| where service == \"checkout\" and level == \"error\"\n| summarize failed = count()", viz: 'stat', w: 4, h: 3 },
        { id: 'p3', title: 'p95 duration by service', query: "['shop']\n| where isnotnull(duration_ms)\n| summarize p95 = percentile(duration_ms, 95) by bin_auto(_time), service", viz: 'line', w: 6, h: 3 },
        { id: 'p4', title: 'Busiest paths', query: "['shop']\n| where service == \"web\"\n| summarize requests = count() by http.path\n| top 8 by requests", viz: 'bar', w: 6, h: 3 },
        { id: 'p5', title: 'Latest errors', query: "['shop']\n| where level == \"error\"\n| project _time, service, message\n| take 20", viz: 'table', w: 12, h: 3 },
      ],
    })
    const base = { window: '5m', interval: '1m', enabled: true, notify: { emails: [this.user.email] }, last_checked_at: iso(2e4) }
    this.monitors.push(
      { ...base, id: 'mon_1', name: 'Checkout errors', query: "['shop']\n| where service == \"checkout\" and level == \"error\"\n| summarize errors = count()", op: '>', threshold: 3, state: 'firing', last_value: 11, state_since: iso(INCIDENT_MS - 1e5) },
      { ...base, id: 'mon_2', name: 'Traffic dropped', query: "['shop']\n| where service == \"web\"\n| summarize n = count()", op: '<', threshold: 5, state: 'ok', last_value: 212, state_since: iso(4e8) },
    )
    this.note('token.created', 'tok_2', { name: 'claude code', scopes: ['query'] }, 1e9)
    this.note('member.role_changed', 'grace@example.com', { role: 'admin' }, 2e9)
  }
  get(name: string): Stored {
    return this.datasets.get(name) ?? fail(404, 'dataset_not_found', `There is no dataset named "${name}".`, this.datasets.size ? `Available: ${[...this.datasets.keys()].join(', ')}.` : 'Send a log to create it.')
  }
  async describe(name: string) {
    const d = this.get(name)
    const [s] = await d.source.datasets()
    return { ...s, description: d.description, retention_days: d.retention, created_at: d.created }
  }
}

const GB = 1e9
const planLimits = (w: World) => {
  const p = plans.find((x) => x.id === w.billing.plan)!
  return { ingest_bytes_month: p.ingest_bytes_month, retention_days: p.retention_days, datasets: p.datasets }
}
const plans = PLANS.map((p) => ({ id: p.id, name: p.name, price_cents: Math.round(p.price * 100), ingest_bytes_month: p.gb * GB, retention_days: p.days, datasets: p.id === 'free' ? 20 : p.id === 'pro' ? 200 : 1000, extra_cents_per_gb: Math.round(p.extra * 100) }))
const bill = (w: World) => ({
  for_sale: true, plan: w.billing.plan, status: w.billing.plan === 'free' ? '' : 'active', ends: false, period_end: w.billing.plan === 'free' ? null : iso(-2e9),
  has_invoices: w.billing.plan !== 'free', extra: { limit_cents: w.billing.limit, used_cents: 0 }, plans,
})

const session = (w: World) => ({ status: 'ok', user: w.user, orgs: [w.org] })

async function check(w: World, m: Monitor) {
  const r = await w.get(datasetOf(m.query)).source.query({ query: m.query, start: `now-${m.window}`, end: 'now' })
  const value = statOf(r)
  const hit = { '>': (a: number) => a > m.threshold, '>=': (a: number) => a >= m.threshold, '<': (a: number) => a < m.threshold, '<=': (a: number) => a <= m.threshold, '==': (a: number) => a === m.threshold }[m.op]
  return { value, threshold: m.threshold, op: m.op, state: value !== null && hit(value) ? ('firing' as const) : ('ok' as const) }
}

const byId = <T extends { id: string }>(list: T[], key: string): T => list.find((x) => x.id === key) ?? fail(404, 'not_found', 'This does not exist any more.', 'Reload the page.')
const drop = <T extends { id: string }>(list: T[], key: string) => void list.splice(list.indexOf(byId(list, key)), 1)

const routes: Record<string, Handler> = {
  'GET /v1/me': ({ world: w }) => ({ user: w.user, orgs: [w.org] }),
  'PATCH /v1/me': ({ world: w, body }) => Object.assign(w.user, body),
  'DELETE /v1/me': ({ body }) => (body.password === 'wrong' ? fail(403, 'wrong_password', 'The password is wrong.', 'Try again, or reset it.') : undefined),
  'POST /v1/me/password': ({ body, world }) => (body.current === 'wrong' ? fail(403, 'wrong_password', 'The password is wrong.', 'Try again, or reset it.') : world.note('user.password_changed', '')),
  'POST /v1/me/2fa/setup': ({ world: w }) => ({ secret: 'JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP', otpauth_uri: `otpauth://totp/Lens:${encodeURIComponent(w.user.email)}?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP&issuer=Lens` }),
  'POST /v1/me/2fa/enable': ({ body, world }) => {
    if (body.code !== '123456') fail(400, 'invalid_code', 'The code does not match.', 'Check the clock of your phone and use the newest code.')
    world.user.two_factor = true
    return { recovery_codes: Array.from({ length: 10 }, (_, i) => `${(0xa1b2c + i * 70657).toString(16)}-${(0x9f3d1 - i * 31337).toString(16)}`) }
  },
  'POST /v1/me/2fa/disable': ({ world }) => void (world.user.two_factor = false),
  'POST /v1/me/2fa/recovery-codes': () => ({ recovery_codes: Array.from({ length: 10 }, (_, i) => `${(0xb1b2c + i * 70657).toString(16)}-${(0x8f3d1 - i * 31337).toString(16)}`) }),
  'GET /v1/me/sessions': ({ world }) => ({ items: world.sessions }),
  'DELETE /v1/me/sessions/:id': ({ world, id }) => drop(world.sessions as { id: string }[], id),
  'PATCH /v1/orgs/:id': ({ world, body }) => Object.assign(world.org, body),
  'GET /v1/members': ({ world }) => ({ items: world.members }),
  'PATCH /v1/members/:id': ({ world, id, body }) => Object.assign(world.members.find((m) => m.user_id === id)!, body),
  'DELETE /v1/members/:id': ({ world, id }) => void (world.members = world.members.filter((m) => m.user_id !== id)),
  'GET /v1/invites': ({ world }) => ({ items: world.invites }),
  'POST /v1/invites': ({ world, body }) => {
    const invite = { id: id('inv'), ...body, created_at: iso(), expires_at: iso(-7 * 864e5) }
    world.invites.unshift(invite)
    return invite
  },
  'DELETE /v1/invites/:id': ({ world, id }) => drop(world.invites as { id: string }[], id),
  'POST /v1/invites/accept': ({ world }) => ({ org: world.org }),
  'GET /v1/tokens': ({ world }) => ({ items: world.tokens }),
  'POST /v1/tokens': ({ world: w, body }) => {
    const b = body as NewToken
    if (!b.name) fail(400, 'invalid_name', 'The token name is not valid.', 'Use 1 to 80 printable characters and no links.')
    const token = secret('lens_')
    const t: Token = { id: id('tok'), name: b.name, prefix: token.slice(0, 11), scopes: b.scopes, datasets: b.datasets ?? [], created_at: iso(), last_used_at: null, expires_at: b.expires_in_days ? iso(-b.expires_in_days * 864e5) : null, created_by: w.user.email }
    w.tokens.unshift(t)
    w.note('token.created', t.id, { name: b.name, scopes: b.scopes })
    return { token, ...t }
  },
  'DELETE /v1/tokens/:id': ({ world, id }) => drop(world.tokens, id),
  'GET /v1/audit': ({ world, query }) => {
    const at = world.audit.findIndex((a) => a.id === query.get('before')) + 1
    return { items: world.audit.slice(at, at + Number(query.get('limit') ?? 50)) }
  },
  'GET /v1/usage': ({ world }) => ({ plan: world.billing.plan, period: iso().slice(0, 7), ingested_bytes: world.datasets.size ? 1.84e9 : 0, ingested_events: world.datasets.size ? 4_310_000 : 0, stored_bytes: world.datasets.size ? 1.21e8 : 0, limits: planLimits(world) }),
  'GET /v1/billing': ({ world }) => bill(world),
  'POST /v1/billing/checkout': ({ world, body }) => {
    world.billing.plan = body.plan
    return { url: `/app/settings/plan?paid=${body.plan}` }
  },
  'POST /v1/billing/plan': ({ world, body }) => {
    world.billing.plan = body.plan
    return bill(world)
  },
  'POST /v1/billing/portal': () => ({ url: '/app/settings/plan?back' }),
  'PUT /v1/billing/extra': ({ world, body }) => {
    world.billing.limit = body.limit_cents
    return bill(world)
  },
  'GET /v1/setups': ({ world }) => ({ items: world.setups.map(({ url: _, prompt: __, ...s }) => s) }),
  'POST /v1/setups': ({ world, body }) => {
    const url = `http://127.0.0.1/setup/${secret('lenst_')}`
    const s: Setup = { id: id('set'), url, prompt: `Set up Lens in this project. Read https://lens.yves.computer${new URL(url).pathname} and follow it.`, manage: !!body.manage, created_at: iso(), expires_at: iso(-18e5), claimed_at: null, agent: '', app: '', same_network: true, steps: [], questions: [] }
    world.setups.unshift(s)
    return s
  },
  'DELETE /v1/setups/:id': ({ world, id }) => drop(world.setups, id),
  // What the agent calls. The real ones take a code and a token, here it is the newest setup.
  'POST /v1/setups/claim': ({ world, body }) => void Object.assign(world.setups[0]!, { claimed_at: iso(), agent: body.agent, app: body.app, same_network: body.same_network ?? true }),
  'POST /v1/setups/steps': ({ world, body }) => {
    const s = world.setups[0]!
    s.steps.push({ step: body.step as SetupStep, note: body.note, time: iso() })
    if (body.questions) s.questions = body.questions
    return { status: 'ok' }
  },
  'GET /v1/oauth/grants': ({ world }) => ({ items: world.grants }),
  'DELETE /v1/oauth/grants/:id': ({ world, id }) => drop(world.grants as { id: string }[], id),
  'GET /v1/oauth/requests/:id': ({ id }) => (id === 'gone' ? fail(404, 'not_found', 'This request has expired.', 'Start again in the app.') : { client_name: 'Claude Code', redirect_uri: 'http://127.0.0.1:41799/callback', redirect_host: '127.0.0.1:41799', scopes: ['query', 'manage'], org_id: 'org_shop', expires_at: iso(-6e5) }),
  'POST /v1/oauth/requests/:id': ({ body }) => ({ redirect_to: `/login?${body.approve ? 'code=abc' : 'error=access_denied'}` }),
  'GET /v1/oauth/device/:id': ({ id }) => (/^[A-Z0-9]{4}-?[A-Z0-9]{4}$/i.test(id) ? { user_code: id, client_name: 'Lens CLI', ip: '203.0.113.7', device: 'curl on Linux', same_network: true, created_at: iso(2e4), expires_at: iso(-6e5) } : fail(404, 'not_found', 'This code is wrong or has expired.', 'Run lens login again for a new one.')),
  'POST /v1/oauth/device/:id': () => ({ status: 'ok' }),

  'GET /v1/datasets': async ({ world }) => ({ items: await Promise.all([...world.datasets.keys()].map((n) => world.describe(n))) }),
  'POST /v1/datasets': ({ world, body }) => {
    if (!/^[a-z0-9][a-z0-9_-]{0,62}$/.test(body.name)) fail(400, 'invalid_dataset_name', `The dataset name "${body.name}" is not valid.`, 'Use a-z, 0-9, _ and -, for example web-prod.')
    if (world.datasets.has(body.name)) fail(409, 'dataset_exists', `A dataset named "${body.name}" exists already.`, 'Pick another name.')
    world.add(body.name, [], false, body.description, body.retention_days ?? 30)
    return world.describe(body.name)
  },
  'GET /v1/datasets/:id': ({ world, id }) => world.describe(id),
  'PATCH /v1/datasets/:id': ({ world, id, body }) => {
    const d = world.get(id)
    d.description = body.description ?? d.description
    d.retention = body.retention_days ?? d.retention
    return world.describe(id)
  },
  'DELETE /v1/datasets/:id': ({ world, id }) => void world.datasets.delete(id),
  'GET /v1/datasets/:id/fields': async ({ world, id }) => ({ items: await world.get(id).source.fields() }),
  'POST /v1/ingest/:id': ({ world, id: name, body }) => {
    if (!world.datasets.has(name)) world.add(name, [], false)
    const list = Array.isArray(body) ? body : [body]
    for (const e of list) {
      const { message, level = 'info', service, _time, trace_id, ...attrs } = e
      world.get(name).source.push({ _id: id('evt'), _time: _time ?? iso(), level, service, message, trace_id, attrs })
    }
    return { ingested: list.length, failed: 0, failures: [] }
  },
  'POST /v1/query': ({ world, body }) => world.get(datasetOf(body.query)).source.query(body as Parameters<LogSource['query']>[0]),
  'POST /v1/patterns': ({ world, body }) => world.get(body.dataset).source.patterns(body as Parameters<LogSource['patterns']>[0]),
  'POST /v1/compare': ({ world, body }) => world.get(body.dataset).source.compare(body as Parameters<LogSource['compare']>[0]),
  'GET /v1/datasets/:id/events/:sub/surrounding': async ({ world, id, sub, query }) => ({ items: await world.get(id).source.surrounding(id, sub, Number(query.get('before') ?? 20), Number(query.get('after') ?? 20)) }),
  'GET /v1/datasets/:id/traces/:sub': async ({ world, id, sub }) => ({ items: await world.get(id).source.trace(id, sub) }),
  'GET /v1/tail': ({ world, query }, res) => {
    const name = query.get('dataset') ?? ''
    const abort = new AbortController()
    const { source } = world.get(name)
    void source.tail(name, query.get('filter') ?? '', (e) => void res.write(`event: log\ndata: ${JSON.stringify(e)}\n\n`), abort.signal)
    res.setHeader('Content-Type', 'text/event-stream')
    res.write(': connected\n\n')
    res.on('close', () => abort.abort())
    return res
  },

  'GET /v1/saved': ({ world }) => ({ items: world.saved }),
  'POST /v1/saved': ({ world, body }) => {
    const s = { id: id('sav'), created_at: iso(), ...body } as SavedQuery
    world.saved.unshift(s)
    return s
  },
  'DELETE /v1/saved/:id': ({ world, id }) => drop(world.saved, id),
  'GET /v1/dashboards': ({ world }) => ({ items: world.dashboards }),
  'POST /v1/dashboards': ({ world, body }) => {
    const d = { id: id('dash'), panels: [], ...body } as unknown as Dashboard
    d.panels.forEach((p) => (p.id ||= id('pan')))
    world.dashboards.push(d)
    return d
  },
  'GET /v1/dashboards/:id': ({ world, id }) => byId(world.dashboards, id),
  'PATCH /v1/dashboards/:id': ({ world, id: key, body }) => {
    const d = Object.assign(byId(world.dashboards, key), body)
    d.panels.forEach((p) => (p.id ||= id('pan')))
    return d
  },
  'DELETE /v1/dashboards/:id': ({ world, id }) => drop(world.dashboards, id),
  'GET /v1/monitors': ({ world }) => ({ items: world.monitors }),
  'POST /v1/monitors': ({ world, body }) => {
    const m = { id: id('mon'), state: 'pending', last_value: null, last_checked_at: null, ...body, ...(body.notify?.webhook ? { webhook_secret: secret('whsec_') } : {}) } as Monitor
    world.monitors.push(m)
    return m
  },
  'GET /v1/monitors/:id': ({ world, id }) => byId(world.monitors, id),
  'PATCH /v1/monitors/:id': ({ world, id, body }) => Object.assign(byId(world.monitors, id), body),
  'DELETE /v1/monitors/:id': ({ world, id }) => drop(world.monitors, id),
  'GET /v1/monitors/:id/history': ({ world, id }) => {
    const m = byId(world.monitors, id)
    const r = random(5)
    const every = duration(m.interval)
    return {
      items: Array.from({ length: 120 }, (_, i) => {
        const firing = m.state === 'firing' && i * every < INCIDENT_MS - 9e4
        return { time: iso(2e4 + i * every), state: firing ? 'firing' : 'ok', value: firing ? Math.round(5 + r() * 9) : m.op === '<' ? Math.round(180 + r() * 60) : Math.round(r() * 1.4), notified: false }
      }),
    }
  },
  'POST /v1/monitors/:id/test': ({ world, id }) => check(world, byId(world.monitors, id)),
}

const table = Object.entries(routes).map(([key, run]) => {
  const [method, path] = key.split(' ') as [string, string]
  return { method, re: new RegExp(`^${path.replace(/:\w+/g, '([^/]+)')}$`), run }
})

async function read(req: IncomingMessage): Promise<Body> {
  const parts: Buffer[] = []
  for await (const c of req) parts.push(c as Buffer)
  const text = Buffer.concat(parts).toString()
  return text ? (JSON.parse(text) as Body) : {}
}

export function createMock(): Connect.NextHandleFunction {
  const worlds = new Map<string, World>()
  const world = (email: string) => {
    let w = worlds.get(email)
    if (!w) worlds.set(email, (w = new World(email, !email.startsWith('new'))))
    if (email.startsWith('big') && w.get('shop').source.events.length < 5e4) w.add('shop', sampleLogs(Date.now(), 6 * 36e5, 75_000), false)
    return w
  }
  return (req, res, next) => {
    const url = new URL(req.url ?? '/', 'http://mock')
    if (url.pathname.startsWith('/setup/')) {
      res.setHeader('Content-Type', 'text/markdown; charset=utf-8')
      return void res.end(readFileSync(new URL('../../internal/identity/setup.md', import.meta.url), 'utf8').replaceAll('{{ORIGIN}}', 'https://lens.yves.computer').replace(/\{\{\w+\}\}/g, ''))
    }
    if (!url.pathname.startsWith('/v1/')) return next()
    const answer = (status: number, body?: unknown) => {
      res.statusCode = body === undefined ? 204 : status
      res.setHeader('Content-Type', 'application/json')
      res.end(body === undefined ? undefined : JSON.stringify(body))
    }
    const signIn = (email: string) => {
      res.setHeader('Set-Cookie', `lens-mock=${encodeURIComponent(email)}; Path=/; SameSite=Lax`)
      answer(200, session(world(email)))
    }
    void (async () => {
      try {
        const body = req.method === 'GET' ? {} : await read(req)
        if (url.pathname.startsWith('/v1/auth/')) {
          switch (url.pathname.slice(9)) {
            case 'signup': return answer(202, { status: 'verify_email' })
            case 'verify-email': return body.code === '123456' ? signIn(body.email) : fail(400, 'invalid_code', 'The code is wrong or has expired.', 'Use the newest mail, or ask for a new code.')
            case 'login':
              if (body.password === 'wrong') fail(401, 'invalid_credentials', 'The email address or password is wrong.', 'Check both, or reset the password.')
              return body.email.startsWith('2fa') ? answer(200, { status: '2fa_required', challenge: body.email }) : signIn(body.email)
            case 'login/2fa': return body.code === '123456' ? signIn(body.challenge) : fail(401, 'invalid_code', 'The two-factor code is wrong or was already used.', 'Wait for the next code.')
            case 'logout':
              res.setHeader('Set-Cookie', 'lens-mock=; Path=/; Max-Age=0')
              return answer(204)
            case 'reset': return body.token === 'gone' ? fail(400, 'invalid_token', 'This reset link was used already or has expired.', 'Ask for a new one.') : answer(200, { status: 'ok' })
            default: return answer(202, { status: 'ok' })
          }
        }
        const email = decodeURIComponent(/lens-mock=([^;]+)/.exec(req.headers.cookie ?? '')?.[1] ?? '')
        if (!email) fail(401, 'unauthorized', 'This request needs a token or a session.', 'Sign in.')
        for (const { method, re, run } of table) {
          const m = method === req.method && re.exec(url.pathname)
          if (!m) continue
          const out = await run({ id: decodeURIComponent(m[1] ?? ''), sub: decodeURIComponent(m[2] ?? ''), body, query: url.searchParams, world: world(email) }, res)
          if (out !== res) answer(req.method === 'POST' ? 201 : 200, out)
          return
        }
        fail(404, 'route_not_found', `There is no route ${req.method} ${url.pathname}.`)
      } catch (e) {
        const x = e instanceof ApiError ? e : new ApiError(500, 'internal', String(e))
        if (!(e instanceof ApiError)) console.error(e)
        answer(x.status, { error: { code: x.code, message: x.message, hint: x.hint, position: x.position } })
      }
    })()
  }
}

