import { byteLength, prefix } from './runtime.js'

export type Fields = Record<string, unknown>

const MAX_STRING = 65_536
const CUT_STRING = 65_000
const MAX_DEPTH = 10
const MAX_CAUSES = 5
export const MAX_EVENT = 1_000_000
/** Values per event. A string counts once more per 128 characters. Keeps one logged request or ORM object,
 * which can reach thousands of others, from blocking the event loop. */
const MAX_WORK = 50_000
const TOO_BIG = '[too big]'

const SECRET = /password|passwd|secret|token|authorization|cookie|api[-_]?key|private[-_]?key|credit[-_]?card/
const COUNTER = /tokens|token[-_]?(?:count|usage|limit|budget)/g
const NUMERIC = /^[0-9]+(?:\.[0-9]+)?$/
const RESERVED = new Set(['_id', '_time', 'level', 'message'])
const CORE = ['_id', '_time', 'level', 'message', 'service', 'env', 'trace_id', 'span_id']

type Verdict = 'keep' | 'counter' | 'redact'

/** Turns any value into plain JSON data with secrets removed. Never throws. */
export class Encoder {
  private readonly extra: Set<string>
  private readonly verdicts = new Map<string, Verdict>()
  private left = 0

  constructor(private readonly redact: false | readonly string[] = []) {
    this.extra = new Set((redact || []).map((k) => k.toLowerCase()))
  }

  /** The plain form of a field map, with the names of the event's own keys moved out of the way. */
  fields(source: unknown): Fields {
    const out: Fields = {}
    this.left = MAX_WORK
    try {
      const map = source instanceof Map ? this.record(source) : (source as Fields)
      this.entries(map, out, 2, [source], true)
    } catch {
      // A hostile Proxy can throw on key listing. The event still goes out.
    }
    return out
  }

  verdict(key: string): Verdict {
    if (this.redact === false) return 'keep'
    let v = this.verdicts.get(key)
    if (v === undefined) {
      v = this.judge(key.toLowerCase())
      if (this.verdicts.size >= 2000) this.verdicts.clear()
      if (key.length <= 100) this.verdicts.set(key, v)
    }
    return v
  }

  private judge(key: string): Verdict {
    if (this.extra.has(key)) return 'redact'
    if (!SECRET.test(key)) return 'keep'
    return SECRET.test(key.replace(COUNTER, '')) ? 'redact' : 'counter'
  }

  private entries(source: Fields, out: Fields, depth: number, open: unknown[], top = false): void {
    for (const key of Object.keys(source)) {
      if (this.left <= 0) {
        out[key] = TOO_BIG
        return
      }
      let value: unknown
      try {
        value = source[key]
      } catch {
        value = '[unserializable]'
      }
      if (value === undefined) continue
      out[top && RESERVED.has(key) ? `field_${key}` : key] = this.field(key, value, depth, open)
    }
  }

  /** No more entries than the event may still have, plus the one that is then marked. */
  private record(entries: Iterable<[string, unknown]>): Fields {
    const out: Fields = {}
    let room = this.left + 1
    for (const [key, value] of entries) {
      if (room-- <= 0) break
      out[key] = value
    }
    return out
  }

  private field(key: string, value: unknown, depth: number, open: unknown[]): unknown {
    const verdict = this.verdict(key)
    if (verdict === 'redact') return '[redacted]'
    if (verdict === 'counter' && ((typeof value === 'string' && !NUMERIC.test(value)) || Array.isArray(value))) return '[redacted]'
    return this.value(value, depth, open)
  }

  private list(values: Iterable<unknown>, depth: number, open: unknown[]): unknown[] {
    const out: unknown[] = []
    for (const v of values) {
      if (this.left <= 0) {
        out.push(TOO_BIG)
        break
      }
      out.push(this.value(v, depth, open))
    }
    return out
  }

  private value(value: unknown, depth: number, open: unknown[]): unknown {
    this.left--
    switch (typeof value) {
      case 'string':
        this.left -= value.length >> 7
        return text(value)
      case 'number':
        return Number.isFinite(value) ? value : String(value)
      case 'boolean':
        return value
      case 'bigint':
        return Number.isSafeInteger(Number(value)) ? Number(value) : value.toString()
      case 'undefined':
        return null
      case 'function':
        return `[function ${value.name || 'anonymous'}]`
      case 'symbol':
        return value.toString()
    }
    if (value === null) return null
    try {
      return this.object(value as object, depth, open)
    } catch {
      return '[unserializable]'
    }
  }

