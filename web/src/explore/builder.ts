// The chart form: a few choices that write one summarize step, and read it back.
import { eventsOf, stages } from '../lql/edit'

export interface ChartSpec {
  fn: string
  field: string
  by: string
  overTime: boolean
}

/** Label, aggregate, and whether it needs a field. */
export const MEASURES: { id: string; label: string; lql: (field: string) => string; needsField: boolean }[] = [
  { id: 'count', label: 'Number of events', lql: () => 'count()', needsField: false },
  { id: 'rate', label: 'Events per second', lql: () => 'rate()', needsField: false },
  { id: 'dcount', label: 'Different values of', lql: (f) => `dcount(${f})`, needsField: true },
  { id: 'avg', label: 'Average of', lql: (f) => `avg(${f})`, needsField: true },
  { id: 'p50', label: 'Median of', lql: (f) => `percentile(${f}, 50)`, needsField: true },
  { id: 'p95', label: '95th percentile of', lql: (f) => `percentile(${f}, 95)`, needsField: true },
  { id: 'p99', label: '99th percentile of', lql: (f) => `percentile(${f}, 99)`, needsField: true },
  { id: 'max', label: 'Largest', lql: (f) => `max(${f})`, needsField: true },
  { id: 'min', label: 'Smallest', lql: (f) => `min(${f})`, needsField: true },
  { id: 'sum', label: 'Sum of', lql: (f) => `sum(${f})`, needsField: true },
]

export const DEFAULT_CHART: ChartSpec = { fn: 'count', field: '', by: '', overTime: true }

export function chartQuery(q: string, spec: ChartSpec): string {
  const m = MEASURES.find((x) => x.id === spec.fn)!
  const groups = [spec.overTime ? 'bin_auto(_time)' : '', spec.by].filter(Boolean).join(', ')
  const stage = `summarize value = ${m.lql(spec.field)}${groups ? ` by ${groups}` : ''}`
  return `${eventsOf(q)}\n| ${stage}${spec.by && !spec.overTime ? '\n| sort by value desc' : ''}`
}

/** The form's choices when the query is exactly what the form writes. */
export function readChart(q: string): ChartSpec | undefined {
  const base = eventsOf(q)
  const at = stages(q).findIndex((s) => s.op === 'summarize')
  const st = stages(q)[at]
  if (!st) return
  const m = /^summarize value = (\w+)\(([^(),]*?)(?:, (\d+))?\)(?: by (.+))?$/.exec(q.slice(st.start, st.end))
  if (!m) return
  const [, name, field = '', p, groups = ''] = m
  const parts = groups.split(', ').filter(Boolean)
  const overTime = parts[0] === 'bin_auto(_time)'
  const spec = { fn: name === 'percentile' ? `p${p}` : name!, field, by: (overTime ? parts.slice(1) : parts).join(', '), overTime }
  if (!MEASURES.some((x) => x.id === spec.fn)) return
  return chartQuery(base, spec) === q ? spec : undefined
}

/** The changing parts of a pattern, like <num> or <*>. */
export const HOLE = /<[^<>\s]{1,16}>/g

/** A condition that finds the events of a pattern again. RE2 and JavaScript both understand it. */
export function patternRegex(template: string): string {
  const parts = template.split(HOLE).map((s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'))
  return `^${parts.join('.+')}$`
}
