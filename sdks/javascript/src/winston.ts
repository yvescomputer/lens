import { Writable } from 'node:stream'
import { Lens } from './lens.js'
import type { LensOptions } from './client.js'
import type { Fields } from './encode.js'
import { toLevel } from './levels.js'

type Info = Fields & { level: string; message: unknown }

const LEVEL = Symbol.for('level')
const SPLAT = Symbol.for('splat')

/** A winston transport: `createLogger({ transports: [new LensTransport({ service: 'api' })] })`. */
export class LensTransport extends Writable {
  readonly name = 'lens'
  private readonly lens: Lens
  private readonly own: boolean
  private parent: { level?: string; levels?: Record<string, number> } | undefined

  /** `level` is a winston level name: the least severe level to record. Default: the logger's own. */
  constructor(options: (Omit<LensOptions, 'level'> & { level?: string; lens?: Lens }) = {}) {
    super({ objectMode: true })
    const { level, lens, ...rest } = options
    this.level = level
    this.own = !lens
    this.lens = lens ?? new Lens({ console: false, ...rest })
    this.once('pipe', (logger) => (this.parent = logger as unknown as typeof this.parent))
  }

  level: string | undefined

  log(info: Info, done: () => void): void {
    try {
      const { level, message, timestamp, stack, ...fields } = info
      delete fields[LEVEL as unknown as string]
      const splat = (info as Record<symbol, unknown>)[SPLAT]
      const error = Array.isArray(splat) ? splat.find((v) => v instanceof Error) : undefined
      if (info instanceof Error) fields.error = info
      else if (error) fields.error = error
      else if (typeof stack === 'string') fields.error = { type: 'Error', message, stack }
      this.lens.log(toLevel((info as Record<symbol, unknown>)[LEVEL] ?? level), message, fields)
    } finally {
      done()
    }
  }

  override _write(info: Info, _encoding: BufferEncoding, done: () => void): void {
    const levels = this.parent?.levels
    const limit = this.level ?? this.parent?.level
    const name = String((info as Record<symbol, unknown>)[LEVEL] ?? info.level)
    if (levels && limit && levels[name]! > levels[limit]!) return done()
    this.log(info, done)
  }

  override _final(done: () => void): void {
    void (this.own ? this.lens.close() : this.lens.flush()).then(() => done())
  }

  flush(): Promise<void> {
    return this.lens.flush()
  }
}

export default LensTransport