  private object(value: object, depth: number, open: unknown[]): unknown {
    if (value instanceof Date) return Number.isNaN(value.getTime()) ? 'Invalid Date' : value.toISOString()
    if (value instanceof RegExp || value instanceof URL || value instanceof URLSearchParams) return text(String(value))
    if (ArrayBuffer.isView(value) || value instanceof ArrayBuffer) return `[${value.byteLength} bytes]`
    if (value instanceof Promise) return '[promise]'
    if (open.includes(value)) return '[circular]'
    if (depth > MAX_DEPTH) return '[too deep]'
    open.push(value)
    try {
      if (isError(value)) return this.error(value, depth, open)
      if (Array.isArray(value)) return this.list(value, depth + 1, open)
      if (value instanceof Set) return this.list(value, depth + 1, open)
      let source = value as Fields
      if (value instanceof Map || (typeof Headers === 'function' && value instanceof Headers)) {
        source = this.record(value as Iterable<[string, unknown]>)
      } else if (typeof source.toJSON === 'function') {
        const json: unknown = source.toJSON()
        if (typeof json !== 'object' || json === null) return this.value(json, depth, open)
        if (Array.isArray(json)) return this.list(json, depth + 1, open)
        source = json as Fields
      }
      const out: Fields = {}
      this.entries(source, out, depth + 1, open)
      return out
    } finally {
      open.pop()
    }
  }

  private error(err: Error & { code?: unknown; digest?: unknown }, depth: number, open: unknown[], causes = 0): Fields {
    const out: Fields = { type: errorType(err), message: text(String(err.message)) }
    if (typeof err.stack === 'string' && err.stack) out.stack = text(err.stack)
    if (typeof err.code === 'string' || typeof err.code === 'number') out.code = err.code
    // Next.js shows users only this digest, so it is the way back from a report to the log.
    if (typeof err.digest === 'string') out.digest = text(err.digest)
    const cause = err.cause
    if (cause === undefined || cause === null) return out
    if (!isError(cause)) out.cause = this.value(cause, depth + 1, open)
    else if (open.includes(cause)) out.cause = '[circular]'
    else if (causes < MAX_CAUSES) {
      open.push(cause)
      out.cause = this.error(cause, depth + 1, open, causes + 1)
      open.pop()
    }
    return out
  }
}

export function isError(v: unknown): v is Error {
  return v instanceof Error || Object.prototype.toString.call(v) === '[object Error]'
}

function errorType(err: Error): string {
  if (err.name && err.name !== 'Error') return String(err.name)
  return err.constructor?.name || 'Error'
}

export function text(s: string): string {
  // A UTF-16 unit is at most 3 bytes, so short strings need no counting.
  if (s.length * 3 <= MAX_STRING) return s
  const bytes = byteLength(s)
  return bytes <= MAX_STRING ? s : `${prefix(s, CUT_STRING)}... [cut, ${bytes} bytes]`
}

/** JSON of an event, reduced to its core when it is too big for the server. */
export function serialise(event: Fields): { line: string; size: number } {
  const line = JSON.stringify(event)
  const size = byteLength(line)
  if (size <= MAX_EVENT) return { line, size }
  const small: Fields = {}
  for (const k of CORE) if (typeof event[k] === 'string') small[k] = event[k]
  small.lens_truncated = true
  small.lens_bytes = size
  const cut = JSON.stringify(small)
  return { line: cut, size: byteLength(cut) }
}

const DIGITS = '0123456789abcdefghjkmnpqrstvwxyz'

/** 26 characters: 48 bits of time, then 80 random bits. Sorts by time. */
export function newId(ms: number): string {
  ms = Math.floor(ms)
  let out = ''
  for (let i = 0; i < 10; i++) {
    out = DIGITS[ms % 32] + out
    ms = Math.floor(ms / 32)
  }
  for (let i = 0; i < 2; i++) {
    let r = Math.floor(Math.random() * 2 ** 40)
    for (let j = 0; j < 8; j++) {
      out += DIGITS[r % 32]
      r = Math.floor(r / 32)
    }
  }
  return out
}
