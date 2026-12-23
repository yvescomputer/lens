// Typed client for the Lens HTTP API. docs/ARCHITECTURE.md is the contract.
import { sseParser } from './lib/sse'

export type Level = 'trace' | 'debug' | 'info' | 'warn' | 'error' | 'fatal'

export interface LogEvent {
  _id: string
  _time: string
  level?: string
  service?: string
  message?: string
  trace_id?: string
  span_id?: string
  attrs?: Record<string, unknown>
}

export interface Column {
  name: string
  type: string
}

export interface QueryResult {
  dataset: string
  start: string
  end: string
  columns: Column[]
  rows: unknown[][]
  truncated: boolean
  /** For example a field name that no event has. */
  warnings?: string[]
  stats: { elapsed_ms: number; rows_scanned: number; bytes_scanned: number; segments: number }
}

export interface Field {
  name: string
  type: string
  count: number
  examples?: string[]
}

export interface DatasetStats {
  events: number
  stored_bytes: number
  raw_bytes: number
  first_event: string | null
  last_event: string | null
  pending_in_memory: number
}

export interface Dataset {
  name: string
  description: string
  retention_days: number
  created_at: string
  stats?: DatasetStats
}

export interface Pattern {
  template: string
  count: number
  share: number
  levels: string[] | null
  services: string[] | null
  first_seen: string
  last_seen: string
  sample_id: string
  sample: string
  histogram: number[]
}

export interface PatternResult {
  patterns: Pattern[] | null
  matched: number
  sampled: boolean
}

export interface Difference {
  field: string
  value: string
  count: number
  baseline_count: number
  share: number
  baseline_share: number
  score: number
  kind: 'new' | 'more' | 'less' | 'gone'
}

export interface CompareResult {
  matched: number
  baseline_matched: number
  differences: Difference[] | null
  new_patterns: Pattern[] | null
}

export interface User {
  id: string
  email: string
  name: string
  two_factor: boolean
  created_at: string
}

export type Role = 'owner' | 'admin' | 'member'

export interface Org {
  id: string
  name: string
  role: Role
}

export interface Me {
  user: User
  orgs: Org[]
}

export type SessionResult = ({ status: 'ok' } & Me) | { status: '2fa_required'; challenge: string }

export interface SessionInfo {
  id: string
  client: string
  ip: string
  user_agent: string
  created_at: string
  last_seen_at: string
  current: boolean
}

export interface Member {
  user_id: string
  email: string
  name: string
  role: Role
  two_factor: boolean
}

export interface Invite {
  id: string
  email: string
  role: Role
  invited_by?: string
  created_at: string
  expires_at: string
}

export type Scope = 'ingest' | 'query' | 'manage'

export interface Token {
  id: string
  name: string
  prefix: string
  scopes: Scope[]
  datasets: string[] | null
  created_at: string
  last_used_at: string | null
  expires_at: string | null
  /** Email address of the person. */
  created_by?: string
}

export interface NewToken {
  name: string
  scopes: Scope[]
  datasets?: string[]
  expires_in_days?: number
}

export interface AuditEntry {
  id: string
  time: string
  actor: string
  actor_kind: string
  action: string
  target: string
  ip: string
  meta: Record<string, unknown> | null
}

export interface SavedQuery {
  id: string
  name: string
  query: string
  range: string
  created_at: string
}

export type Viz = 'line' | 'bar' | 'area' | 'stat' | 'table' | 'logs'

export interface Panel {
  id: string
  title: string
  query: string
  viz: Viz
  w: number
  h: number
}

export interface Dashboard {
  id: string
  name: string
  range: string
  panels: Panel[]
}

export type CompareOp = '>' | '>=' | '<' | '<=' | '=='

export interface MonitorInput {
  name: string
  query: string
  window: string
  interval: string
  op: CompareOp
  threshold: number
  notify: { emails: string[]; webhook?: string; repeat?: boolean }
  enabled: boolean
}

export interface Monitor extends MonitorInput {
  id: string
  state: 'ok' | 'firing' | 'error' | 'pending'
  last_value: number | null
  last_checked_at: string | null
  created_at?: string
  last_error?: string
  state_since?: string | null
  /** Only for one monitor at a time, and only for those who may change it. */
  webhook_secret?: string
}

export interface MonitorTest {
  value: number | null
  state: 'ok' | 'firing' | 'error'
  error?: string
}

