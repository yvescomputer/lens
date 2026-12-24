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
  /** What it found, in a few words. */
  found: string
  head: string[]
  rows: string[][]
  /** The same view in the web app. */
  show: Partial<ExploreState>
}

export interface Turn {
  ask: string
  steps: Step[]
  answer: string[]
}

export interface Story extends Turn {
  source: MemorySource
  /** Questions that a person can ask next. */
  more: Turn[]
}

export const DATASET = 'shop'
const HOUR = 36e5
const minute = (t: number) => Math.ceil(t / 6e4) * 6e4
const pct = (x: number) => `${Math.round(x * 100)}%`

export async function openStory(now = Date.now(), live = true): Promise<Story> {
  const events = sampleLogs(now, HOUR, 9000)
  const frozen = new MemorySource(DATASET, [...events], false)
  const [start, end, since] = [now - HOUR, now, now - INCIDENT_MS].map((t) => new Date(t).toISOString()) as [string, string, string]
  const hour = { start, end }
  const ask = async (query: string, from = start) => (await frozen.query({ query, start: from, end })).rows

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
  const [count, failed] = row('2.14.0', 'eu-west')
  const q = `['${DATASET}']`
  const lost = `${q}\n| where service == "checkout" and level == "error"\n| summarize orders = count(), eur = sum(amount)`
  const [orders, eur] = (await ask(lost))[0]!.map(Number) as [number, number]
  const failing = `${q}\n| where service == "payments" and level == "error"\n| count`
  const recent = Number((await ask(failing, new Date(now - 5 * 6e4).toISOString()))[0]![0])
  // The monitor looks every minute at the 5 minutes before.
  const times = events.filter((e) => e.service === 'payments' && e.level === 'error').map((e) => Date.parse(e._time))
  let alarm = minute(now - HOUR)
  while (alarm < now && times.filter((t) => t > alarm - 5 * 6e4 && t <= alarm).length <= 5) alarm += 6e4
  return {
    ask: 'Some customers cannot check out. Find out why.',
    source: new MemorySource(DATASET, events, live),
    steps: [
      {
        tool: 'overview', args: {}, found: `${errors} errors in the last hour`, head: ['service', 'message', 'count'],
        rows: (top ?? []).map((p) => [p.services?.[0] ?? '', p.template, String(p.count)]),
        show: { q: `${q}\n| where level == "error"`, range: { rel: '1h' }, tab: 'patterns' },
      },
      {
        tool: 'compare_periods', args: { dataset: DATASET, start: `now-${INCIDENT_MS / 6e4}m` }, found: 'New: ProviderTimeout, payments 2.14.0', head: ['kind', 'field', 'value', 'share', 'before'],
        rows: told.slice(0, 5).map((d) => [d.kind, d.field, d.value, pct(d.share), pct(d.baseline_share)]),
        show: { q, range: { start: since, end }, tab: 'compare' },
      },
      {
        tool: 'query', args: { query: `${q}\n${byVersion}`, start: 'now-1h' }, found: `${failed} of ${count} charges failed in eu-west`, head: ['version', 'region', 'charges', 'failed', 'p95_ms'],
        rows: charges.map((r) => r.map((v) => (typeof v === 'number' ? String(Math.round(v)) : String(v)))),
        show: { q: `${q}\n${byVersion}`, range: { rel: '1h' }, tab: 'chart', viz: 'table' },
      },
      {
        tool: 'query', args: { query: `${q}\n| where message has "deployed"\n| project _time, message, change`, start: 'now-1h' }, found: `Deployed at ${clock(deploy._time)}`, head: ['_time', 'message', 'change'],
        rows: [[clock(deploy._time), deploy.message!, String(deploy.attrs?.change)]],
        show: { q: `${q}\n| where message has "deployed"`, range: { rel: '1h' }, event: deploy._id },
      },
      {
        tool: 'get_trace', args: { dataset: DATASET, trace_id: failure.trace_id! }, found: 'The customer got a 502', head: ['offset', 'level', 'service', 'message'],
        rows: trace.map((e) => [`+${Date.parse(e._time) - Date.parse(trace[0]!._time)} ms`, e.level ?? '', e.service ?? '', e.message ?? '']),
        show: { q, range: around(failure), event: failure._id, side: `trace:${failure.trace_id}` },
      },
    ],
    answer: [
      `Payments 2.14.0 is the cause. It cut the card timeout from 10 to 3 seconds at ${clock(deploy._time)}.`,
      `In eu-west, ${failed} of ${count} charges have failed since.`,
      'Roll back to 2.13.4, and check the cut-off orders before you retry them.',
    ],
    more: [
      {
        ask: 'What did it cost us?',
        steps: [{
          tool: 'query', args: { query: lost, start: 'now-1h' }, found: `${orders} orders`, head: ['orders', 'eur'], rows: [[String(orders), eur.toFixed(2)]],
          show: { q: lost, range: { rel: '1h' }, tab: 'chart', viz: 'table' },
        }],
        answer: [`€${Math.round(eur).toLocaleString('en-US')} in ${orders} orders.`],
      },
      {
        ask: 'Is it still happening?',
        steps: [{
          tool: 'query', args: { query: failing, start: 'now-5m' }, found: `${recent} failed in 5 minutes`, head: ['count'], rows: [[String(recent)]],
          show: { q: `${q}\n| where service == "payments" and level == "error"`, range: { start: new Date(now - 5 * 6e4).toISOString(), end } },
        }],
        answer: [recent ? `Yes. ${recent} charges failed in the last 5 minutes.` : 'No. Nothing failed in the last 5 minutes.'],
      },
      {
        ask: 'Tell me sooner next time.',
        steps: [{
          tool: 'create_monitor', args: { name: 'Failed charges', query: failing, threshold: '5', window: '5m', emails: 'me' }, found: 'Mails you above 5 in 5 minutes', head: ['name', 'every', 'value now'], rows: [['Failed charges', '1m', String(recent)]],
          show: { q: `${q}\n| where service == "payments" and level == "error"\n| summarize count() by bin(_time, 1m)`, range: { rel: '1h' }, tab: 'chart' },
        }],
        answer: [`Done. Today it would have mailed you at ${clock(new Date(alarm).toISOString()).slice(0, 5)}.`],
      },
    ],
  }
}

const around = (e: LogEvent) => ({ start: new Date(Date.parse(e._time) - 6e4).toISOString(), end: new Date(Date.parse(e._time) + 6e4).toISOString() })
