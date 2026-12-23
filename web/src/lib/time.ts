export type Range = { rel: string } | { start: string; end: string }

const UNIT: Record<string, number> = { s: 1e3, m: 6e4, h: 36e5, d: 864e5, w: 6048e5 }

export const PRESETS: [string, string][] = [
  ['5m', 'Last 5 minutes'],
  ['15m', 'Last 15 minutes'],
  ['1h', 'Last hour'],
  ['6h', 'Last 6 hours'],
  ['24h', 'Last 24 hours'],
  ['7d', 'Last 7 days'],
  ['30d', 'Last 30 days'],
]

/** Milliseconds of `15m`, `1.5h`, `7d`; NaN when it is not a duration. */
export function duration(text: string): number {
  const m = /^(\d+(?:\.\d+)?)(s|m|h|d|w)$/.exec(text)
  return m ? Number(m[1]) * UNIT[m[2]!]! : NaN
}

export function resolve(r: Range, now = Date.now()): { start: number; end: number } {
  if ('rel' in r) return { start: now - (duration(r.rel) || UNIT.h!), end: now }
  return { start: Date.parse(r.start), end: Date.parse(r.end) }
}

/** What the API gets. Relative ranges stay relative, so the server's clock decides. */
export function toRequest(r: Range): { start: string; end: string } {
  return 'rel' in r ? { start: `now-${r.rel}`, end: 'now' } : r
}

const WORDS: Record<string, string> = {
  second: 's', sec: 's', s: 's', minute: 'm', min: 'm', m: 'm', hour: 'h', hr: 'h', h: 'h', day: 'd', d: 'd', week: 'w', w: 'w',
}

const pad = (n: number) => String(n).padStart(2, '0')

function dayStart(now: Date, offset = 0): Date {
  return new Date(now.getFullYear(), now.getMonth(), now.getDate() + offset)
}

function parseMoment(text: string, now: Date, base?: Date): Date | undefined {
  const t = text.trim().toLowerCase()
  if (t === 'now') return now
  const back = /^(?:now-)?(\d+(?:\.\d+)?)\s*([a-z]+?)s?(?:\s+ago)?$/.exec(t)
  if (back && WORDS[back[2]!]) return new Date(now.getTime() - Number(back[1]) * UNIT[WORDS[back[2]!]!]!)
  const clock = /^(?:(today|yesterday)\s+)?(\d{1,2}):(\d{2})(?::(\d{2}))?$/.exec(t)
  if (clock && Number(clock[2]) < 24 && Number(clock[3]) < 60) {
    const day = clock[1] ? dayStart(now, clock[1] === 'yesterday' ? -1 : 0) : new Date(base ?? now)
    day.setHours(Number(clock[2]), Number(clock[3]), Number(clock[4] ?? 0), 0)
    return day
  }
  if (t === 'today') return dayStart(now)
  if (t === 'yesterday') return dayStart(now, -1)
  const date = /^(\d{4})-(\d{2})-(\d{2})(?:[t\s]+(\d{1,2}):(\d{2})(?::(\d{2})(\.\d+)?)?\s*(z|[+-]\d{2}:?\d{2})?)?$/.exec(t)
  if (!date) return
  const [, y, mo, d, h = '0', mi = '0', s = '0', , zone] = date
  const at = zone
    ? new Date(Date.parse(`${y}-${mo}-${d}T${pad(Number(h))}:${mi}:${pad(Number(s))}${zone.toUpperCase()}`))
    : new Date(Number(y), Number(mo) - 1, Number(d), Number(h), Number(mi), Number(s))
  return Number.isNaN(at.getTime()) ? undefined : at
}

// The API takes whole numbers only, so 1.5h becomes 90m.
function whole(n: number, unit: string): Range | undefined {
  if (!(n > 0)) return
  if (Number.isInteger(n)) return { rel: `${n}${unit}` }
  const seconds = Math.round((n * UNIT[unit]!) / 1000)
  return { rel: seconds % 60 ? `${seconds}s` : `${seconds / 60}m` }
}

