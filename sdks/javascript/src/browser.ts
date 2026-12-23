import type { LensOptions } from './client.js'
import { Client, MAX_KEEPALIVE } from './client.js'
import type { Fields } from './encode.js'
import { Lens, lens as defaultLens } from './lens.js'
import { shared } from './runtime.js'

export { lens } from './lens.js'
export type { Lens } from './lens.js'
export type { LensOptions, Level } from './client.js'

export interface BrowserOptions extends LensOptions {
  /** Record uncaught errors and unhandled promise rejections. Default: true. */
  captureErrors?: boolean
}

/** Sets up `lens` for a page. Anything still queued goes out when the page is hidden or closed.
 * Pass `endpoint` (your own route, see `browserRoute` in ./next) so that no token reaches the browser. */
export function configureBrowser(options: BrowserOptions): Lens {
  const client = new Client(options)
  const old: Client | undefined = shared.client
  shared.client = client
  void old?.close()
  const lens = new Lens(() => client)
  if (typeof addEventListener !== 'function') return lens

  const leave = () => {
    client.evacuate((body, url, headers) => sendOnExit(body, url, headers, Boolean(options.endpoint)), MAX_KEEPALIVE, 1)
    // What does not fit goes the normal way: a hidden page usually lives on.
    void client.flush()
  }
  // A page can be discarded without pagehide on mobile, so going hidden counts as leaving.
  addEventListener('visibilitychange', () => document.visibilityState === 'hidden' && leave(), { capture: true })
  addEventListener('pagehide', leave, { capture: true })

  if (options.captureErrors !== false) {
    addEventListener('error', (e: ErrorEvent) => {
      if (e.error || e.message) lens.error(e.message || 'Uncaught error', { ...page(), error: e.error, source: e.filename, line: e.lineno, column: e.colno })
    })
    addEventListener('unhandledrejection', (e: PromiseRejectionEvent) => lens.error('Unhandled promise rejection', { ...page(), error: e.reason }))
  }
  return lens
}

function sendOnExit(body: string, url: string, headers: Record<string, string>, beacon: boolean): boolean {
  try {
    // A beacon cannot carry an Authorization header, so it only serves token-free endpoints.
    if (beacon && navigator.sendBeacon?.(url, new Blob([body], { type: headers['Content-Type']! }))) return true
    void fetch(url, { method: 'POST', headers, body, keepalive: true }).catch(() => {})
    return true
  } catch {
    return false
  }
}

function page(): Fields {
  return { page: location.pathname, user_agent: navigator.userAgent }
}

/** For `useReportWebVitals` from next/web-vitals or the web-vitals package. */
export function reportWebVitals(
  metric: { id: string; name: string; value: number; delta?: number; rating?: string; navigationType?: string },
  lens: Lens = defaultLens,
): void {
  lens.info(`web vital ${metric.name}`, {
    kind: 'web_vital',
    name: metric.name,
    value: metric.value,
    rating: metric.rating,
    navigation_type: metric.navigationType,
    metric_id: metric.id,
    ...(typeof location === 'object' && { page: location.pathname }),
  })
}
