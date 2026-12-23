// Sample logs of a small shop with one incident in them. The landing page and the dev
// mock server use the same story, so the agent transcript and the live view agree.
import type { LogEvent } from '../api'

/** The incident starts this long before the end of the generated range. */
export const INCIDENT_MS = 24 * 6e4
const DEPLOY_MS = INCIDENT_MS + 40e3

export function random(seed: number): () => number {
  return () => {
    seed = (seed + 0x6d2b79f5) | 0
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed)
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
}

const HEX = '0123456789abcdef'
const hex = (r: () => number, n: number) => Array.from({ length: n }, () => HEX[Math.floor(r() * 16)]).join('')
const pick = <T,>(r: () => number, xs: readonly T[]) => xs[Math.floor(r() * xs.length)]!

const PATHS = ['/', '/search', '/products/trail-shoe', '/products/rain-jacket', '/cart', '/api/cart', '/api/recommendations'] as const
const JOBS = ['send-receipt', 'resize-image', 'sync-stock', 'expire-carts'] as const
const REGIONS = ['eu-west', 'eu-west', 'us-east'] as const

type Draft = Omit<LogEvent, '_id' | '_time'> & { after?: number }

/** One moment of traffic: a single line, or a checkout that touches three services. */
function moment(r: () => number, incident: boolean): Draft[] {
  const region = pick(r, REGIONS)
  const x = r()
  if (x < 0.46) {
    const path = pick(r, PATHS)
    const ms = Math.round(12 + r() * r() * 240)
    const status = r() < 0.03 ? 404 : r() < 0.05 ? 304 : 200
    return [{
      level: 'info', service: 'web', message: `GET ${path} ${status} in ${ms} ms`,
      attrs: { http: { method: 'GET', path, status }, duration_ms: ms, region, user_id: `u_${Math.floor(r() * 900 + 100)}` },
    }]
  }
  if (x < 0.62) {
    const job = pick(r, JOBS)
    const ms = Math.round(40 + r() * 900)
    if (r() < 0.04) return [{ level: 'warn', service: 'worker', message: `job ${job} slow: ${ms + 4000} ms`, attrs: { job, duration_ms: ms + 4000, queue_depth: Math.floor(r() * 60) } }]
    return [{ level: r() < 0.4 ? 'debug' : 'info', service: 'worker', message: `job ${job} done in ${ms} ms`, attrs: { job, duration_ms: ms, attempt: 1 } }]
  }
  if (x < 0.72) {
    const ok = r() > 0.12
    return [{
      level: ok ? 'info' : 'warn', service: 'auth', message: ok ? `user u_${Math.floor(r() * 900 + 100)} signed in` : 'login failed: wrong password',
      attrs: { method: pick(r, ['password', 'passkey', 'google']), region, ip: `203.0.113.${Math.floor(r() * 250)}` },
    }]
  }
  // A checkout: web -> checkout -> payments.
  const trace_id = hex(r, 32)
  const order = `ord_${hex(r, 8)}`
  const amount = Math.round(r() * 22000 + 900) / 100
  const spans = [hex(r, 16), hex(r, 16), hex(r, 16)] as const
  // The provider takes its time in eu-west. Until the new timeout, that was only slow.
  const answers = Math.round(region === 'eu-west' ? 1900 + r() * 2000 : 1100 + r() * 900)
  const broken = incident && answers > 3000
  const version = incident ? '2.14.0' : '2.13.4'
  const provider = broken ? 3000 : answers
  const span = (i: 0 | 1 | 2, name: string, ms: number) => ({ kind: 'span', name, duration_ms: ms, ...(i ? { parent_span_id: spans[i - 1] } : {}) })
  const out: Draft[] = [
    { level: 'info', service: 'checkout', message: `order ${order} started`, trace_id, span_id: spans[1], after: 13, attrs: { order_id: order, amount, currency: 'EUR', items: Math.ceil(r() * 4), region } },
  ]
  if (broken) {
    out.push(
      {
        level: 'error', service: 'payments', message: `charge failed for ${order}: provider timed out after 3000 ms`, trace_id, span_id: spans[2], after: 19,
        attrs: { ...span(2, 'provider.charge', provider), order_id: order, region, version, provider: 'cardhub', timeout_ms: 3000, error: { type: 'ProviderTimeout', message: 'no response after 3000 ms', stack: 'ProviderTimeout: no response after 3000 ms\n    at charge (/app/provider.js:88:11)\n    at async pay (/app/routes/charges.js:31:18)' } },
      },
      { level: 'error', service: 'checkout', message: `order ${order} failed: payment not confirmed`, trace_id, span_id: spans[1], after: 12, attrs: { ...span(1, 'checkout.pay', provider + 12), order_id: order, amount, region, http: { status: 502 } } },
      { level: 'error', service: 'web', message: `POST /api/checkout 502 in ${provider + 31} ms`, trace_id, span_id: spans[0], after: 0, attrs: { ...span(0, 'POST /api/checkout', provider + 31), http: { method: 'POST', path: '/api/checkout', status: 502 }, region } },
    )
  } else {
    out.push(
      { level: 'info', service: 'payments', message: `charged ${amount.toFixed(2)} EUR for ${order}`, trace_id, span_id: spans[2], after: 19, attrs: { ...span(2, 'provider.charge', provider), order_id: order, region, version, provider: 'cardhub', timeout_ms: incident ? 3000 : 10000 } },
      { level: 'info', service: 'web', message: `POST /api/checkout 201 in ${provider + 38} ms`, trace_id, span_id: spans[0], after: 0, attrs: { ...span(0, 'POST /api/checkout', provider + 38), http: { method: 'POST', path: '/api/checkout', status: 201 }, region } },
    )
  }
  return out
}

