import { Client, type LensOptions } from './client.js'
import type { Fields } from './encode.js'
import { Lens } from './lens.js'
import { byteLength } from './runtime.js'

export type { Lens } from './lens.js'
export type { LensOptions } from './client.js'

interface Scheduler {
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  runAfter(delayMs: number, fn: any, args: any): Promise<unknown>
}

type WithLog<C> = C & { log: Lens }
type Handler<C, A, R> = (ctx: C, args: A) => Promise<R>
type LogHandler<C, A, R> = (ctx: WithLog<C>, args: A) => R | Promise<R>

export interface ConvexLens {
  /** Wraps an action or httpAction handler. `ctx.log` is a logger; events are sent before the action returns,
   * which waits 2 s at most (`closeTimeoutMs`). */
  action<C extends object, A, R>(name: string, handler: LogHandler<C, A, R>): Handler<C, A, R>
  /** Wraps a mutation handler. Mutations cannot use the network, so what the handler logs goes to `ship` through the
   * scheduler when the mutation commits. Nothing is scheduled when it logs nothing. If it throws, the scheduled call is rolled back, so they are printed instead. */
  mutation<C extends { scheduler: Scheduler }, A, R>(name: string, handler: LogHandler<C, A, R>): Handler<C, A, R>
  /** Wraps a query handler. Queries can neither use the network nor schedule, so `ctx.log` only prints. */
  query<C extends object, A, R>(name: string, handler: LogHandler<C, A, R>): Handler<C, A, R>
  /** The handler of the internal action that mutations hand their events to. */
  ship(ctx: unknown, args: { lines: string[] }): Promise<null>
}

export interface ConvexOptions extends LensOptions {
  /** Reference to the internal action that runs `ship`, for example `() => internal.lens.ship`. Needed for mutations. */
  ship?: () => unknown
}

// Convex accepts arrays of at most 8192 values and arguments of 5 MB.
const MAX_MUTATION_EVENTS = 1000
const MAX_MUTATION_BYTES = 1_000_000
/** The caller of an action waits for the delivery, so it must be short when the server is away. */
const MAX_WAIT = 2000

/** Logging for Convex functions. Every call gets its own client: no timers, no state shared between calls. */
export function convexLens(options: ConvexOptions = {}): ConvexLens {
  const { ship, ...base } = options
  const client = (more: LensOptions = {}) => new Client({ service: 'convex', closeTimeoutMs: MAX_WAIT, ...withoutUndefined(base), ...more, manual: true })
  const logger = (c: Client, name: string, kind: string) => new Lens(() => c).with({ function: name, function_type: kind })
  const print = (level: LensOptions = {}) => client({ token: '', console: 'json', ...level })

  return {
    // The span gives every function a duration and an outcome.
    action: (name, handler) => async (ctx, args) => {
      const c = client()
      const log = logger(c, name, 'action')
      try {
        return await log.span(name, async (span) => handler(withLog(ctx, span.log), args))
      } finally {
        await c.close()
      }
    },
    mutation: (name, handler) => async (ctx, args) => {
      if (!ship) return handler(withLog(ctx, logger(print(), name, 'mutation')), args)
      const c = client({ maxQueue: MAX_MUTATION_EVENTS })
      const log = logger(c, name, 'mutation')
      let quiet = false
      let result
      try {
        result = await log.span(name, async (span) => {
          const value = await handler(withLog(ctx, span.log), args)
          quiet = c.unsent === 0
          return value
        })
      } catch (err) {
        c.printQueue()
        throw err
      }
      // The clock stands still in a mutation, so its span alone is not worth a function call.
      if (quiet) return result
      const calls: Promise<unknown>[] = []
      c.evacuate((body) => calls.push(ctx.scheduler.runAfter(0, ship(), { lines: body.split('\n') })) > 0, MAX_MUTATION_BYTES)
      await Promise.all(calls)
      return result
    },
    query: (name, handler) => async (ctx, args) => handler(withLog(ctx, logger(print(), name, 'query')), args),
    ship: async (_ctx, { lines }) => {
      const c = client()
      for (const line of lines) c.push({ line, size: byteLength(line) })
      await c.flush()
      return null
    },
  }
}

function withLog<C extends object>(ctx: C, log: Lens): WithLog<C> {
  return { ...ctx, log }
}

function withoutUndefined(options: LensOptions): LensOptions {
  return Object.fromEntries(Object.entries(options as Fields).filter(([, v]) => v !== undefined))
}
