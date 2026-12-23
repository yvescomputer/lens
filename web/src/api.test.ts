import { describe, expect, it, vi } from 'vitest'
import { ApiError, Client, toEvents, type QueryResult } from './api'
import { sseParser } from './lib/sse'

function fake(status: number, body: unknown, headers: Record<string, string> = {}) {
  const calls: { url: string; init: RequestInit }[] = []
  const f = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
    calls.push({ url: String(url), init: init! })
    return new Response(status === 204 ? null : typeof body === 'string' ? body : JSON.stringify(body), { status, headers })
  })
  return { client: new Client(f as typeof fetch), calls }
}

describe('Client', () => {
  it('sends JSON, the org header and escaped paths', async () => {
    const { client, calls } = fake(200, { items: [{ name: 'a' }] })
    client.org = 'org_1'
    expect(await client.fields('we/b')).toEqual([{ name: 'a' }])
    expect(calls[0]!.url).toBe('/v1/datasets/we%2Fb/fields')
    expect(calls[0]!.init.headers).toMatchObject({ 'X-Lens-Org': 'org_1' })
    await client.deleteDataset('web')
    expect(calls[1]!.url).toBe('/v1/datasets/web?confirm=web')
    expect(calls[1]!.init.method).toBe('DELETE')
  })
  it('treats null lists as empty and 204 as nothing', async () => {
    expect(await fake(200, { items: null }).client.tokens()).toEqual([])
    expect(await fake(204, null).client.logout()).toBeUndefined()
    expect(await fake(202, '').client.forgot('a@example.com')).toBeUndefined()
  })
  it('turns error bodies into ApiError', async () => {
    const { client } = fake(400, { error: { code: 'syntax', message: 'Unknown operator', hint: 'Did you mean where?', position: 8 } }, { 'X-Request-Id': 'r1' })
    const e = await client.query({ query: 'web | whre' }).catch((x: unknown) => x)
    expect(e).toBeInstanceOf(ApiError)
    expect(e).toMatchObject({ status: 400, code: 'syntax', message: 'Unknown operator', hint: 'Did you mean where?', position: 8, requestId: 'r1' })
  })
  it('survives bodies that are not JSON and reads Retry-After', async () => {
    const e = await fake(429, '<html>', { 'Retry-After': '7' }).client.usage().catch((x: unknown) => x)
    expect(e).toMatchObject({ status: 429, retryAfter: 7, hint: 'Try again in 7 s.' })
  })
  it('reports a lost session only for unauthorized', async () => {
    const out = vi.fn()
    const a = fake(401, { error: { code: 'unauthorized', message: 'Sign in' } }).client
    a.onSignedOut = out
    await a.usage().catch(() => {})
    expect(out).toHaveBeenCalledTimes(1)
    const b = fake(401, { error: { code: 'invalid_credentials', message: 'Wrong password' } }).client
    b.onSignedOut = out
    await b.login({ email: 'a@example.com', password: 'x' }).catch(() => {})
    expect(out).toHaveBeenCalledTimes(1)
  })
  it('explains network failures', async () => {
    const c = new Client(async () => {
      throw new TypeError('failed')
    })
    await expect(c.me()).rejects.toMatchObject({ code: 'network' })
  })
  it('reads a tail stream', async () => {
    const { client, calls } = fake(200, ': hi\n\nevent: log\ndata: {"_id":"1","_time":"2026-01-01T00:00:00Z"}\n\nevent: other\ndata: x\n\n')
    const got: string[] = []
    await client.tail('web', 'a == 1', (e) => got.push(e._id), new AbortController().signal)
    expect(got).toEqual(['1'])
    expect(calls[0]!.url).toBe('/v1/tail?dataset=web&filter=a%20%3D%3D%201')
  })
})

describe('sseParser', () => {
  it('joins data lines and survives any chunking', () => {
    const text = 'event: log\r\ndata: one\r\ndata: two\r\n\r\n: ping\n\ndata:three\n\n'
    for (let size = 1; size < text.length; size++) {
      const got: unknown[] = []
      const feed = sseParser((m) => got.push(m))
      for (let i = 0; i < text.length; i += size) feed(text.slice(i, i + size))
      expect(got).toEqual([{ event: 'log', data: 'one\ntwo' }, { event: 'message', data: 'three' }])
    }
  })
})

describe('toEvents', () => {
  const result = (columns: string[], rows: unknown[][]): QueryResult => ({
    dataset: 'web', start: '', end: '', truncated: false, columns: columns.map((name) => ({ name, type: 'string' })), rows,
    stats: { elapsed_ms: 0, rows_scanned: 0, bytes_scanned: 0, segments: 0 },
  })
  it('rebuilds events and folds computed columns into attrs', () => {
    const r = result(['_time', '_id', 'level', 'message', 'attrs', 'slow'], [['t', 'i', '', 'm', { a: 1 }, true], ['t', 'j', 'info', null, '{"b":2}', null]])
    expect(toEvents(r)).toEqual([
      { _id: 'i', _time: 't', message: 'm', attrs: { a: 1, slow: true } },
      { _id: 'j', _time: 't', level: 'info', attrs: { b: 2 } },
    ])
  })
  it('refuses reshaped rows', () => {
    expect(toEvents(result(['service', 'n'], [['a', 1]]))).toBeUndefined()
  })
})
