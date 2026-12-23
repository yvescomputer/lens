import { Client, type LensOptions, type Level, LEVELS, Scope } from './client.js'
import type { Fields } from './encode.js'
import { otelSpan, shared } from './runtime.js'
import { formatTraceparent, newSpanId, newTraceId, parseTraceparent } from './trace.js'

export interface Span {
  readonly traceId: string
  readonly spanId: string
  /** Send this as the `traceparent` header to continue the trace in another service. */
  readonly traceparent: string
  /** Adds fields to the span event. */
  set(fields: Fields): void
  /** A logger that carries the span's ids, for runtimes without async context. */
  readonly log: Lens
}

export interface SpanOptions {
  /** traceparent header of the caller. */
  traceparent?: string | null
}

export class Lens {
  private readonly client: () => Client

  constructor(options?: LensOptions | (() => Client), private readonly bound?: Scope) {
    if (typeof options === 'function') this.client = options
    else {
      const client = new Client(options)
      this.client = () => client
    }
  }

  trace(message: unknown, fields?: unknown): void {
    this.log('trace', message, fields)
  }
  debug(message: unknown, fields?: unknown): void {
    this.log('debug', message, fields)
  }
  info(message: unknown, fields?: unknown): void {
    this.log('info', message, fields)
  }
  warn(message: unknown, fields?: unknown): void {
    this.log('warn', message, fields)
  }
  error(message: unknown, fields?: unknown): void {
    this.log('error', message, fields)
  }
  fatal(message: unknown, fields?: unknown): void {
    this.log('fatal', message, fields)
  }

  /** `fields` is an object, or an Error, which lands under `error`. */
  log(level: Level, message: unknown, fields?: unknown): void {
    try {
      this.client().record(level, message, fields, this.bound)
    } catch {
      // A logger must never break its caller.
    }
  }

  /** Records an event from another logger or an earlier time. Skips the async context. */
  record(event: { time?: number | Date; level: Level; message: unknown; fields?: Fields }): void {
    try {
      const time = event.time === undefined ? undefined : Number(event.time)
      this.client().record(event.level, event.message, event.fields, this.bound, {
        time: time !== undefined && Number.isFinite(time) ? time : undefined,
        context: false,
      })
    } catch {
      // As above.
    }
  }

  /** True when an event of this level would go anywhere. Guard expensive field building with it. */
  enabled(level: Level): boolean {
    const client = this.client()
    return client.active && LEVELS[level] >= client.minimum
  }

  /** A logger that adds these fields to every event. */
  with(fields: Fields): Lens {
    return new Lens(this.client, new Scope({ ...this.bound?.raw, ...fields }))
  }

  child(fields: Fields): Lens {
    return this.with(fields)
  }

  /** Runs `fn`, times it and records one event with `kind: "span"`. Logs inside carry its trace and span id. */
  span<T>(name: string, fn: (span: Span) => T): T
  span<T>(name: string, fields: (Fields & SpanOptions) | undefined, fn: (span: Span) => T): T
  span<T>(name: string, a: unknown, b?: unknown): T {
    const fn = (b ?? a) as (span: Span) => T
    const { traceparent, ...fields } = (b ? (a ?? {}) : {}) as Fields & SpanOptions
    const parent = parseTraceparent(traceparent) ?? currentTrace(this.bound)
    const traceId = parent?.traceId ?? newTraceId()
    const spanId = newSpanId()
    const ids = { trace_id: traceId, span_id: spanId }
    const extra: Fields = fields
    const span: Span = {
      traceId,
      spanId,
      traceparent: formatTraceparent({ traceId, spanId }),
      set: (more) => void Object.assign(extra, more),
      log: this.with(ids),
    }
    const time = shared.escape(Date.now)
    const start = clock()
    const end = (threw: boolean, error?: unknown) => {
      const failed = threw && !isControlFlow(error)
      const event: Fields = {
        status: failed ? 'error' : 'ok',
        ...extra,
        ...(failed && { error }),
        ...ids,
        kind: 'span',
        name,
        duration_ms: Math.round((clock() - start) * 1000) / 1000,
      }
      if (parent) event.parent_span_id = parent.spanId
      const level = failed || event.status === 'error' ? 'error' : 'info'
      try {
        this.client().record(level, name, event, this.bound, { time })
      } catch {
        // As above.
      }
    }
    return withContext(ids, () => {
      let result: T
      try {
        result = fn(span)
      } catch (err) {
        end(true, err)
        throw err
      }
      if (!isPromise(result)) {
        end(false)
        return result
      }
      return result.then(
        (value) => {
          end(false)
          return value
        },
        (err) => {
          end(true, err)
          throw err
        },
      ) as T
    })
  }

  /** The `traceparent` header for an outgoing request, when there is a current trace. */
  traceparent(): string | undefined {
    const ids = currentTrace(this.bound)
    return ids && formatTraceparent(ids)
  }

  /** Settles when everything recorded so far is delivered or given up. Never rejects. */
  flush(timeoutMs?: number): Promise<void> {
    return this.client().flush(timeoutMs)
  }

  /** Flushes with a deadline (default 5 s) and stops. Later events are ignored. Never rejects. */
  close(timeoutMs?: number): Promise<void> {
    return this.client().close(timeoutMs)
  }
}

/** redirect(), notFound() and prerender bailouts travel as thrown values in Next.js. They are not failures. */
export function isControlFlow(err: unknown): boolean {
  const digest = (err as { digest?: unknown } | undefined | null)?.digest
  return (
    typeof digest === 'string' &&
    /^(NEXT_REDIRECT|NEXT_HTTP_ERROR_FALLBACK|NEXT_NOT_FOUND|DYNAMIC_SERVER_USAGE|BAILOUT_TO_CLIENT_SIDE_RENDERING|NEXT_PRERENDER_INTERRUPTED|HANGING_PROMISE_REJECTION)/.test(digest)
  )
}

/** Convex has no performance object. */
const clock = (): number => globalThis.performance?.now?.() ?? Date.now()

function isPromise(v: unknown): v is Promise<unknown> {
  return typeof v === 'object' && v !== null && typeof (v as Promise<unknown>).then === 'function'
}

function currentTrace(bound?: Scope): { traceId: string; spanId: string } | undefined {
  for (const raw of [shared.storage?.getStore()?.raw, bound?.raw]) {
    if (typeof raw?.trace_id === 'string' && typeof raw.span_id === 'string') return { traceId: raw.trace_id, spanId: raw.span_id }
  }
  return otelSpan()
}

/** Adds fields to every event recorded inside `fn`, across awaits. Without AsyncLocalStorage it only runs `fn`. */
export function withContext<T>(fields: Fields, fn: () => T): T {
  if (!shared.storage) return fn()
  return shared.storage.run(new Scope({ ...shared.storage.getStore()?.raw, ...fields }), fn)
}

/** Adds fields to the current withContext() or request scope, for example the user id once it is known. */
export function addContext(fields: Fields): void {
  shared.storage?.getStore()?.add(fields)
}

/** The fields of the current scope. */
export function currentContext(): Readonly<Fields> {
  return shared.storage?.getStore()?.raw ?? {}
}

/** The default logger. Reads the LENS_* environment variables on first use, or takes configure(). */
export const lens: Lens = new Lens(() => (shared.client ??= new Client()))

/** Sets up the default logger. Call it once at startup, before anything logs. */
export function configure(options: LensOptions = {}): Lens {
  const old: Client | undefined = shared.client
  shared.client = new Client(options)
  void old?.close()
  return lens
}