export interface MonitorCheck {
  time: string
  state: string
  value: number | null
  error?: string
  notified?: boolean
}

export type PlanId = 'free' | 'pro' | 'ultra'

export interface Usage {
  period: string
  /** 'unlimited' on servers without a quota. Servers that sell nothing say 'free'. */
  plan: PlanId | 'unlimited'
  ingested_bytes: number
  ingested_events: number
  stored_bytes: number
  /** null means no limit. */
  limits: { ingest_bytes_month: number | null; retention_days: number | null; datasets: number | null }
}

export interface Billing {
  /** This server sells plans. */
  for_sale: boolean
  plan: PlanId
  /** What Stripe says about the subscription, for example active or past_due. '' without one. */
  status: string
  /** The plan ends with the paid period. */
  ends: boolean
  period_end: string | null
  has_invoices: boolean
  /** limit_cents 0 means that nothing above the plan is taken or charged. */
  extra: { limit_cents: number; used_cents: number }
  plans: { id: PlanId; name: string; price_cents: number; ingest_bytes_month: number; retention_days: number; datasets: number; extra_cents_per_gb: number }[]
}

export type SetupStep = 'look' | 'install' | 'event' | 'watch' | 'done'

/** A project that the person's own agent connects. Notes, names and questions are what the agent wrote. */
export interface Setup {
  id: string
  /** Only in the answer that creates it. */
  url?: string
  prompt?: string
  /** The agent may create monitors and dashboards. */
  manage: boolean
  created_at: string
  expires_at: string
  claimed_at: string | null
  agent: string
  /** Also the name of the dataset. */
  app: string
  /** The agent was on the same network as this browser. */
  same_network: boolean
  steps: { step: SetupStep; note: string; time: string }[]
  questions: { ask: string; query: string }[]
}

export interface OAuthRequest {
  client_name: string
  redirect_uri: string
  redirect_host: string
  scopes: Scope[]
  org_id: string
  expires_at: string
}

/** An app connected through OAuth. */
export interface Grant {
  id: string
  client_name: string
  redirect_host: string
  scopes: Scope[]
  created_at: string
  last_used_at: string | null
  created_by?: string
}

export interface DeviceRequest {
  user_code: string
  client_name: string
  ip: string
  device: string
  /** The device that asked and this browser come from the same address. */
  same_network: boolean
  created_at: string
  expires_at: string
}

export interface Window {
  start: string
  end: string
}

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    readonly hint = '',
    readonly position?: number,
    readonly retryAfter?: number,
    readonly requestId?: string,
  ) {
    super(message)
    this.name = 'ApiError'
  }
}

interface Options {
  method?: string
  body?: unknown
  signal?: AbortSignal
  query?: Record<string, string | number | undefined>
}

type Items<T> = { items: T[] | null }

const enc = encodeURIComponent

/** What the Explore view needs. The landing page demo implements the same interface in the browser. */
export interface LogSource {
  datasets(signal?: AbortSignal): Promise<Dataset[]>
  fields(dataset: string, signal?: AbortSignal): Promise<Field[]>
  query(q: { query: string; limit?: number } & Partial<Window>, signal?: AbortSignal): Promise<QueryResult>
  patterns(q: { dataset: string; filter?: string; limit?: number } & Window, signal?: AbortSignal): Promise<PatternResult>
  compare(
    q: { dataset: string; filter?: string; limit?: number; baseline_start?: string; baseline_end?: string } & Window,
    signal?: AbortSignal,
  ): Promise<CompareResult>
  surrounding(dataset: string, id: string, before: number, after: number, signal?: AbortSignal): Promise<LogEvent[]>
  trace(dataset: string, traceId: string, signal?: AbortSignal): Promise<LogEvent[]>
  /** Resolves when the stream ends; rejects when it breaks. */
  tail(dataset: string, filter: string, onEvent: (e: LogEvent) => void, signal: AbortSignal, onOpen?: () => void): Promise<void>
}

export class Client implements LogSource {
  org = ''
  /** Called on a 401 for a request that needed a session. */
  onSignedOut: () => void = () => {}

  constructor(
    private readonly fetcher: typeof fetch = (...a) => fetch(...a),
    private readonly base = '',
  ) {}

