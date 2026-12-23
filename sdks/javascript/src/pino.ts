import { Writable } from 'node:stream'
import { Lens } from './lens.js'
import type { LensOptions } from './client.js'
import { toLevel } from './levels.js'

export interface LensStream extends Writable {
  flush(): Promise<void>
}

/** A pino destination. Use it as a transport target, `{ target: '@yvescomputer/lens/pino', options }`,
 * or in process with `pino({}, lensStream())`, which also works where worker threads do not. */
export function lensStream(options: LensOptions | Lens = {}): LensStream {
  const own = !(options instanceof Lens)
  const lens = own ? new Lens({ console: false, ...options }) : options
  let rest = ''
  const stream = new Writable({
    decodeStrings: false,
    write(chunk: string | Buffer, _encoding, done) {
      const lines = (rest + chunk.toString()).split('\n')
      rest = lines.pop()!
      for (const line of lines) record(lens, line)
      done()
    },
    final(done) {
      record(lens, rest)
      void (own ? lens.close() : lens.flush()).then(() => done())
    },
  })
  return Object.assign(stream, { flush: () => lens.flush() })
}

function record(lens: Lens, line: string): void {
  if (!line.trim()) return
  try {
    const { level, time, msg, message, err, ...fields } = JSON.parse(line)
    if (err !== undefined) fields.error = err
    // pino's unixTime writes seconds.
    const at = typeof time === 'string' ? Date.parse(time) : time < 1e11 ? time * 1000 : time
    lens.record({ level: toLevel(level), time: at, message: msg ?? message ?? '', fields })
  } catch {
    lens.record({ level: 'info', message: line })
  }
}

export default lensStream
