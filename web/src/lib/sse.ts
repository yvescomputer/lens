export interface SseMessage {
  event: string
  data: string
}

/** Incremental text/event-stream parser. fetch is used instead of EventSource because tail needs a request header. */
export function sseParser(onMessage: (m: SseMessage) => void): (chunk: string) => void {
  let buffer = ''
  let event = ''
  let data: string[] = []
  return (chunk) => {
    buffer += chunk
    for (;;) {
      const m = /\r\n|\n|\r(?!$)/.exec(buffer)
      if (!m) return
      const line = buffer.slice(0, m.index)
      buffer = buffer.slice(m.index + m[0].length)
      if (line === '') {
        if (data.length) onMessage({ event: event || 'message', data: data.join('\n') })
        event = ''
        data = []
        continue
      }
      const colon = line.indexOf(':')
      if (colon === 0) continue
      const field = colon < 0 ? line : line.slice(0, colon)
      const value = colon < 0 ? '' : line.slice(colon + 1).replace(/^ /, '')
      if (field === 'event') event = value
      else if (field === 'data') data.push(value)
    }
  }
}