let serial = 0

function stamp(d: Draft, at: number, r: () => number): LogEvent {
  const { after = 0, ...rest } = d
  return { _id: `evt_${(serial++).toString(36).padStart(6, '0')}${hex(r, 6)}`, _time: new Date(at + after).toISOString(), ...rest }
}

/** Events between now-ms and now, oldest first. */
export function sampleLogs(now: number, ms: number, total: number, seed = 7): LogEvent[] {
  const r = random(seed)
  const out: LogEvent[] = []
  const moments = total / 1.45
  for (let i = 0; i < moments; i++) {
    const at = now - ms + ((i + r()) / moments) * ms
    // Traffic breathes a little, so the histogram looks like traffic and not like a fence.
    if (r() > 0.72 + 0.28 * Math.sin(at / 4.1e5) * Math.cos(at / 1.7e5)) continue
    for (const d of moment(r, at > now - INCIDENT_MS)) out.push(stamp(d, at, r))
  }
  if (ms > DEPLOY_MS) {
    out.push(stamp({ level: 'info', service: 'payments', message: 'deployed payments 2.14.0', attrs: { version: '2.14.0', previous: '2.13.4', change: 'lower provider timeout from 10000 to 3000 ms' } }, now - DEPLOY_MS, r))
  }
  return out.filter((e) => Date.parse(e._time) <= now).sort((a, b) => (a._time < b._time ? -1 : 1))
}

/** Calls back with fresh events at an uneven, human-looking pace. Returns a stop function. */
export function stream(onEvent: (e: LogEvent) => void, perSecond = 2.2): () => void {
  const r = random(Date.now())
  let timer: ReturnType<typeof setTimeout>
  const later = new Set<ReturnType<typeof setTimeout>>()
  const tick = () => {
    for (const d of moment(r, true)) {
      const at = Date.now()
      const t = setTimeout(() => {
        later.delete(t)
        onEvent(stamp({ ...d, after: 0 }, at + (d.after ?? 0), r))
      }, d.after ?? 0)
      later.add(t)
    }
    timer = setTimeout(tick, ((0.3 + r() * 1.4) * 1000) / perSecond)
  }
  timer = setTimeout(tick, 300)
  return () => {
    clearTimeout(timer)
    later.forEach(clearTimeout)
  }
}
