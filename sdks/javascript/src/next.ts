import type { LensOptions } from './client.js'
import type { Fields } from './encode.js'
import { captureConsole } from './console.js'
import { configure, isControlFlow, lens, withContext } from './lens.js'
import { toLevel } from './levels.js'
import { requestContext } from './runtime.js'
import { newSpanId } from './trace.js'

export { addContext, lens, withContext } from './lens.js'
export { reportWebVitals } from './browser.js'

export interface RegisterOptions extends LensOptions {
  /** Also record console.* calls. */
  captureConsole?: boolean
}

let undoConsole: (() => void) | undefined

/** Call from `register()` in instrumentation.ts. Works in the Node and the Edge runtime. */
export function registerLens(options: RegisterOptions = {}): void {
  const { captureConsole: capture, ...rest } = options
  const release = process.env.VERCEL_GIT_COMMIT_SHA?.slice(0, 12)
  configure({
    env: process.env.LENS_ENV || process.env.VERCEL_ENV || process.env.NODE_ENV,
    ...rest,
    fields: { ...(release && { release }), ...rest.fields },
  })
  undoConsole?.()
  undoConsole = capture ? captureConsole() : undefined
}

interface ErrorRequest {
  path: string
  method: string
  headers: Record<string, string | string[] | undefined>
}
interface ErrorContext {
  routerKind: string
  routePath: string
  routeType: string
  renderSource?: string
  revalidateReason?: string
}

/** Export from instrumentation.ts as `onRequestError`. Records every error Next.js catches on the server. */
export async function onRequestError(error: unknown, request: Readonly<ErrorRequest>, context: Readonly<ErrorContext>): Promise<void> {
  if (isControlFlow(error)) return
  const message = error instanceof Error ? error.message : String(error)
  lens.error(message || 'Request failed', {
    error,
    method: request.method,
    path: pathOnly(request.path),
    route: context.routePath,
    route_type: context.routeType,
    router: context.routerKind,
    render_source: context.renderSource,
    revalidate_reason: context.revalidateReason,
  })
  finish()
}

export interface RouteOptions<A extends unknown[]> {
  /** Extra fields for the request event. */
  fields?: (...args: A) => Fields
  /** Route name, for example `/api/users/[id]`. Default: the path. */
  route?: string
}

/** Wraps a route handler. Logs inside carry the request and trace ids, and the request itself becomes one
 * event with method, path, status and duration. Events go out after the response through waitUntil. */
export function withLens<A extends [Request, ...unknown[]], R>(
  handler: (...args: A) => R | Promise<R>,
  options: RouteOptions<A> = {},
): (...args: A) => Promise<R> {
  return async (...args) => {
    if (!lens.enabled('error')) return handler(...args)
    const request = args[0]
    const path = pathOnly(request.url)
    const requestId = cleanId(request.headers.get('x-request-id') ?? request.headers.get('x-vercel-id')) ?? newSpanId()
    try {
      return await withContext({ request_id: requestId }, () =>
        lens.span(
          `${request.method} ${options.route ?? path}`,
          { method: request.method, path, route: options.route, ...extra(options.fields, args), traceparent: request.headers.get('traceparent') },
          async (span) => {
            try {
              const result = await handler(...args)
              if (result instanceof Response) {
                span.set({ http_status: result.status, ...(result.status >= 500 && { status: 'error' }) })
              }
              return result
            } catch (error) {
              span.set({ http_status: thrownStatus(error) })
              throw error
            }
          },
        ),
      )
    } finally {
      finish()
    }
  }
}

/** redirect() and notFound() carry their status at the end of the digest: `NEXT_REDIRECT;replace;/login;307;`. */
function thrownStatus(error: unknown): number | undefined {
  if (!isControlFlow(error)) return 500
  return Number(/;(\d{3});?$/.exec((error as { digest: string }).digest)?.[1]) || undefined
}

function extra<A extends unknown[]>(fields: RouteOptions<A>['fields'], args: A): Fields | undefined {
  try {
    return fields?.(...args)
  } catch (error) {
    lens.warn('The fields option of withLens threw', { error })
    return undefined
  }
}

/** On serverless hosts: flush now and keep the function alive until done. On a server the timer does it. */
function finish(): void {
  const ctx = requestContext()
  if (typeof ctx?.waitUntil === 'function') ctx.waitUntil(lens.flush(5000))
}

function pathOnly(url: string): string {
  const path = url.replace(/^[a-z]+:\/\/[^/]*/i, '')
  return path.split(/[?#]/, 1)[0] || '/'
}

function cleanId(id: string | null): string | undefined {
  return id && /^[\w:.-]{1,128}$/.test(id) ? id : undefined
}

const MAX_BROWSER_BODY = 262_144
const MAX_BROWSER_EVENTS = 500

/** A route handler that takes events from ./browser and forwards them, so the token stays on the server:
 * `export const POST = browserRoute()` with `configureBrowser({ endpoint: '/api/lens' })`.
 * Only same-origin requests are accepted; put it behind your own rate limit if the site is public. */
export function browserRoute(options: { service?: string } = {}): (request: Request) => Promise<Response> {
  return async (request) => {
    if (!sameOrigin(request)) return new Response(null, { status: 403 })
    const body = await readLimited(request, MAX_BROWSER_BODY)
    if (body === undefined) return new Response(null, { status: 413 })
    for (const line of body.split('\n').slice(0, MAX_BROWSER_EVENTS)) {
      try {
        const { _id, _time, level, message, service, env, trace_id, span_id, ...fields } = JSON.parse(line)
        lens.record({
          time: Date.parse(_time),
          level: toLevel(level),
          message: String(message),
          fields: { ...fields, trace_id, span_id, service: options.service ?? service, source_kind: 'browser' },
        })
      } catch {
        // One broken line must not cost the others.
      }
    }
    finish()
    return new Response(null, { status: 204 })
  }
}

function sameOrigin(request: Request): boolean {
  const site = request.headers.get('sec-fetch-site')
  if (site) return site === 'same-origin'
  // Browsers without that header still send Origin with a POST.
  const origin = request.headers.get('origin')?.replace(/^https?:\/\//, '')
  return origin !== undefined && origin === (request.headers.get('host') ?? new URL(request.url).host)
}

async function readLimited(request: Request, limit: number): Promise<string | undefined> {
  const reader = request.body?.getReader()
  if (!reader) return ''
  const decoder = new TextDecoder()
  let size = 0
  let text = ''
  for (;;) {
    const { done, value } = await reader.read()
    if (done) return text + decoder.decode()
    size += value.byteLength
    if (size > limit) {
      void reader.cancel()
      return undefined
    }
    text += decoder.decode(value, { stream: true })
  }
}
