import { Encoder, type Fields, MAX_EVENT, isError, newId, serialise, text } from './encode.js'
import { byteLength, convexForbidsSending, env, gzip, hookProcess, inConvex, isBrowser, later, otelSpan, type Remains, requestContext, shared, untraced, warn } from './runtime.js'
import { version } from './version.js'

export type Level = 'trace' | 'debug' | 'info' | 'warn' | 'error' | 'fatal'

export const LEVELS: Record<Level, number> = { trace: 10, debug: 20, info: 30, warn: 40, error: 50, fatal: 60 }

export interface LensOptions {
  /** API token with the ingest scope. Env: LENS_TOKEN. Without it events are only printed. */
  token?: string
  /** Env: LENS_DATASET. Default: default. */
  dataset?: string
  /** Env: LENS_URL. Default: https://lens.yves.computer. */
  url?: string
  /** Env: LENS_SERVICE. */
  service?: string
  /** Env: LENS_ENV. */
  env?: string
  /** Fields for every event, for example the release. */
  fields?: Fields
  /** Lowest level to record. Env: LENS_LEVEL. Default: trace. */
  level?: Level
  /** Print events locally. Default: only when there is no token, as json when NODE_ENV is production, else pretty. */
  console?: 'pretty' | 'json' | false
  /** Extra keys to redact, or false to turn redaction off. */
  redact?: string[] | false
  /** Never start timers: events leave only on flush(). For runtimes that tie timers and sockets to one request. */
  manual?: boolean
  /** Send to this path or URL without a token, for example your own route that forwards browser logs. */
  endpoint?: string
  /** Keeps the host alive until a promise settles. Vercel is detected without it. */
  waitUntil?: (promise: Promise<unknown>) => void
  fetch?: typeof fetch
  flushIntervalMs?: number
  maxBatchEvents?: number
  maxQueue?: number
  retryBaseMs?: number
  closeTimeoutMs?: number
}

/** Fields shared by many events. The plain form is computed once per encoder, not once per event. */
export class Scope {
  private plain: Fields | undefined
  private by: Encoder | undefined

  constructor(public raw: Fields) {}

  add(fields: Fields): void {
    this.raw = { ...this.raw, ...fields }
    this.plain = undefined
  }

  encoded(encoder: Encoder): Fields {
    if (!this.plain || this.by !== encoder) {
      this.plain = encoder.fields(this.raw)
      this.by = encoder
    }
    return this.plain
  }
}

interface Item {
  line: string
  size: number
}

const REQUEST_TIMEOUT = 10_000
const MAX_TRIES = 5
const MAX_WAIT = 60_000
/** So that huge events cannot use up the host's memory while the server is away. */
const MAX_QUEUE_BYTES = 64_000_000
/** Browsers allow 64 KB of keepalive bodies in flight per page. */
export const MAX_KEEPALIVE = 60_000

const positive = (n: number | undefined, fallback: number) => (typeof n === 'number' && n > 0 ? n : fallback)

export class Client {
  /** False when there is neither a server nor a console to write to: every call returns at once. */
  readonly active: boolean
  readonly encoder: Encoder
  readonly minimum: number
  readonly manual: boolean

  private readonly sends: boolean
  private readonly url: string
  private readonly token: string
  private readonly headers: Record<string, string>
  private readonly service: string | undefined
  private readonly env: string | undefined
  private readonly base: Fields
  private readonly print: 'pretty' | 'json' | false
  private readonly waitUntil: LensOptions['waitUntil']
  private readonly fetch: typeof fetch | undefined
  private readonly compress: boolean
  private readonly interval: number
  private readonly maxBatch: number
  private readonly maxQueue: number
  private readonly retryBase: number
  private readonly closeTimeout: number

  private queue: (Item | undefined)[] = []
  private head = 0
  private bytes = 0
  /** Events ever put in the queue, and ever taken out of it (sent or dropped). */
  private added = 0
  private removed = 0
  private lost = 0
  /** Everything up to this event leaves without waiting for a full batch. */
  private target = 0
  /** `removed` when the running batch was taken, so waiters know if it holds their events. */
  private inflight: number | undefined
  private sending: string[] = []
  private waiters: { target: number; resolve: () => void }[] = []
  /** Requests kept alive by waitUntil, with the last event each of them recorded. */
  private readonly held = new WeakMap<object, { last: number }>()
  private timer: ReturnType<typeof setTimeout> | undefined
  private pumping = false
  private closing: Promise<void> | undefined
  private closed = false
  private stopped = false
  /** Cancels the running request or wait. No shared AbortSignal: on Workers it would belong to one request. */
  private cancel: Set<() => void> = new Set()
  private waiting: ReturnType<typeof setTimeout> | undefined
  private readonly warned = new Set<string>()

