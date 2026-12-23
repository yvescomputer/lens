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
  /** Set while captureConsole records a line that the console has already printed. */
  captured?: boolean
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
  const b = new Uint8Array(bytes)
  shared.escape(() => {
    try {
      crypto.getRandomValues(b)
    } catch {
      // Convex mutations may only use the seeded Math.random. These ids are labels, not secrets.
      for (let i = 0; i < bytes; i++) b[i] = Math.random() * 256
    }
  })
  let out = ''
  for (const x of b) out += (x < 16 ? '0' : '') + x.toString(16)
  return out
}

/** setTimeout, or nothing in runtimes that refuse timers. */
export function later(fn: () => void, ms: number): ReturnType<typeof setTimeout> | undefined {
  try {
    return setTimeout(fn, ms)
  } catch {
    return undefined
  }
}

/** Convex's own runtime, not its Node actions. It ends a query or mutation that touches a timer, and no catch sees that. */
export const inConvex = (): boolean => typeof g.Convex?.asyncSyscall === 'function' && !proc?.versions?.node

/** True in Convex queries and mutations. Only a refused fetch tells them from actions without ending them. Port 0 is
 * never open, so in an action it fails at once. */
export async function convexForbidsSending(): Promise<boolean> {
  try {
    await g.fetch('http://127.0.0.1:0/')
  } catch (error) {
    return String(error).includes('queries and mutations')
  }
  return false
}

/** The host's "keep this request alive" hook on Vercel and on platforms that run Next.js. */
export function requestContext(): { waitUntil?: (p: Promise<unknown>) => void } | undefined {
  return g[Symbol.for('@vercel/request-context')]?.get?.() ?? g[Symbol.for('@next/request-context')]?.get?.()
}

const spanKey = Symbol.for('OpenTelemetry Context Key SPAN')
const suppressKey = Symbol.for('OpenTelemetry SDK Context Key SUPPRESS_TRACING')

const otel = () => g[Symbol.for('opentelemetry.js.api.1')]

/** Runs `fn` with OpenTelemetry tracing off. Otherwise every delivery would make a span, and with LensSpanExporter
 * that span would cause the next delivery, forever. */
export function untraced<T>(fn: () => T): T {
  const manager = otel()?.context
  const context = manager?.active?.()
  return typeof context?.setValue === 'function' ? manager.with(context.setValue(suppressKey, true), fn) : fn()
}

/** Ids of the active OpenTelemetry span, if the app runs OpenTelemetry. */
export function otelSpan(): { traceId: string; spanId: string } | undefined {
  const span = otel()?.context?.active?.()?.getValue?.(spanKey)
  const ids = span?.spanContext?.()
  return ids?.traceId && !/^0+$/.test(ids.traceId) ? ids : undefined
}

export interface Remains {
  url: string
  headers: Record<string, string>
  bodies: string[]
}

const SEND_SYNC = `let s='';process.stdin.on('data',d=>s+=d).on('end',async()=>{const{url,headers,bodies}=JSON.parse(s)
for(const b of bodies){const r=await fetch(url,{method:'POST',headers,redirect:'manual',body:require('node:zlib').gzipSync(b)});if(!r.ok)process.exit(1)}process.exit(0)})`

/** Nothing asynchronous runs after process.exit() or a crash, and the last events before one matter most (Next.js calls
 * process.exit() on SIGTERM too). So a short-lived child process sends them while this one waits, 3 s at most.
 * The token goes through stdin, never through the arguments. */
function sendSync(remains: Remains | undefined): boolean {
  if (!remains || !proc.execPath || proc.versions?.electron || proc.versions?.deno) return false
  try {
    const { status } = builtin('node:child_process').spawnSync(proc.execPath, ['-e', SEND_SYNC], {
      input: JSON.stringify(remains),
      stdio: ['pipe', 'ignore', 'ignore'],
      env: { ...proc.env, NODE_OPTIONS: '' },
      timeout: 3000,
      killSignal: 'SIGKILL',
      windowsHide: true,
    })
    return status === 0
  } catch {
    return false
  }
}

/** Flushes on a natural exit and on SIGTERM/SIGINT. If nobody else listens, the signal is raised again afterwards, so
 * the process ends as it would have without this. Otherwise the other handler stays in charge of exiting. */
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
    for (const c of shared.clients) {
      const left = c.unsent
      if (left && !sendSync(c.remains())) warn(`${left} events were not sent before the process ended.`)
    }
  })
  for (const signal of ['SIGTERM', 'SIGINT']) {
    const handler = async () => {
      // Removed at once: a second Ctrl-C ends the process, and libraries that only exit when they are the last
      // listener (signal-exit) still do. First in line, so a once() handler of the app is still counted.
      proc.removeListener(signal, handler)
      const alone = proc.listenerCount(signal) === 0
      await drain()
      if (alone) proc.kill(proc.pid, signal)
      else proc.prependListener(signal, handler)
    }
    try {
      proc.prependListener(signal, handler)
    } catch {
      // Worker runtimes may refuse signal handlers.
    }
  }
}
