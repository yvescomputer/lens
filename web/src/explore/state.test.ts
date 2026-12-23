import { expect, it, vi } from 'vitest'

vi.stubGlobal('addEventListener', () => {})
const { EMPTY, read, write } = await import('./state')

it('round-trips every field through the URL', () => {
  const s = { ...EMPTY, q: "['web']\n| where a == \"b & c\"", range: { rel: '7d' }, tab: 'compare' as const, live: true, event: 'evt_1', side: 'trace:abc', viz: 'bar', base: '1d' }
  expect(read(write(s))).toEqual(s)
  const fixed = { ...EMPTY, range: { start: '2026-01-01T00:00:00.000Z', end: '2026-01-02T00:00:00.000Z' } }
  expect(read(write(fixed))).toEqual(fixed)
})
it('shows the result of a query that aggregates, unless the link names a tab', () => {
  const q = "['web'] | summarize count() by service"
  expect(read(write({ q })).tab).toBe('chart')
  expect(read(write({ q, tab: 'logs' })).tab).toBe('logs')
  expect(read(write({ q: "['web'] | where level == 'error'" })).tab).toBe('logs')
})
it('leaves defaults out and survives broken links', () => {
  expect(write(EMPTY)).toBe('')
  expect(read('?range=soon&tab=nope&start=x&end=y')).toEqual(EMPTY)
  expect(read('?start=2026-01-02T00:00:00Z&end=2026-01-01T00:00:00Z').range).toEqual({ rel: '1h' })
})