  constructor(options: LensOptions = {}) {
    this.token = (options.token ?? env('LENS_TOKEN') ?? '').trim()
    this.service = options.service ?? env('LENS_SERVICE')
    this.env = options.env ?? env('LENS_ENV')
    this.minimum = LEVELS[(options.level ?? env('LENS_LEVEL') ?? 'trace').toLowerCase() as Level] ?? LEVELS.trace
    this.encoder = new Encoder(options.redact ?? [])
    this.base = options.fields ? this.encoder.fields(options.fields) : {}
    this.manual = inConvex() || (options.manual ?? false)
    this.waitUntil = options.waitUntil
    this.fetch = options.fetch
    this.interval = positive(options.flushIntervalMs, 1000)
    this.maxBatch = positive(options.maxBatchEvents, 500)
    this.maxQueue = positive(options.maxQueue, 10_000)
    this.retryBase = positive(options.retryBaseMs, 500)
    this.closeTimeout = positive(options.closeTimeoutMs, 5000)

    const dataset = options.dataset ?? env('LENS_DATASET') ?? 'default'
    this.url = options.endpoint ?? `${(options.url ?? env('LENS_URL') ?? 'https://lens.yves.computer').replace(/\/+$/, '')}/v1/ingest/${encodeURIComponent(dataset)}`
    this.sends = Boolean(options.endpoint || this.token)
    if (this.sends && !options.endpoint && !/^https?:\/\/[^/]/.test(this.url)) {
      warn('the url must start with https:// or http://. Nothing will be sent.')
      this.sends = false
    }
    this.compress = !options.endpoint
    this.headers = { 'Content-Type': 'application/x-ndjson' }
    if (!options.endpoint) this.headers.Authorization = `Bearer ${this.token}`
    // Browsers would ask the server for permission to send it, and set their own anyway.
    if (!isBrowser) this.headers['User-Agent'] = `lens-js/${version}`

    this.print = options.console ?? (this.sends ? false : env('NODE_ENV') === 'production' ? 'json' : 'pretty')
    this.active = this.sends || this.print !== false
  }

  private get pending(): number {
    return this.queue.length - this.head
  }

  /** Queued events plus the batch being sent. */
  get unsent(): number {
    return this.pending + this.sending.length
  }

  record(level: Level, message: unknown, fields: unknown, bound: Scope | undefined, options: { time?: number; context?: boolean } = {}): void {
    if (this.closed || !this.active || LEVELS[level] < this.minimum) return
    const now = options.time ?? shared.escape(Date.now)
    const event: Fields = {
      _id: shared.escape(() => newId(now)),
      _time: new Date(now).toISOString(),
      level,
      message: '',
    }
    if (this.service) event.service = this.service
    if (this.env) event.env = this.env
    Object.assign(event, this.base)
    if (options.context !== false) {
      const scope: Scope | undefined = shared.storage?.getStore()
      if (scope) Object.assign(event, scope.encoded(this.encoder))
      if (event.trace_id === undefined) {
        const span = otelSpan()
        if (span) {
          event.trace_id = span.traceId
          event.span_id = span.spanId
        }
      }
    }
    if (bound) Object.assign(event, bound.encoded(this.encoder))
    if (isError(message)) {
      event.message = text(String(message.message))
      if (fields === undefined || fields === null) fields = message
      else if (typeof fields === 'object' && !isError(fields) && !('error' in fields)) fields = { ...fields, error: message }
    } else if (typeof message === 'object' && message !== null) {
      // pino's order: fields first, then an optional message.
      event.message = text(typeof fields === 'string' ? fields : String((message as Fields).message ?? ''))
      const { message: _message, ...rest } = message as Fields
      fields = typeof fields === 'object' ? { ...rest, ...fields } : rest
    } else {
      event.message = text(typeof message === 'string' ? message : String(message))
    }
    if (fields !== undefined && fields !== null) {
      const map = isError(fields) ? { error: fields } : typeof fields === 'object' && !Array.isArray(fields) ? fields : { value: fields }
      Object.assign(event, this.encoder.fields(map))
    }
    if (this.print) this.printEvent(event)
    if (this.sends) this.push(serialise(event))
  }

