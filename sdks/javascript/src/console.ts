import type { Level } from './client.js'
import { type Fields, isError } from './encode.js'
import { lens as defaultLens, type Lens } from './lens.js'
import { shared } from './runtime.js'

const METHODS = { trace: 'trace', debug: 'debug', log: 'info', info: 'info', warn: 'warn', error: 'error' } as const

// eslint-disable-next-line no-control-regex
const ANSI = /\u001b\[[0-9;]*m/g

export interface CaptureOptions {
  lens?: Lens
  /** Which console methods to record. Default: all. */
  methods?: (keyof typeof METHODS)[]
}

/** Records console.* calls as events and still prints them. Returns a function that undoes it. */
export function captureConsole(options: CaptureOptions = {}): () => void {
  const lens = options.lens ?? defaultLens
  const undo: (() => void)[] = []
  let busy = false
  for (const method of options.methods ?? (Object.keys(METHODS) as (keyof typeof METHODS)[])) {
    const original = console[method]
    const wrapped = function (this: unknown, ...args: unknown[]) {
      original.apply(console, args)
      if (busy) return
      busy = shared.captured = true
      try {
        const { message, fields } = readArguments(args)
        lens.log(METHODS[method] as Level, message, fields)
      } catch {
        // A getter in a logged object threw. The console has printed what it could.
      } finally {
        busy = shared.captured = false
      }
    }
    console[method] = wrapped
    undo.push(() => {
      if (console[method] === wrapped) console[method] = original
    })
  }
  return () => undo.forEach((f) => f())
}

/** Text and numbers make the message, a plain object becomes fields, the first Error goes under `error`, and
 * everything else goes under `args`, where redaction can see its keys. */
export function readArguments(args: unknown[]): { message: string; fields: Fields | undefined } {
  let rest = args
  const words: string[] = []
  if (typeof args[0] === 'string' && args.length > 1 && /%[sdifjoOc%]/.test(args[0])) {
    let next = 1
    const objects: unknown[] = []
    words.push(
      args[0].replace(/%([sdifjoOc%])/g, (match, kind: string) => {
        if (kind === '%') return '%'
        if (next === args.length) return match
        const arg = args[next++]
        if (kind === 'c') return ''
        if (typeof arg !== 'object' || arg === null) return String(arg)
        objects.push(arg)
        return isError(arg) ? arg.message : '[object]'
      }),
    )
    rest = [...objects, ...args.slice(next)]
  }
  let fields: Fields = {}
  const others: unknown[] = []
  let error: Error | undefined
  for (const arg of rest) {
    if (isError(arg) && !error) error = arg
    else if (isPlain(arg)) fields = { ...fields, ...arg }
    else if (typeof arg === 'object' && arg !== null) others.push(arg)
    else words.push(String(arg))
  }
  if (error) {
    fields.error = error
    // Next.js prints a symbol and the error.
    if (!/[\p{L}\p{N}]/u.test(words.join(''))) words.push(error.message)
  }
  if (others.length) fields.args = others
  return { message: words.join(' ').replace(ANSI, ''), fields: Object.keys(fields).length ? fields : undefined }
}

function isPlain(v: unknown): v is Fields {
  if (typeof v !== 'object' || v === null) return false
  const proto = Object.getPrototypeOf(v)
  return proto === Object.prototype || proto === null
}