  private async send(path: string, o: Options = {}): Promise<Response> {
    const headers: Record<string, string> = { Accept: 'application/json' }
    if (o.body !== undefined) headers['Content-Type'] = 'application/json'
    if (this.org) headers['X-Lens-Org'] = this.org
    const params = Object.entries(o.query ?? {}).filter(([, v]) => v !== undefined && v !== '')
    const url = this.base + path + (params.length ? `?${params.map(([k, v]) => `${enc(k)}=${enc(String(v))}`).join('&')}` : '')
    let res: Response
    try {
      res = await this.fetcher(url, {
        method: o.method ?? (o.body === undefined ? 'GET' : 'POST'),
        headers,
        body: o.body === undefined ? undefined : JSON.stringify(o.body),
        signal: o.signal,
        credentials: 'same-origin',
      })
    } catch (e) {
      if (o.signal?.aborted) throw e
      throw new ApiError(0, 'network', 'The server did not answer.', 'Check your connection and try again.')
    }
    if (!res.ok) throw await this.failure(res)
    return res
  }

  private async failure(res: Response): Promise<ApiError> {
    const body = (await res.json().catch(() => null)) as { error?: { code: string; message: string; hint?: string; position?: number } } | null
    const e = body?.error
    const retry = Number(res.headers.get('Retry-After')) || undefined
    const fallback = res.status === 429 ? 'Too many requests.' : `The server answered with status ${res.status}.`
    const err = new ApiError(
      res.status,
      e?.code ?? 'unknown',
      e?.message ?? fallback,
      e?.hint ?? (retry ? `Try again in ${retry} s.` : ''),
      e?.position,
      retry,
      res.headers.get('X-Request-Id') ?? undefined,
    )
    if (res.status === 401 && err.code === 'unauthorized') this.onSignedOut()
    return err
  }

  private async json<T>(path: string, o?: Options): Promise<T> {
    const res = await this.send(path, o)
    if (res.status === 204) return undefined as T
    const text = await res.text()
    return (text ? JSON.parse(text) : undefined) as T
  }

  private async items<T>(path: string, o?: Options): Promise<T[]> {
    return (await this.json<Items<T>>(path, o)).items ?? []
  }

  /** A public text file, like a page of the docs. */
  text = (path: string, signal?: AbortSignal) => this.send(path, { signal }).then((r) => r.text())

  // Sign in and account
  signup = (b: { email: string; password: string; name: string }) => this.json<{ status: string }>('/v1/auth/signup', { body: b })
  verifyEmail = (b: { email: string; code: string }) => this.json<SessionResult>('/v1/auth/verify-email', { body: b })
  resendCode = (email: string) => this.json<void>('/v1/auth/verify-email/resend', { body: { email } })
  login = (b: { email: string; password: string }) => this.json<SessionResult>('/v1/auth/login', { body: b })
  login2fa = (b: { challenge: string; code: string }) => this.json<SessionResult>('/v1/auth/login/2fa', { body: b })
  logout = () => this.json<void>('/v1/auth/logout', { method: 'POST' })
  forgot = (email: string) => this.json<void>('/v1/auth/forgot', { body: { email } })
  reset = (b: { token: string; password: string }) => this.json<void>('/v1/auth/reset', { body: b })
  me = (signal?: AbortSignal) => this.json<Me>('/v1/me', { signal })
  rename = (name: string) => this.json<unknown>('/v1/me', { method: 'PATCH', body: { name } })
  changePassword = (b: { current: string; new: string }) => this.json<void>('/v1/me/password', { body: b })
  setup2fa = (password: string) => this.json<{ secret: string; otpauth_uri: string }>('/v1/me/2fa/setup', { body: { password } })
  enable2fa = (code: string) => this.json<{ recovery_codes: string[] }>('/v1/me/2fa/enable', { body: { code } })
  disable2fa = (b: { password: string; code: string }) => this.json<void>('/v1/me/2fa/disable', { body: b })
  recoveryCodes = (b: { password: string; code: string }) => this.json<{ recovery_codes: string[] }>('/v1/me/2fa/recovery-codes', { body: b })
  sessions = (signal?: AbortSignal) => this.items<SessionInfo>('/v1/me/sessions', { signal })
  endSession = (id: string) => this.json<void>(`/v1/me/sessions/${enc(id)}`, { method: 'DELETE' })
  deleteAccount = (b: { password: string; code?: string }) => this.json<void>('/v1/me', { method: 'DELETE', body: b })