  push(item: Item): void {
    this.queue.push(item)
    this.added++
    this.bytes += item.size + 1
    while (this.pending > this.maxQueue || (this.bytes > MAX_QUEUE_BYTES && this.pending > 1)) {
      this.shift()
      this.lost++
    }
    if (this.manual) return
    if (this.pending === 1) {
      shared.clients.add(this)
      hookProcess()
    }
    this.hold()
    if (this.pending >= this.maxBatch || this.bytes >= MAX_EVENT) this.wake()
    else this.arm()
  }

  private shift(): Item {
    const item = this.queue[this.head]!
    this.queue[this.head++] = undefined
    this.bytes -= item.size + 1
    this.removed++
    if (this.head === this.queue.length) {
      this.queue = []
      this.head = 0
    } else if (this.head > 1024 && this.head * 2 > this.queue.length) {
      this.queue = this.queue.slice(this.head)
      this.head = 0
    }
    return item
  }

  private take(): string[] {
    const lines: string[] = []
    let size = 0
    while (this.pending && lines.length < this.maxBatch) {
      const next = this.queue[this.head]!
      if (lines.length && size + next.size + 1 > MAX_EVENT) break
      size += next.size + 1
      lines.push(this.shift().line)
    }
    return lines
  }

  private arm(): void {
    if (this.timer || this.pumping) return
    shared.escape(() => {
      const timer = setTimeout(() => {
        this.timer = undefined
        this.target = this.added
        this.wake()
      }, this.interval)
      unref(timer)
      this.timer = timer
    })
  }

  /** Serverless hosts freeze after the response. Asks for time until this request's events are out. */
  private hold(): void {
    const ctx = this.waitUntil ? this : requestContext()
    if (!ctx) return
    const open = this.held.get(ctx)
    if (open) {
      open.last = this.added
      return
    }
    const waitUntil = this.waitUntil ?? (ctx as { waitUntil?: LensOptions['waitUntil'] }).waitUntil
    if (typeof waitUntil !== 'function') return
    const entry = { last: this.added }
    this.held.set(ctx, entry)
    try {
      waitUntil.call(ctx, this.cover(ctx, entry))
    } catch {
      // Called outside a request: the timer still covers it.
      this.held.delete(ctx)
    }
  }

  private async cover(ctx: object, entry: { last: number }): Promise<void> {
    let target: number
    do {
      target = entry.last
      await deadline(this.settled(target), this.interval + this.closeTimeout)
    } while (entry.last > target)
    this.held.delete(ctx)
  }

  private wake(): void {
    if (this.pumping || this.closed) return
    this.pumping = true
    clearTimeout(this.timer)
    this.timer = undefined
    void shared.escape(() => this.pump())
  }

  private async pump(): Promise<void> {
    while (this.pending && (this.pending >= this.maxBatch || this.bytes >= MAX_EVENT || this.removed < this.target)) {
      this.inflight = this.removed
      await this.send((this.sending = this.take()))
      this.inflight = undefined
      this.sending = []
      this.release()
    }
    this.pumping = false
    this.release()
    if (this.pending && !this.closed) this.arm()
  }

  private done(target: number): boolean {
    return this.removed >= target && (this.inflight === undefined || this.inflight >= target)
  }

  private release(): void {
    if (!this.waiters.length) return
    const open = []
    for (const w of this.waiters) this.done(w.target) ? w.resolve() : open.push(w)
    this.waiters = open
  }

  private settled(target: number): Promise<void> {
    if (this.done(target)) return Promise.resolve()
    return new Promise((resolve) => this.waiters.push({ target, resolve }))
  }

  /** Settles when every event recorded before the call is delivered or given up. */
  async flush(timeoutMs?: number): Promise<void> {
    if (!this.sends || this.closed) return
    if (inConvex() && (await convexForbidsSending())) {
      if (this.pending) this.warnOnce('convex', 'Convex queries and mutations cannot send. The events are printed instead. See convexLens for mutations.')
      this.printQueue()
      return
    }
    let work: Promise<void>
    if (this.manual) {
      work = this.drainHere()
    } else {
      this.target = this.added
      work = this.settled(this.target)
      ref(this.waiting)
      this.wake()
    }
    await (timeoutMs === undefined ? work : deadline(work, timeoutMs))
  }

