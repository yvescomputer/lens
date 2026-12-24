// What a monitor would have seen: its value for each window of the past day.
import type { CompareOp, LogSource } from '../api'
import { statOf, timeModel, type TimeModel } from '../charts/model'
import { duration, span } from '../lib/time'
import { append, stages } from '../lql/edit'

export const breached = (v: number | null, op: CompareOp, threshold: number): boolean =>
  v !== null && (op === '>' ? v > threshold : op === '>=' ? v >= threshold : op === '<' ? v < threshold : op === '<=' ? v <= threshold : v === threshold)

/** The same query with one row per window, when the query is simple enough for that. */
export function bucketed(q: string, window: string): string | undefined {
  const all = stages(q)
  const last = all.at(-1)!
  const before = all.slice(1, -1).map((s) => s.op)
  if (before.some((op) => !['where', 'filter', 'search', 'extend', 'parse'].includes(op))) return
  const by = `by bin(_time, ${window})`
  if (last.op === 'summarize') {
    // rate() depends on the length of the whole range, so it would come out wrong.
    if (last.tokens.some((t) => t.text === 'by' || t.text === 'rate')) return
    return `${q.slice(0, last.end)} ${by}`
  }
  if (last.op === 'count') return `${q.slice(0, last.start)}summarize value = count() ${by}`
  if (['source', 'where', 'filter', 'search', 'extend', 'parse'].includes(last.op)) return append(q, `summarize value = count() ${by}`)
}

/** A duration stays one after these, while the number of durations would not. */
const MILLIS = /\b(percentile|avg|min|max|median)\(\s*[\w.]*_ms\b/
export const measures = (query: string) => (MILLIS.test(query) && !/\bcount(if)?\(/.test(query) ? span : undefined)

export interface Preview {
  model: TimeModel
  /** True when only some windows were looked at. */
  sampled: boolean
  warnings?: string[]
}

const SAMPLES = 24

export async function preview(source: Pick<LogSource, 'query'>, q: string, window: string, signal: AbortSignal, now = Date.now()): Promise<Preview> {
  const size = duration(window)
  const length = Math.max(864e5, SAMPLES * size)
  const start = Math.ceil((now - length) / size) * size
  const text = bucketed(q, window)
  if (text) {
    const r = await source.query({ query: text, start: new Date(start).toISOString(), end: new Date(now).toISOString(), limit: 5000 }, signal)
    const model = timeModel(r, size)
    const last = model?.series[0]?.values
    // The newest window is not complete yet and would look like a drop.
    if (model && last && last.length > 1) {
      model.times.pop()
      model.series.forEach((s) => s.values.pop())
      model.end = model.times.at(-1)! + size
    }
    return { model: model ?? flat(start, now, size), sampled: false, warnings: r.warnings }
  }
  const step = length / SAMPLES
  const times = Array.from({ length: SAMPLES }, (_, i) => now - (SAMPLES - 1 - i) * step)
  const values: (number | null)[] = []
  let warnings: string[] | undefined
  for (let i = 0; i < times.length; i += 4) {
    values.push(...(await Promise.all(times.slice(i, i + 4).map((t) =>
      source.query({ query: q, start: new Date(t - size).toISOString(), end: new Date(t).toISOString() }, signal).then((r) => {
        warnings = r.warnings
        return statOf(r)
      })))))
  }
  return { model: { times, step, start: times[0]!, end: now, series: [{ name: 'value', values }] }, sampled: true, warnings }
}

function flat(start: number, end: number, step: number): TimeModel {
  const times: number[] = []
  for (let t = start; t < end - step; t += step) times.push(t)
  return { times, step, start, end, series: [{ name: 'value', values: times.map(() => 0) }] }
}

/** How often the alert would have started. */
export function alerts(m: TimeModel, op: CompareOp, threshold: number): number {
  const v = m.series[0]?.values ?? []
  return v.filter((x, i) => breached(x, op, threshold) && (i === 0 || !breached(v[i - 1]!, op, threshold))).length
}