  // Organisation
  renameOrg = (id: string, name: string) => this.json<unknown>(`/v1/orgs/${enc(id)}`, { method: 'PATCH', body: { name } })
  members = (signal?: AbortSignal) => this.items<Member>('/v1/members', { signal })
  setRole = (userId: string, role: Role) => this.json<unknown>(`/v1/members/${enc(userId)}`, { method: 'PATCH', body: { role } })
  removeMember = (userId: string) => this.json<void>(`/v1/members/${enc(userId)}`, { method: 'DELETE' })
  invites = (signal?: AbortSignal) => this.items<Invite>('/v1/invites', { signal })
  invite = (b: { email: string; role: Role }) => this.json<Invite>('/v1/invites', { body: b })
  revokeInvite = (id: string) => this.json<void>(`/v1/invites/${enc(id)}`, { method: 'DELETE' })
  acceptInvite = (token: string) => this.json<{ org: Org }>('/v1/invites/accept', { body: { token } })
  tokens = (signal?: AbortSignal) => this.items<Token>('/v1/tokens', { signal })
  createToken = (b: NewToken) => this.json<Token & { token: string }>('/v1/tokens', { body: b })
  revokeToken = (id: string) => this.json<void>(`/v1/tokens/${enc(id)}`, { method: 'DELETE' })
  audit = (before?: string, limit = 50, signal?: AbortSignal) => this.items<AuditEntry>('/v1/audit', { query: { limit, before }, signal })
  usage = (signal?: AbortSignal) => this.json<Usage>('/v1/usage', { signal })

  // Plan. The answers with a url lead to Stripe.
  billing = (refresh = false, signal?: AbortSignal) => this.json<Billing>('/v1/billing', { query: refresh ? { refresh: 1 } : {}, signal })
  checkout = (plan: PlanId) => this.json<{ url: string }>('/v1/billing/checkout', { body: { plan } })
  changePlan = (plan: PlanId) => this.json<Billing>('/v1/billing/plan', { body: { plan } })
  billingPortal = () => this.json<{ url: string }>('/v1/billing/portal', { method: 'POST' })
  setExtra = (limit_cents: number) => this.json<Billing>('/v1/billing/extra', { method: 'PUT', body: { limit_cents } })

  // Setup by an agent
  setups = (signal?: AbortSignal) => this.items<Setup>('/v1/setups', { signal })
  startSetup = (manage: boolean) => this.json<Setup>('/v1/setups', { body: { manage } })
  endSetup = (id: string) => this.json<void>(`/v1/setups/${enc(id)}`, { method: 'DELETE' })

  // OAuth and device consent
  oauthRequest = (id: string, signal?: AbortSignal) => this.json<OAuthRequest>(`/v1/oauth/requests/${enc(id)}`, { signal })
  answerOauth = (id: string, b: { approve: boolean; scopes: Scope[] }) => this.json<{ redirect_to: string }>(`/v1/oauth/requests/${enc(id)}`, { body: b })
  device = (code: string, signal?: AbortSignal) => this.json<DeviceRequest>(`/v1/oauth/device/${enc(code)}`, { signal })
  grants = (signal?: AbortSignal) => this.items<Grant>('/v1/oauth/grants', { signal })
  revokeGrant = (id: string) => this.json<void>(`/v1/oauth/grants/${enc(id)}`, { method: 'DELETE' })
  answerDevice = (code: string, approve: boolean) => this.json<unknown>(`/v1/oauth/device/${enc(code)}`, { body: { approve } })

  // Logs
  datasets = (signal?: AbortSignal) => this.items<Dataset>('/v1/datasets', { signal })
  createDataset = (b: { name: string; description?: string; retention_days?: number }) => this.json<Dataset>('/v1/datasets', { body: b })
  updateDataset = (name: string, b: { description?: string; retention_days?: number }) =>
    this.json<Dataset>(`/v1/datasets/${enc(name)}`, { method: 'PATCH', body: b })
  deleteDataset = (name: string) => this.json<void>(`/v1/datasets/${enc(name)}`, { method: 'DELETE', query: { confirm: name } })
  fields = (dataset: string, signal?: AbortSignal) => this.items<Field>(`/v1/datasets/${enc(dataset)}/fields`, { signal })
  ingest = (dataset: string, events: object[]) => this.json<{ ingested: number; failed: number }>(`/v1/ingest/${enc(dataset)}`, { body: events })
  query: LogSource['query'] = (q, signal) => this.json('/v1/query', { body: q, signal })
  patterns: LogSource['patterns'] = (q, signal) => this.json('/v1/patterns', { body: q, signal })
  compare: LogSource['compare'] = (q, signal) => this.json('/v1/compare', { body: q, signal })
  surrounding: LogSource['surrounding'] = (dataset, id, before, after, signal) =>
    this.items(`/v1/datasets/${enc(dataset)}/events/${enc(id)}/surrounding`, { query: { before, after }, signal })
  trace: LogSource['trace'] = (dataset, traceId, signal) => this.items(`/v1/datasets/${enc(dataset)}/traces/${enc(traceId)}`, { signal })

