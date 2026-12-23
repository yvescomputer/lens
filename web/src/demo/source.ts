import type { CompareResult, Dataset, Difference, Field, LogEvent, LogSource, Pattern, QueryResult } from '../api'
import { duration } from '../lib/time'
import { source } from '../lql/edit'
import { ApiError } from '../api'
import { compileFilter, flat, run } from './eval'
import { stream } from './data'

export function when(text: string | undefined, now: number, fallback: number): number {
  if (!text) return fallback
  if (text === 'now') return now
  if (text.startsWith('now-')) return now - duration(text.slice(4))
  return Date.parse(text)
}

const template = (message: string) =>
  message
    .replace(/\bord_[0-9a-f]+\b|\bu_\d+\b|[0-9a-f]{12,}/g, '<*>')
    .replace(/\b\d+(\.\d+)?\b/g, '<*>')

export function findPatterns(events: LogEvent[], start: number, end: number, limit = 20): Pattern[] {
  const groups = new Map<string, LogEvent[]>()
  for (const e of events) {
    const key = template(e.message ?? '')
    const g = groups.get(key)
    if (g) g.push(e)
    else groups.set(key, [e])
  }
  return [...groups]
    .sort((a, b) => b[1].length - a[1].length)
    .slice(0, limit)
    .map(([t, es]) => {
      const histogram = Array.from({ length: 24 }, () => 0)
      for (const e of es) histogram[Math.min(23, Math.floor(((Date.parse(e._time) - start) / (end - start)) * 24))]!++
      const last = es.at(-1)!
      return {
        template: t, count: es.length, share: es.length / events.length,
        levels: [...new Set(es.map((e) => e.level ?? ''))], services: [...new Set(es.map((e) => e.service ?? ''))],
        first_seen: es[0]!._time, last_seen: last._time, sample_id: last._id, sample: last.message ?? '', histogram,
      }
    })
}

function leaves(e: LogEvent): Map<string, unknown> {
  const out = new Map<string, unknown>()
  const walk = (v: unknown, path: string) => {
    if (v && typeof v === 'object' && !Array.isArray(v)) for (const [k, x] of Object.entries(v)) walk(x, path ? `${path}.${k}` : k)
    else out.set(path, v)
  }
  walk(flat(e as unknown as Record<string, unknown>), '')
  return out
}

export function describeFields(events: LogEvent[]): Field[] {
  const seen = new Map<string, { count: number; type: string; values: Map<string, number> }>()
  for (const e of events.slice(-2000)) {
    for (const [name, v] of leaves(e)) {
      const f = seen.get(name) ?? { count: 0, type: name === '_time' ? 'datetime' : typeof v === 'number' ? 'long' : typeof v === 'boolean' ? 'bool' : typeof v === 'object' ? 'dynamic' : 'string', values: new Map() }
      if (typeof v === 'number' && !Number.isInteger(v)) f.type = 'real'
      f.count++
      const key = String(v).slice(0, 60)
      f.values.set(key, (f.values.get(key) ?? 0) + 1)
      seen.set(name, f)
    }
  }
  return [...seen]
    .map(([name, f]) => ({ name, type: f.type, count: f.count, examples: [...f.values].sort((a, b) => b[1] - a[1]).slice(0, 5).map(([v]) => v) }))
    .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name))
}

export function compareEvents(now: LogEvent[], before: LogEvent[], limit = 20): CompareResult {
  const tally = (events: LogEvent[]) => {
    const n = new Map<string, number>()
    for (const e of events) for (const [f, v] of leaves(e)) if (!/^(_|message|trace_id|span_id|parent_span|order_id|user_id|ip$|amount|duration_ms|error\.stack)/.test(f)) n.set(`${f}\0${String(v)}`, (n.get(`${f}\0${String(v)}`) ?? 0) + 1)
    return n
  }
  const [a, b] = [tally(now), tally(before)]
  const differences: Difference[] = []
  for (const key of new Set([...a.keys(), ...b.keys()])) {
    const [field, value] = key.split('\0') as [string, string]
    const [count, baseline_count] = [a.get(key) ?? 0, b.get(key) ?? 0]
    const [share, baseline_share] = [count / (now.length || 1), baseline_count / (before.length || 1)]
    const score = Math.abs(share - baseline_share) * Math.log2(2 + Math.max(count, baseline_count))
    if (Math.max(count, baseline_count) < 5 || score < 0.12) continue
    const kind = !baseline_count ? 'new' : !count ? 'gone' : share > baseline_share ? 'more' : 'less'
    differences.push({ field, value, count, baseline_count, share, baseline_share, score, kind })
  }
  const known = new Set(before.map((e) => template(e.message ?? '')))
  const span = [Date.parse(now[0]?._time ?? '') || 0, Date.parse(now.at(-1)?._time ?? '') || 1] as const
  return {
    matched: now.length, baseline_matched: before.length,
    differences: differences.sort((x, y) => y.score - x.score).slice(0, limit),
    new_patterns: findPatterns(now.filter((e) => !known.has(template(e.message ?? ''))), span[0], span[1] + 1, 8),
  }
}

