import type { QueryResult } from '../api'
import { cell } from '../lib/format'

export interface Series {
  name: string
  /** One value per entry of `times`; null is a gap. */
  values: (number | null)[]
}

export interface TimeModel {
  times: number[]
  step: number
  start: number
  end: number
  series: Series[]
}

const NUMERIC = new Set(['long', 'real', 'int', 'double', 'decimal'])

export interface Shape {
  time: number
  groups: number[]
  values: number[]
}

/** Which columns are the time axis, the names and the numbers. */
export function shapeOf(r: QueryResult): Shape {
  const time = r.columns.findIndex((c) => c.type === 'datetime')
  const values = r.columns.flatMap((c, i) => (i !== time && NUMERIC.has(c.type) ? [i] : []))
  const groups = r.columns.flatMap((c, i) => (i !== time && !values.includes(i) && c.type !== 'dynamic' ? [i] : []))
  // `summarize count() by status`: a number that comes before the aggregate is a group.
  if (time < 0 && !groups.length && values.length > 1) groups.push(values.shift()!)
  return { time, groups, values }
}

const nameOf = (r: QueryResult, s: Shape, row: unknown[], value: number): string => {
  const group = s.groups.map((g) => cell(row[g]) || '(none)').join(' / ')
  const column = r.columns[value]!.name
  if (!group) return column
  return s.values.length > 1 ? `${group} ${column}` : group
}

const gcd = (a: number, b: number): number => (b ? gcd(b, a % b) : a)

// No events means zero of them, but it does not mean a smallest or a typical value of zero.
const isCount = (c: { name: string; type: string }) => c.type === 'long' && !/^(min|max|avg|median|percentile|p\d+)/i.test(c.name)

/** Rows as time series, with missing buckets of counts filled as zero. Without `known`, the step is read from the rows. */
export function timeModel(r: QueryResult, known?: number): TimeModel | undefined {
  const s = shapeOf(r)
  if (s.time < 0 || !s.values.length || !r.rows.length) return
  const seen = [...new Set(r.rows.map((row) => Date.parse(String(row[s.time]))))].filter((t) => !Number.isNaN(t)).sort((a, b) => a - b)
  if (!seen.length) return
  const start = Date.parse(r.start)
  const end = Date.parse(r.end)
  const step = known ?? (seen.length > 1 ? seen.slice(1).map((t, i) => t - seen[i]!).reduce(gcd) : Math.max(1000, (end - start) / 60))
  const regular = seen.every((t) => (t - seen[0]!) % step === 0) && (end - start) / step < 2000
  const times: number[] = []
  if (regular) for (let t = seen[0]! - Math.max(0, Math.floor((seen[0]! - start) / step + 1e-9)) * step; t < end; t += step) times.push(t)
  else times.push(...seen)
  const at = new Map(times.map((t, i) => [t, i]))
  const series = new Map<string, Series>()
  for (const row of r.rows) {
    const i = at.get(Date.parse(String(row[s.time])))
    if (i === undefined) continue
    for (const v of s.values) {
      const name = nameOf(r, s, row, v)
      let one = series.get(name)
      if (!one) series.set(name, (one = { name, values: times.map(() => (regular && isCount(r.columns[v]!) ? 0 : null)) }))
      const x = row[v]
      one.values[i] = x === null || x === undefined ? null : Number(x)
    }
  }
  return { times, step, start: Math.min(start, times[0]!), end: Math.max(end, times.at(-1)! + (regular ? step : 0)), series: [...series.values()] }
}

export interface Bar {
  name: string
  /** Null when there was nothing to measure, which is not zero. */
  value: number | null
}

export function barModel(r: QueryResult): Bar[] | undefined {
  const s = shapeOf(r)
  const v = s.values[0]
  if (s.time >= 0 || v === undefined || !s.groups.length) return
  return r.rows.map((row) => ({ name: nameOf(r, { ...s, values: [v] }, row, v), value: row[v] === null || row[v] === undefined ? null : Number(row[v]) }))
}

/** Same rule as monitors: first numeric cell of the last row, or the row count. */
export function statOf(r: QueryResult): number | null {
  const s = shapeOf(r)
  if (!s.values.length) return r.rows.length
  const row = r.rows.at(-1)
  const v = row?.[s.values[0] ?? -1]
  return v === null || v === undefined ? null : Number(v)
}

export function ticks(max: number, want = 3): number[] {
  if (max <= 0) return [0]
  const raw = max / want
  const mag = 10 ** Math.floor(Math.log10(raw))
  const step = [1, 2, 2.5, 5, 10].map((m) => m * mag).find((s) => s >= raw - 1e-12)!
  const out: number[] = []
  for (let i = 0; i * step <= max * 1.0001; i++) out.push(+(i * step).toPrecision(12))
  return out
}

const TIME_STEPS = [1, 2, 5, 10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 10800, 21600, 43200, 86400, 172800, 604800].map((s) => s * 1000)

/** Round local-time positions for the time axis. */
export function timeTicks(start: number, end: number, want: number): number[] {
  const step = TIME_STEPS.find((s) => (end - start) / s <= want) ?? 2592e6
  const shift = new Date(start).getTimezoneOffset() * 6e4
  const out: number[] = []
  for (let t = Math.ceil((start - shift) / step) * step + shift; t <= end; t += step) out.push(t)
  return out
}
