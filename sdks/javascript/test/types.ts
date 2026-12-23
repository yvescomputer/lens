// Compiled by `npm run typecheck`, never run: the adapters must fit the types of the libraries they plug into.
import type { LogRecordExporter } from '@opentelemetry/sdk-logs'
import type { SpanExporter } from '@opentelemetry/sdk-trace'
import pino from 'pino'
import winston from 'winston'
import { LensLogExporter, LensSpanExporter } from '../src/otel.js'
import { lensStream } from '../src/pino.js'
import { LensTransport } from '../src/winston.js'
import { lens } from '../src/index.js'
import { withLens } from '../src/next.js'

export const spans: SpanExporter = new LensSpanExporter()
export const logs: LogRecordExporter = new LensLogExporter({ dataset: 'app' })
export const p = pino({}, lensStream())
export const w = winston.createLogger({ transports: [new LensTransport({ level: 'info' })] })
export const n: number = lens.span('sync', () => 1)
export const m: Promise<string> = lens.span('async', { a: 1 }, async (span) => span.traceId)
export const GET: (request: Request, ctx: { params: Promise<{ id: string }> }) => Promise<Response> = withLens(
  async (_request: Request, { params }: { params: Promise<{ id: string }> }) => Response.json(await params),
)