/** Answers everything Explore asks from an in-memory list of events, oldest first. */
export class MemorySource implements LogSource {
  constructor(
    readonly name: string,
    readonly events: LogEvent[],
    private readonly live = true,
  ) {
    if (live) stream((e) => this.push(e))
  }
  private listeners = new Set<(e: LogEvent) => void>()

  push(e: LogEvent): void {
    this.events.push(e)
    if (this.events.length > 60_000) this.events.splice(0, 10_000)
    this.listeners.forEach((l) => l(e))
  }

  private select(filter: string | undefined, start: number, end: number): LogEvent[] {
    const test = compileFilter(filter ?? '', { start, end })
    return this.events.filter((e) => {
      const t = Date.parse(e._time)
      return t >= start && t < end && test(e)
    })
  }

  datasets = async (): Promise<Dataset[]> => [
    {
      name: this.name, description: '', retention_days: 30, created_at: this.events[0]?._time ?? new Date().toISOString(),
      stats: { events: this.events.length, stored_bytes: this.events.length * 31, raw_bytes: this.events.length * 420, first_event: this.events[0]?._time ?? null, last_event: this.events.at(-1)?._time ?? null, pending_in_memory: this.live ? 40 : 0 },
    },
  ]
  fields = async () => describeFields(this.events)
  query: LogSource['query'] = async (q): Promise<QueryResult> => {
    const now = Date.now()
    if (source(q.query) !== this.name) throw new ApiError(404, 'dataset_not_found', `There is no dataset "${source(q.query)}".`, `Available: ${this.name}`)
    return run(q.query, this.events, { start: when(q.start, now, now - 36e5), end: when(q.end, now, now) }, q.limit)
  }
  patterns: LogSource['patterns'] = async (q) => {
    const now = Date.now()
    const [start, end] = [when(q.start, now, now - 36e5), when(q.end, now, now)]
    const hits = this.select(q.filter, start, end)
    return { patterns: findPatterns(hits, start, end, q.limit), matched: hits.length, sampled: false }
  }
  compare: LogSource['compare'] = async (q) => {
    const now = Date.now()
    const [start, end] = [when(q.start, now, now - 36e5), when(q.end, now, now)]
    const [bs, be] = [when(q.baseline_start, now, 2 * start - end), when(q.baseline_end, now, start)]
    return compareEvents(this.select(q.filter, start, end), this.select(q.filter, bs, be), q.limit)
  }
  surrounding: LogSource['surrounding'] = async (_d, id, before, after) => {
    const i = this.events.findIndex((e) => e._id === id)
    if (i < 0) throw new ApiError(404, 'event_not_found', 'This event is not stored any more.', 'It may be older than the retention of the dataset.')
    return this.events.slice(Math.max(0, i - before), i + after + 1)
  }
  trace: LogSource['trace'] = async (_d, id) => this.events.filter((e) => e.trace_id === id)
  tail: LogSource['tail'] = (_d, filter, onEvent, signal, onOpen) =>
    new Promise((done) => {
      const test = compileFilter(filter, { start: 0, end: Infinity })
      const listen = (e: LogEvent) => {
        if (test(e)) onEvent(e)
      }
      this.listeners.add(listen)
      onOpen?.()
      signal.addEventListener('abort', () => {
        this.listeners.delete(listen)
        done()
      })
    })
}

