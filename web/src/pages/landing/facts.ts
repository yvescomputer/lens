import type { LogEvent } from '../../api'
import { INCIDENT_MS, sampleLogs } from '../../demo/data'
import { clock } from '../../lib/time'
import { lineOf, pack } from './field'

/** What the opening says about the sample logs, counted in the logs themselves. */
export interface Facts {
  text: Uint8Array<ArrayBuffer>
  /** Every sample log as a line in small letters, for counting. */
  lines: string[]
  /** What the agent looks at with each of its steps. */
  sights: string[]
  minutes: number
  failed: number
  errors: number
  charges: number
  deployed: string
  since: string
}

export function openFacts(now: number): Facts {
  const events = sampleLogs(now, 36e5, 9000)
  const wrong = events.filter((e) => e.level === 'error')
  const paid = (e: LogEvent) => e.service === 'payments' && e.attrs?.duration_ms !== undefined
  const deploy = events.find((e) => e.message?.startsWith('deployed'))!
  const order = String(wrong.findLast((e) => e.service === 'payments')!.attrs!.order_id)
  const lines = events.map(lineOf)
  return {
    text: pack(events.filter((e) => e.level !== 'error').map(lineOf), wrong.map(lineOf)),
    lines: lines.map((l) => l.toLowerCase()),
    sights: ['', 'timed out', '3000 ms', 'version=2.14.0', order],
    minutes: INCIDENT_MS / 6e4,
    failed: wrong.filter((e) => e.service === 'payments').length,
    errors: wrong.length,
    charges: events.filter((e) => paid(e) && e.attrs!.version === '2.14.0' && e.attrs!.region === 'eu-west').length,
    deployed: clock(deploy._time),
    since: clock(new Date(now - INCIDENT_MS).toISOString()),
  }
}

/** One event of 433 bytes, the average of the benchmark in docs/BENCHMARKS.md. */
export const EVENT_BYTES = 433
export const STORED_BYTES = 65
export const EVENT =
  '{"_time":"2026-12-23T14:08:31.482Z","level":"error","service":"payments","message":"charge failed for ord_5e1c90ab: provider timed out after 3000 ms",' +
  '"trace_id":"9f2c41d07be85a36c1e4f0a97d5b3821","span_id":"b71e05c9a4d2f368","duration_ms":3000,"region":"eu-west","version":"2.14.0","provider":"cardhub",' +
  '"timeout_ms":3000,"order_id":"ord_5e1c90ab","amount":129,"error":{"type":"ProviderTimeout","message":"no response after 3000 ms"}}'
