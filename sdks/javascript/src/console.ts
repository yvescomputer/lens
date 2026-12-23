import type { Level } from './client.js'
import { type Fields, isError } from './encode.js'
import { lens as defaultLens, type Lens } from './lens.js'
import { builtin } from './runtime.js'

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
      busy = true
      try {
        const { message, fields } = readArguments(args)
        lens.log(METHODS[method] as Level, message, fields)
      } finally {
        busy = false
      }
    }
    console[method] = wrapped
    undo.push(() => {
      if (console[method] === wrapped) console[method] = original
    })
  }
  return () => undo.forEach((f) => f())
}

/** Strings make the message, plain objects become fields, the first Error goes under `error`. */
export function readArguments(args: unknown[]): { message: string; fields: Fields | undefined } {
  let fields: Fields | undefined
  const words: string[] = []
  if (typeof args[0] === 'string' && /%[sdifjoOc]/.test(args[0]) && args.length > 1) {
    const format = builtin('node:util')?.format as ((...a: unknown[]) => string) | undefined
    if (format) return { message: format(...args).replace(ANSI, ''), fields: findError(args) }
  }
  for (const arg of args) {
    if (isError(arg) && !fields?.error) {
      fields = { ...fields, error: arg }
      if (!words.length) words.push(arg.message)
    } else if (isPlain(arg)) fields = { ...fields, ...arg }
    else words.push(typeof arg === 'object' && arg !== null ? json(arg) : String(arg))
  }
  return { message: words.join(' ').replace(ANSI, ''), fields }
}

function findError(args: unknown[]): Fields | undefined {
  const error = args.find(isError)
  return error && { error }
}

function isPlain(v: unknown): v is Fields {
  if (typeof v !== 'object' || v === null) return false
  const proto = Object.getPrototypeOf(v)
  return proto === Object.prototype || proto === null
}

function json(v: object): string {
  try {
    return JSON.stringify(v) ?? String(v)
  } catch {
    return Object.prototype.toString.call(v)
  }
}