  tail: LogSource['tail'] = async (dataset, filter, onEvent, signal, onOpen) => {
    const res = await this.send('/v1/tail', { query: { dataset, filter }, signal })
    onOpen?.()
    const parse = sseParser((m) => {
      if (m.event === 'log') onEvent(JSON.parse(m.data) as LogEvent)
    })
    const reader = res.body!.pipeThrough(new TextDecoderStream()).getReader()
    for (;;) {
      const { done, value } = await reader.read()
      if (done) return
      parse(value)
    }
  }

  // Saved work
  saved = (signal?: AbortSignal) => this.items<SavedQuery>('/v1/saved', { signal })
  saveQuery = (b: { name: string; query: string; range: string }) => this.json<SavedQuery>('/v1/saved', { body: b })
  deleteSaved = (id: string) => this.json<void>(`/v1/saved/${enc(id)}`, { method: 'DELETE' })
  dashboards = (signal?: AbortSignal) => this.items<Dashboard>('/v1/dashboards', { signal })
  dashboard = (id: string, signal?: AbortSignal) => this.json<Dashboard>(`/v1/dashboards/${enc(id)}`, { signal })
  createDashboard = (b: Omit<Dashboard, 'id'>) => this.json<Dashboard>('/v1/dashboards', { body: b })
  updateDashboard = (id: string, b: Partial<Omit<Dashboard, 'id'>>) => this.json<Dashboard>(`/v1/dashboards/${enc(id)}`, { method: 'PATCH', body: b })
  deleteDashboard = (id: string) => this.json<void>(`/v1/dashboards/${enc(id)}`, { method: 'DELETE' })
  monitors = (signal?: AbortSignal) => this.items<Monitor>('/v1/monitors', { signal })
  monitor = (id: string, signal?: AbortSignal) => this.json<Monitor>(`/v1/monitors/${enc(id)}`, { signal })
  createMonitor = (b: MonitorInput) => this.json<Monitor>('/v1/monitors', { body: b })
  updateMonitor = (id: string, b: Partial<MonitorInput>) => this.json<Monitor>(`/v1/monitors/${enc(id)}`, { method: 'PATCH', body: b })
  deleteMonitor = (id: string) => this.json<void>(`/v1/monitors/${enc(id)}`, { method: 'DELETE' })
  monitorHistory = (id: string, signal?: AbortSignal) => this.items<MonitorCheck>(`/v1/monitors/${enc(id)}/history`, { signal })
  testMonitor = (id: string, notify = false) =>
    this.json<MonitorTest>(`/v1/monitors/${enc(id)}/test`, { method: 'POST', query: { notify: notify ? 'true' : undefined } })
}

export const api = new Client()

const CORE = ['_id', '_time', 'level', 'service', 'message', 'trace_id', 'span_id'] as const

/** Rows that are whole events become events; undefined when the query reshaped them. */
export function toEvents(r: QueryResult): LogEvent[] | undefined {
  const index = new Map(r.columns.map((c, i) => [c.name, i]))
  if (!index.has('_id') || !index.has('_time')) return
  const extra = r.columns.filter((c) => c.name !== 'attrs' && !(CORE as readonly string[]).includes(c.name))
  const attrsAt = index.get('attrs')
  return r.rows.map((row) => {
    const e = {} as Record<string, unknown>
    for (const key of CORE) {
      const v = row[index.get(key) ?? -1]
      if (v !== null && v !== undefined && v !== '') e[key] = v
    }
    let attrs = attrsAt === undefined ? undefined : row[attrsAt]
    if (typeof attrs === 'string') attrs = JSON.parse(attrs || '{}')
    const merged: Record<string, unknown> = { ...(attrs as object | undefined) }
    for (const c of extra) {
      const v = row[index.get(c.name)!]
      if (v !== null && v !== undefined) merged[c.name] = v
    }
    if (Object.keys(merged).length) e.attrs = merged
    return e as unknown as LogEvent
  })
}
