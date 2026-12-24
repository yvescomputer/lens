// What the start page says: one sentence about the state of things, worked out from numbers.
import type { Monitor, Pattern, QueryResult } from '../api'
import type { Mood } from '../brand/shapes'
import { full, plural } from '../lib/format'

export interface Service {
  name: string
  events: number
  errors: number
  p95: number | null
  before?: { events: number; errors: number; p95: number | null }
}

const col = (r: QueryResult, name: string) => r.columns.findIndex((c) => c.name === name)

/** Joins two results of the same query, the second one for the time before. */
export function servicesOf(now: QueryResult, before: QueryResult): Service[] {
  const read = (r: QueryResult) =>
    r.rows.map((row) => {
      const p95 = row[col(r, 'p95')]
      return { name: String(row[col(r, 'service')] ?? ''), events: Number(row[col(r, 'events')]), errors: Number(row[col(r, 'errors')]), p95: p95 === null || p95 === undefined ? null : Number(p95) }
    })
  const old = new Map(read(before).map(({ name, ...rest }) => [name, rest]))
  const list: Service[] = read(now).map((s) => ({ ...s, before: old.get(s.name) }))
  const here = new Set(list.map((s) => s.name))
  // A service that said something before and nothing now may be down, so it is not left out.
  for (const [name, b] of old) if (!here.has(name)) list.push({ name, events: 0, errors: 0, p95: null, before: b })
  return list.sort((a, b) => b.errors - a.errors || b.events - a.events)
}

const sum = (list: Service[], of: (s: Service) => number) => list.reduce((n, s) => n + of(s), 0)

export interface Totals {
  events: number
  errors: number
  eventsBefore: number
  errorsBefore: number
}
export const totals = (list: Service[]): Totals => ({
  events: sum(list, (s) => s.events),
  errors: sum(list, (s) => s.errors),
  eventsBefore: sum(list, (s) => s.before?.events ?? 0),
  errorsBefore: sum(list, (s) => s.before?.errors ?? 0),
})

const bad = (p: Pattern) => (p.levels ?? []).some((l) => l === 'error' || l === 'fatal')
/** More than twice the errors, and enough of them not to be chance. */
export const jumped = (now: number, before: number) => now >= 5 && now > before * 2

export interface Verdict {
  title: string
  mood: Mood
  /** Something needs a person. */
  bad: boolean
}

export function verdict(t: Totals, monitors: Monitor[], fresh: Pattern[]): Verdict {
  const on = monitors.filter((m) => m.enabled)
  const firing = on.filter((m) => m.state === 'firing')
  if (firing.length === 1) return { title: `Alarm: ${firing[0]!.name}.`, mood: 'alert', bad: true }
  if (firing.length) return { title: `${firing.length} monitors are firing.`, mood: 'alert', bad: true }
  if (!t.events) return { title: t.eventsBefore ? 'It went silent.' : 'No logs lately.', mood: t.eventsBefore ? 'alert' : 'asleep', bad: t.eventsBefore > 0 }
  // Without an earlier window everything would look new.
  if (t.eventsBefore && jumped(t.errors, t.errorsBefore)) return { title: 'More errors than usual.', mood: 'alert', bad: true }
  if (t.eventsBefore && fresh.some(bad)) return { title: 'A new error appeared.', mood: 'searching', bad: true }
  if (on.some((m) => m.state === 'error')) return { title: 'A check does not run.', mood: 'searching', bad: true }
  return { title: t.errors ? 'Nothing unusual.' : 'All quiet.', mood: 'idle', bad: false }
}

export function sentence(t: Totals, unit: string): string {
  if (!t.events && !t.eventsBefore) return `Nothing arrived in the last two ${unit}s.`
  if (!t.events) return `Nothing arrived in the last ${unit}. The ${unit} before had ${plural(t.eventsBefore, 'event')}.`
  const now = `${plural(t.events, 'event')} in the last ${unit}, ${t.errors ? `${full(t.errors)} of them ${t.errors === 1 ? 'an error' : 'errors'}` : 'none of them an error'}.`
  if (!t.eventsBefore) return `${now} There is no ${unit} before that to compare with.`
  return `${now} The ${unit} before had ${t.errorsBefore ? plural(t.errorsBefore, 'error') : 'no errors'}.`
}