  /** Runs in the caller's own request: on Workers a socket opened for one request cannot serve another. */
  private async drainHere(): Promise<void> {
    while (this.pending) await this.send(this.take())
  }

  /** Flush with the close deadline, for a process that is about to end. */
  drain(): Promise<void> {
    return this.flush(this.closeTimeout)
  }

  close(timeoutMs = this.closeTimeout): Promise<void> {
    this.closing ??= (async () => {
      await this.flush(timeoutMs)
      this.closed = true
      if (this.sends && this.unsent) this.giveUp(this.unsent)
      if (this.timer) clearTimeout(this.timer)
      this.stopped = true
      for (const cancel of this.cancel) cancel()
      shared.clients.delete(this)
      this.release()
    })()
    return this.closing
  }

  /** Hands queued events to `send` in chunks, without awaiting. For pages that are being closed and for Convex mutations. */
  evacuate(send: (body: string, url: string, headers: Record<string, string>) => boolean, maxBytes: number, maxChunks = Infinity): void {
    for (let i = 0; i < maxChunks && this.pending; i++) {
      const lines: string[] = []
      let size = 0
      while (this.pending && size + this.queue[this.head]!.size <= maxBytes) {
        const item = this.shift()
        lines.push(item.line)
        size += item.size + 1
      }
      if (!lines.length) break
      if (!send(lines.join('\n'), this.url, this.headers)) this.lost += lines.length
    }
    this.release()
  }

  /** The way out for events that cannot be sent from here. */
  printQueue(): void {
    while (this.pending) {
      const { line } = this.shift()
      if (!this.print) shared.console.log(line)
    }
  }

  /** What a dying process still has to send. A batch in flight is included: it keeps its ids. */
  remains(): Remains | undefined {
    if (this.fetch || !this.sends) return undefined
    const bodies = this.sending.length ? [this.sending.join('\n')] : []
    while (this.pending) bodies.push(this.take().join('\n'))
    return { url: this.url, headers: { ...this.headers, 'Content-Encoding': 'gzip' }, bodies }
  }

  private async send(lines: string[]): Promise<void> {
    const count = lines.length
    const lost = this.lost
    this.lost = 0
    if (lost) lines.push(this.report(lost))
    const plain = lines.join('\n')
    const packed = this.compress ? await gzip(plain) : undefined
    const headers = packed ? { ...this.headers, 'Content-Encoding': 'gzip' } : this.headers
    for (let attempt = 0; attempt < MAX_TRIES && !this.stopped; attempt++) {
      const outcome = await this.post(packed ?? plain, headers)
      if (outcome === 'ok') return
      if (outcome === 'refused') {
        this.lost += lost
        return
      }
      if (attempt === MAX_TRIES - 1 || this.stopped) break
      const backoff = Math.min(30_000, this.retryBase * 2 ** attempt) * (0.5 + Math.random() / 2)
      await this.sleep(outcome ?? backoff)
    }
    this.lost += lost + count
    this.giveUp(count)
  }

  private giveUp(count: number): void {
    this.warnOnce('unreachable', `could not deliver ${count} events to ${this.url}. They were dropped.`)
  }

  /** 'ok', 'refused' (do not retry), or how long the server asked to wait; undefined means use backoff. */
  private async post(body: string | Uint8Array<ArrayBuffer>, headers: Record<string, string>): Promise<'ok' | 'refused' | number | undefined> {
    const request = new AbortController()
    const cancel = () => request.abort()
    this.cancel.add(cancel)
    const timer = later(cancel, REQUEST_TIMEOUT)
    try {
      const send = this.fetch ?? originalFetch()
      const init: RequestInit & { opentelemetry: object } = {
        method: 'POST',
        headers,
        body,
        signal: request.signal,
        redirect: 'manual',
        // For @vercel/otel, which does not look at the suppressed context.
        opentelemetry: { ignore: true },
      }
      // Lets a small batch survive the page that sent it.
      if (isBrowser && (typeof body === 'string' ? byteLength(body) : body.length) <= MAX_KEEPALIVE) init.keepalive = true
      const res = await untraced(() => send(this.url, init))
      const reply = await res.text().catch(() => '')
      if (res.ok) {
        this.checkReply(reply)
        return 'ok'
      }
      if (res.status === 408 || res.status === 429 || res.status >= 500) return retryAfter(res.headers.get('Retry-After'))
      const why =
        res.status < 400
          ? 'The server redirected. Check the url.'
          : errorText(reply) || (res.status === 401 || res.status === 403 ? 'The token is not valid for this dataset.' : '')
      this.warnOnce('refused', `${this.url} refused events with status ${res.status}. ${why} They were dropped.`)
      return 'refused'
    } catch {
      return undefined
    } finally {
      clearTimeout(timer)
      this.cancel.delete(cancel)
    }
  }

