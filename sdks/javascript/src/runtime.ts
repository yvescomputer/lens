// Everything that differs between Node, Bun, Deno, Workers, Convex and browsers. No static node: imports,
// so any bundler can take this file.

/* eslint-disable @typescript-eslint/no-explicit-any */
const g = globalThis as any
const proc = g.process

export interface Storage<T> {
  getStore(): T | undefined
  run<R>(store: T, fn: () => R): R
}

export function builtin(name: string): any {
  try {
    return proc?.getBuiltinModule?.(name)
  } catch {
    return undefined
  }
}

export function env(name: string): string | undefined {
  try {
    return proc?.env?.[name] || undefined
  } catch {
    return undefined
  }
}

export const isBrowser = typeof g.document === 'object' && typeof g.window === 'object'

const Als = g.AsyncLocalStorage ?? (isBrowser ? undefined : builtin('node:async_hooks')?.AsyncLocalStorage)

type Escape = <R>(fn: () => R) => R

/** Leaves the caller's async context. Next.js counts Date.now(), Math.random() and fetch() inside a prerender
 * as dynamic input, and a timer would keep the whole request context alive. */
const makeEscape = (): Escape => {
  try {
    if (typeof Als?.snapshot === 'function') return Als.snapshot()
  } catch {
    // Some runtimes expose the class without snapshot().
  }
  return (fn) => fn()
}

type ConsoleMethod = 'debug' | 'log' | 'info' | 'warn' | 'error' | 'trace'

interface Shared {
  storage: Storage<any> | undefined
  escape: Escape
  console: Record<ConsoleMethod, (...args: unknown[]) => void>
  /** The default client, set by configure() or on first use of `lens`. */
  client?: any
  clients: Set<any>
  hooked?: boolean
}

function makeShared(): Shared {
  const native = {} as Shared['console']
  for (const m of ['debug', 'log', 'info', 'warn', 'error', 'trace'] as const) {
    native[m] = (g.console?.[m] ?? (() => {})).bind(g.console)
  }
  return { storage: Als ? new Als() : undefined, escape: makeEscape(), console: native, clients: new Set() }
}

// On globalThis because bundlers (Next.js above all) and ESM/CJS give one process several copies of this module.
export const shared: Shared = (g[Symbol.for('@yvescomputer/lens/1')] ??= makeShared())

export function warn(text: string): void {
  try {
    const line = `lens: ${text}`
    if (typeof proc?.stderr?.write === 'function') proc.stderr.write(line + '\n')
    else shared.console.error(line)
  } catch {
    // Nothing left to tell anyone.
  }
}

const zlib = isBrowser ? undefined : builtin('node:zlib')

/** Returns undefined where the runtime cannot compress; the caller then sends plain text. */
export async function gzip(text: string): Promise<Uint8Array<ArrayBuffer> | undefined> {
  if (typeof zlib?.gzip === 'function') {
    return new Promise((resolve) => zlib.gzip(text, (err: unknown, out: Uint8Array<ArrayBuffer>) => resolve(err ? undefined : out)))
  }
  if (typeof g.CompressionStream !== 'function' || typeof g.Response !== 'function') return undefined
  try {
    const stream = new Response(text).body!.pipeThrough(new CompressionStream('gzip'))
    return new Uint8Array(await new Response(stream).arrayBuffer())
  } catch {
    return undefined
  }
}

const encoder = new TextEncoder()

export const byteLength: (s: string) => number =
  typeof g.Buffer?.byteLength === 'function' ? (s) => g.Buffer.byteLength(s) : (s) => encoder.encode(s).length

/** The longest prefix of whole characters that fits in max bytes. */
export function prefix(s: string, max: number): string {
  return s.slice(0, encoder.encodeInto(s, new Uint8Array(max)).read)
}

export function randomHex(bytes: number): string {
  const b = shared.escape(() => crypto.getRandomValues(new Uint8Array(bytes)))
  let out = ''
  for (const x of b) out += (x < 16 ? '0' : '') + x.toString(16)
  return out
}

/** The host's "keep this request alive" hook on Vercel and on platforms that run Next.js. */
export function requestContext(): { waitUntil?: (p: Promise<unknown>) => void } | undefined {
  return g[Symbol.for('@vercel/request-context')]?.get?.() ?? g[Symbol.for('@next/request-context')]?.get?.()
}

const spanKey = Symbol.for('OpenTelemetry Context Key SPAN')

/** Ids of the active OpenTelemetry span, if the app runs OpenTelemetry. */
export function otelSpan(): { traceId: string; spanId: string } | undefined {
  const api = g[Symbol.for('opentelemetry.js.api.1')]
  if (!api) return undefined
  const span = api.context?.active?.()?.getValue?.(spanKey)
  const ids = span?.spanContext?.()
  return ids?.traceId && !/^0+$/.test(ids.traceId) ? ids : undefined
}

/** Flushes on a natural exit and on SIGTERM/SIGINT. The signal is raised again, so exit codes stay the same;
 * if the app has its own handler, that one stays in charge of exiting. */
export function hookProcess(): void {
  if (shared.hooked || typeof proc?.on !== 'function') return
  shared.hooked = true
  const drain = () => Promise.all([...shared.clients].map((c) => c.drain()))
  proc.on('beforeExit', async () => {
    if (![...shared.clients].some((c) => c.unsent > 0)) return
    await drain()
    for (const c of shared.clients) if (c.unsent > 0) void c.close(1)
  })
  proc.on('exit', () => {
    let left = 0
    for (const c of shared.clients) left += c.unsent
    if (left) warn(`${left} events were not sent. Call "await lens.close()" before process.exit().`)
  })
  for (const signal of ['SIGTERM', 'SIGINT']) {
    const handler = async () => {
      await drain()
      if (proc.listenerCount(signal) > 1) return
      proc.removeListener(signal, handler)
      proc.kill(proc.pid, signal)
    }
    try {
      proc.on(signal, handler)
    } catch {
      // Worker runtimes may refuse signal handlers.
    }
  }
}
