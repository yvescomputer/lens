// The investigation shown on the landing page. Every number in it is computed from the
// sample logs in the live view next to it, with the calls an agent would make over MCP.
import { INCIDENT_MS, sampleLogs } from './data'
import { MemorySource } from './source'
import type { ExploreState } from '../explore/state'
import { clock } from '../lib/time'
import type { LogEvent } from '../api'

export interface Step {
  tool: string
  args: Record<string, string>
  note?: string
  head: string[]
  rows: string[][]
  /** The same view in the web app. */
  show: Partial<ExploreState>
}

export interface Story {
  source: MemorySource
  steps: Step[]
  answer: string[]
}

export const DATASET = 'shop'
const HOUR = 36e5
const pct = (x: number) => `${Math.round(x * 100)}%`
const ms = (n: number) => `${Math.round(n).toLocaleString('en-US')} ms`

export async function openStory(now = Date.now(), live = true): Promise<Story> {
  const events = sampleLogs(now, HOUR, 9000)
  const frozen = new MemorySource(DATASET, [...events], false)
  const [start, end, since] = [now - HOUR, now, now - INCIDENT_MS].map((t) => new Date(t).toISOString()) as [string, string, string]
  const hour = { start, end }
  const ask = async (query: string) => (await frozen.query({ query, ...hour })).rows

  const errors = events.filter((e) => e.level === 'error').length
  const top = (await frozen.patterns({ dataset: DATASET, filter: 'level == "error"', limit: 3, ...hour })).patterns
  const compare = await frozen.compare({ dataset: DATASET, start: since, end, limit: 40 })
  const told = (compare.differences ?? []).filter((d) => ['error.type', 'version', 'http.status', 'level'].includes(d.field) && d.kind !== 'less' && d.kind !== 'gone')
  const byVersion = '| where service == "payments" and isnotnull(duration_ms)\n| summarize charges = count(), failed = countif(level == "error"),\n    p95_ms = percentile(duration_ms, 95) by version, region\n| sort by version asc, region asc'
  const charges = await ask(`['${DATASET}']\n${byVersion}`)
  const deploy = events.find((e) => e.message?.startsWith('deployed'))!
  const failure = events.findLast((e) => e.service === 'payments' && e.level === 'error')!
  const trace = await frozen.trace(DATASET, failure.trace_id!)

  const row = (version: string, region: string) => charges.find((r) => r[0] === version && r[1] === region)!.slice(2).map(Number) as [number, number, number]
  const [, , before95] = row('2.13.4', 'eu-west')
  const [count, failed] = row('2.14.0', 'eu-west')
  const [, , us95] = row('2.13.4', 'us-east')
  const q = `['${DATASET}']`
  return {
    source: new MemorySource(DATASET, events, live),
    steps: [
      {
        tool: 'overview', args: {}, note: `${DATASET}: ${events.length} events, ${errors} errors in the last hour. Most frequent errors:`, head: ['service', 'message', 'count'],
        rows: (top ?? []).map((p) => [p.services?.[0] ?? '', p.template, String(p.count)]),
        show: { q: `${q}\n| where level == "error"`, range: { rel: '1h' }, tab: 'patterns' },
      },
      {
        tool: 'compare_periods', args: { dataset: DATASET, start: `now-${INCIDENT_MS / 6e4}m` }, head: ['kind', 'field', 'value', 'share', 'before'],
        rows: told.slice(0, 5).map((d) => [d.kind, d.field, d.value, pct(d.share), pct(d.baseline_share)]),
        show: { q, range: { start: since, end }, tab: 'compare' },
      },
      {
        tool: 'query', args: { query: `${q}\n${byVersion}`, start: 'now-1h' }, head: ['version', 'region', 'charges', 'failed', 'p95_ms'],
        rows: charges.map((r) => r.map((v) => (typeof v === 'number' ? String(Math.round(v)) : String(v)))),
        show: { q: `${q}\n${byVersion}`, range: { rel: '1h' }, tab: 'chart', viz: 'table' },
      },
      {
        tool: 'query', args: { query: `${q}\n| where message has "deployed"\n| project _time, message, change`, start: 'now-1h' }, head: ['_time', 'message', 'change'],
        rows: [[clock(deploy._time), deploy.message!, String(deploy.attrs?.change)]],
        show: { q: `${q}\n| where message has "deployed"`, range: { rel: '1h' }, event: deploy._id },
      },
      {
        tool: 'get_trace', args: { dataset: DATASET, trace_id: failure.trace_id! }, head: ['offset', 'level', 'service', 'message'],
        rows: trace.map((e) => [`+${Date.parse(e._time) - Date.parse(trace[0]!._time)} ms`, e.level ?? '', e.service ?? '', e.message ?? '']),
        show: { q, range: around(failure), event: failure._id, side: `trace:${failure.trace_id}` },
      },
    ],
    answer: [
      `Payments 2.14.0 is the cause. It went out at ${clock(deploy._time)} and lowered the timeout for the card provider from 10,000 to 3,000 ms.`,
      `In eu-west the provider often needs longer: 95 of 100 charges finished within ${ms(before95)} before the release. Since then ${failed} of ${count} charges there were cut off, and the customer got a 502. In us-east the provider answers within ${ms(us95)}, so nobody there noticed.`,
      'Set the timeout back to 10,000 ms, or roll back to 2.13.4. Some cut-off charges may have gone through at the provider, so check those orders before you retry them.',
    ],
  }
}

const around = (e: LogEvent) => ({ start: new Date(Date.parse(e._time) - 6e4).toISOString(), end: new Date(Date.parse(e._time) + 6e4).toISOString() })