/** Reads `15m`, `last 2 hours`, `yesterday`, `14:00 to 14:30`, `2026-01-02 10:00 - 2026-01-02 11:00`. */
export function parseRange(text: string, now = new Date()): Range | undefined {
  const t = text.trim().toLowerCase().replace(/^(?:the\s+)?(?:last|past)\s+/, '')
  const rel = /^(\d+(?:\.\d+)?)?\s*([a-z]+?)s?$/.exec(t)
  if (rel && WORDS[rel[2]!] && (rel[1] || rel[2]!.length > 2)) return whole(Number(rel[1] ?? 1), WORDS[rel[2]!]!)
  if (t === 'today') return { start: dayStart(now).toISOString(), end: now.toISOString() }
  if (t === 'yesterday') return { start: dayStart(now, -1).toISOString(), end: dayStart(now).toISOString() }
  const parts = t.split(/\s+(?:to|until|-|–)\s+|\s*(?:\.\.|–|→)\s*/)
  if (parts.length === 1) {
    if (/^\d{4}-\d{2}-\d{2}$/.test(t)) {
      const day = parseMoment(t, now)
      return day && { start: day.toISOString(), end: dayStart(day, 1).toISOString() }
    }
    const from = parseMoment(t, now)
    return from && from < now ? { start: from.toISOString(), end: now.toISOString() } : undefined
  }
  if (parts.length !== 2) return
  const start = parseMoment(parts[0]!, now)
  const end = start && parseMoment(parts[1]!, now, start)
  return start && end && end > start ? { start: start.toISOString(), end: end.toISOString() } : undefined
}

const HMS = new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit', second: '2-digit' })
const DAY = new Intl.DateTimeFormat('en-GB', { day: '2-digit', month: 'short' })

export const clock = (t: number | string) => HMS.format(new Date(t))
export const clockMs = (t: number | string) => {
  const d = new Date(t)
  return `${HMS.format(d)}.${String(d.getMilliseconds()).padStart(3, '0')}`
}
export const day = (t: number | string) => DAY.format(new Date(t))
export const stamp = (t: number | string) => `${day(t)} ${clock(t)}`

export function rangeLabel(r: Range): string {
  if ('rel' in r) return PRESETS.find(([k]) => k === r.rel)?.[1] ?? `Last ${r.rel}`
  const a = new Date(r.start)
  const b = new Date(r.end)
  const short = (d: Date) => (d.getSeconds() ? clock(+d) : clock(+d).slice(0, 5))
  return a.toDateString() === b.toDateString() ? `${day(+a)} ${short(a)} to ${short(b)}` : `${day(+a)} ${short(a)} to ${day(+b)} ${short(b)}`
}

export function span(ms: number): string {
  if (ms > 0 && ms < 1) return `${ms.toFixed(2)} ms`
  if (ms < 1000) return `${Math.round(ms)} ms`
  if (ms < 6e4) return `${+(ms / 1e3).toFixed(1)} s`
  if (ms < 36e5) return `${+(ms / 6e4).toFixed(1)} min`
  if (ms < 864e5 * 2) return `${+(ms / 36e5).toFixed(1)} h`
  return `${Math.round(ms / 864e5)} days`
}

export function ago(t: number | string | null | undefined, now = Date.now()): string {
  if (!t) return 'never'
  const ms = now - +new Date(t)
  if (ms < 5e3) return 'just now'
  if (ms < 6e4) return `${Math.floor(ms / 1e3)} s ago`
  if (ms < 36e5) return `${Math.floor(ms / 6e4)} min ago`
  if (ms < 864e5) return `${Math.floor(ms / 36e5)} h ago`
  const days = Math.floor(ms / 864e5)
  return days === 1 ? 'yesterday' : days < 30 ? `${days} days ago` : day(t)
}

const STEPS = ['1s', '2s', '5s', '10s', '15s', '30s', '1m', '2m', '5m', '10m', '15m', '30m', '1h', '2h', '3h', '6h', '12h', '1d', '7d']

/** The smallest round step that gives at most `max` buckets. */
export function step(ms: number, max = 90): string {
  return STEPS.find((s) => ms / duration(s) <= max) ?? '7d'
}
