export { addContext, configure, currentContext, Lens, lens, withContext } from './lens.js'
export type { Span, SpanOptions } from './lens.js'
export type { LensOptions, Level } from './client.js'
export type { Fields } from './encode.js'
export { formatTraceparent, newSpanId, newTraceId, parseTraceparent } from './trace.js'
export type { TraceContext } from './trace.js'
export { version } from './version.js'

import { Lens } from './lens.js'
import type { LensOptions } from './client.js'

export function createLens(options?: LensOptions): Lens {
  return new Lens(options)
}