  private checkReply(reply: string): void {
    if (this.warned.has('failed')) return
    try {
      const { failed, failures } = JSON.parse(reply)
      if (failed > 0) this.warnOnce('failed', `the server rejected ${failed} events: ${failures?.[0]?.error ?? 'no reason given'}`)
    } catch {
      // Not our server's format, but it said 2xx.
    }
  }

  private report(dropped: number): string {
    const now = shared.escape(Date.now)
    const event: Fields = { _id: newId(now), _time: new Date(now).toISOString(), level: 'warn', message: 'lens.dropped' }
    if (this.service) event.service = this.service
    if (this.env) event.env = this.env
    event.dropped = dropped
    return JSON.stringify(event)
  }

  private sleep(ms: number): Promise<void> {
    return new Promise((resolve) => {
      const end = () => {
        clearTimeout(timer)
        this.cancel.delete(end)
        resolve()
      }
      const timer = later(end, ms)
      if (!timer) return resolve()
      this.cancel.add(end)
      // Waiting for a retry must not keep a finished script alive, unless someone awaits flush().
      if (!this.manual) {
        this.waiting = timer
        if (!this.waiters.length) unref(timer)
      }
    })
  }

  private warnOnce(kind: string, message: string): void {
    if (this.warned.has(kind)) return
    this.warned.add(kind)
    warn(this.token ? message.replaceAll(this.token, '[token]') : message)
  }

  private printEvent(event: Fields): void {
    if (shared.captured) return
    const level = event.level as Level
    const out = shared.console[level === 'fatal' || level === 'error' ? 'error' : level === 'warn' ? 'warn' : level === 'info' ? 'info' : 'debug']
    out(this.print === 'json' ? JSON.stringify(event) : pretty(event))
  }
}

function pretty(event: Fields): string {
  const { _id, _time, level, message, service, env: _env, error, ...rest } = event
  let line = `${String(_time).slice(11, 23)} ${String(level).toUpperCase().padEnd(5)} ${message}`
  for (const [k, v] of Object.entries(rest)) line += ` ${k}=${typeof v === 'string' && !/[\s"]/.test(v) ? v : JSON.stringify(v)}`
  if (error !== undefined) {
    const e = error as Fields | null
    line += typeof e === 'object' && e ? `\n  ${e.stack ?? `${e.type}: ${e.message}`}` : ` error=${JSON.stringify(e)}`
  }
  return line
}

/** Next.js replaces fetch with a caching version and keeps the original on it. */
function originalFetch(): typeof fetch {
  return (globalThis.fetch as typeof fetch & { _nextOriginalFetch?: typeof fetch })._nextOriginalFetch ?? globalThis.fetch
}

function retryAfter(header: string | null): number | undefined {
  if (!header) return undefined
  const seconds = Number(header)
  const ms = Number.isNaN(seconds) ? Date.parse(header) - Date.now() : seconds * 1000
  return Number.isNaN(ms) ? undefined : Math.min(MAX_WAIT, Math.max(0, ms))
}

function errorText(reply: string): string {
  try {
    const { message, hint } = JSON.parse(reply).error
    return [message, hint].filter((s) => typeof s === 'string').join(' ').slice(0, 300)
  } catch {
    return ''
  }
}

function ref(timer: unknown): void {
  ;(timer as { ref?: () => void } | undefined)?.ref?.()
}

function unref(timer: unknown): void {
  ;(timer as { unref?: () => void }).unref?.()
}

function deadline(work: Promise<void>, ms: number): Promise<void> {
  return new Promise((resolve) => {
    const timer = later(resolve, ms)
    void work.finally(() => {
      clearTimeout(timer)
      resolve()
    })
  })
}
