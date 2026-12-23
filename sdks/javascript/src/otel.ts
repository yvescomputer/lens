import { lens as defaultLens, Lens } from './lens.js'
import type { Level, LensOptions } from './client.js'
import type { Fields } from './encode.js'

// The few members used here, so the package needs no OpenTelemetry types. They match SDK 1.x and 2.x.
type HrTime = [number, number]
interface Resource {
  attributes: Record<string, unknown>
}
interface SpanContext {
  traceId: string
  spanId: string
}
interface SpanLike {
  name: string
  kind: number
  spanContext(): SpanContext
  parentSpanContext?: SpanContext
  parentSpanId?: string
  startTime: HrTime
  duration: HrTime
  status: { code: number; message?: string }
  attributes: Record<string, unknown>
  links: { context: SpanContext }[]
  events: { name: string; time: HrTime; attributes?: Record<string, unknown> }[]
  resource: Resource
  instrumentationScope?: { name: string }
}
interface LogLike {
  hrTime: HrTime
  hrTimeObserved?: HrTime
  spanContext?: SpanContext
  severityText?: string
  severityNumber?: number
  body?: unknown
  eventName?: string
  attributes: Record<string, unknown>
  resource: Resource
  instrumentationScope?: { name: string }
}
type Done = (result: { code: number; error?: Error }) => void

const SPAN_KINDS = ['internal', 'server', 'client', 'producer', 'consumer']
const STATUSES = ['unset', 'ok', 'error']
const SEVERITIES: Level[] = ['trace', 'debug', 'info', 'warn', 'error', 'fatal']

const millis = ([s, ns]: HrTime) => s * 1000 + ns / 1e6

class Exporter {
  protected readonly lens: Lens
  private readonly own: boolean

  /** Without options it writes through the default logger. */
  constructor(options?: LensOptions | Lens) {
    this.own = options !== undefined && !(options instanceof Lens)
    this.lens = options instanceof Lens ? options : options ? new Lens(options) : defaultLens
  }

  forceFlush(): Promise<void> {
    return this.lens.flush()
  }

  shutdown(): Promise<void> {
    return this.own ? this.lens.close() : this.lens.flush()
  }
}

/** Sends OpenTelemetry spans to Lens, one event with `kind: "span"` each. Give it to a BatchSpanProcessor or @vercel/otel. */
export class LensSpanExporter extends Exporter {
  export(spans: SpanLike[], done: Done): void {
    for (const span of spans) {
      const ids = span.spanContext()
      const status = STATUSES[span.status.code] ?? 'unset'
      const fields: Fields = {
        ...span.attributes,
        ...inherited(span.resource, span.instrumentationScope),
        kind: 'span',
        name: span.name,
        span_kind: SPAN_KINDS[span.kind] ?? 'internal',
        duration_ms: millis(span.duration),
        status,
        trace_id: ids.traceId,
        span_id: ids.spanId,
      }
      const parent = span.parentSpanContext?.spanId ?? span.parentSpanId
      if (parent) fields.parent_span_id = parent
      if (span.status.message) fields.status_message = span.status.message
      if (span.events.length) {
        fields.events = span.events.map((e) => ({ name: e.name, time: new Date(millis(e.time)), attributes: e.attributes ?? {} }))
      }
      if (span.links.length) fields.links = span.links.map((l) => ({ trace_id: l.context.traceId, span_id: l.context.spanId }))
      this.lens.record({ time: millis(span.startTime), level: status === 'error' ? 'error' : 'info', message: span.name, fields })
    }
    done({ code: 0 })
  }
}

/** Sends OpenTelemetry log records to Lens. Give it to a BatchLogRecordProcessor. */
export class LensLogExporter extends Exporter {
  export(logs: LogLike[], done: Done): void {
    for (const log of logs) {
      const fields: Fields = { ...log.attributes, ...inherited(log.resource, log.instrumentationScope) }
      let message = log.body ?? log.eventName ?? ''
      if (typeof message === 'object') {
        fields.body = message
        message = (message as Fields).message ?? (message as Fields).msg ?? log.eventName ?? ''
      }
      if (log.eventName) fields.event_name = log.eventName
      if (log.spanContext) {
        fields.trace_id = log.spanContext.traceId
        fields.span_id = log.spanContext.spanId
      }
      const time = log.hrTime[0] || log.hrTime[1] ? log.hrTime : log.hrTimeObserved
      this.lens.record({ time: time && millis(time), level: severity(log), message, fields })
    }
    done({ code: 0 })
  }
}

function severity(log: LogLike): Level {
  const n = log.severityNumber
  if (n && n >= 1 && n <= 24) return SEVERITIES[Math.floor((n - 1) / 4)]!
  const name = log.severityText?.toLowerCase()
  return SEVERITIES.find((l) => name?.startsWith(l)) ?? 'info'
}

function inherited(resource: Resource, scope: { name: string } | undefined): Fields {
  const out: Fields = {}
  for (const [k, v] of Object.entries(resource.attributes)) {
    if (k === 'service.name' && typeof v === 'string') out.service = v
    else out[`resource.${k}`] = v
  }
  if (scope?.name) out['scope.name'] = scope.name
  return out
}
