import { randomHex } from './runtime.js'

export interface TraceContext {
  traceId: string
  spanId: string
  sampled: boolean
}

/** Reads a W3C traceparent header. Returns undefined when it is missing or malformed. */
export function parseTraceparent(header: string | null | undefined): TraceContext | undefined {
  const m = /^([0-9a-f]{2})-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})(-.*)?$/.exec(header?.trim() ?? '')
  if (!m) return undefined
  const [, version, traceId, spanId, flags, rest] = m as unknown as [string, string, string, string, string, string | undefined]
  if (version === 'ff' || (version === '00' && rest !== undefined) || /^0+$/.test(traceId) || /^0+$/.test(spanId)) return undefined
  return { traceId, spanId, sampled: (parseInt(flags, 16) & 1) === 1 }
}

export function formatTraceparent(ctx: { traceId: string; spanId: string; sampled?: boolean }): string {
  return `00-${ctx.traceId}-${ctx.spanId}-${ctx.sampled === false ? '00' : '01'}`
}

export const newTraceId = (): string => randomHex(16)
export const newSpanId = (): string => randomHex(8)
