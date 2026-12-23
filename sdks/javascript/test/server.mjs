// A fake ingest server that plays scripted answers and records every request.
import { createServer } from 'node:http'
import { gunzipSync } from 'node:zlib'

export async function fakeServer(script = [{ status: 200 }]) {
  const requests = []
  const server = createServer((req, res) => {
    const at = performance.now()
    const chunks = []
    req.on('data', (c) => chunks.push(c))
    req.on('end', () => {
      const answer = script[Math.min(requests.length, script.length - 1)]
      const raw = Buffer.concat(chunks)
      const text = (req.headers['content-encoding'] === 'gzip' ? gunzipSync(raw) : raw).toString('utf8')
      const events = text.split('\n').filter(Boolean).map((l) => JSON.parse(l))
      requests.push({ at, method: req.method, path: req.url, headers: req.headers, bytes: Buffer.byteLength(text), events, status: answer.status })
      if (answer.hang) return
      if (answer.reset) return req.socket.destroy()
      res.writeHead(answer.status, { 'Content-Type': 'application/json', ...answer.headers })
      res.end(answer.status === 200 ? JSON.stringify({ ingested: events.length, failed: 0, failures: [] }) : (answer.body ?? '{"error":{"code":"x","message":"no"}}'))
    })
    req.on('error', () => {})
  })
  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    requests,
    delivered: () => requests.filter((r) => r.status === 200).flatMap((r) => r.events),
    stop: () => {
      server.closeAllConnections?.()
      return new Promise((r) => server.close(r))
    },
  }
}

/** Collects the SDK's own warnings instead of printing them. */
export function watchWarnings() {
  const lines = []
  const original = process.stderr.write
  process.stderr.write = function (chunk, ...rest) {
    if (String(chunk).startsWith('lens:')) {
      lines.push(String(chunk))
      return true
    }
    return original.call(this, chunk, ...rest)
  }
  return { lines, stop: () => (process.stderr.write = original) }
}

export const until = async (check, ms = 2000) => {
  const end = performance.now() + ms
  while (!check()) {
    if (performance.now() > end) throw new Error(`not true after ${ms} ms: ${check}`)
    await new Promise((r) => setTimeout(r, 5))
  }
}
