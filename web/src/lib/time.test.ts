import { expect, it } from 'vitest'
import { duration, parseRange, resolve, span, step, toRequest } from './time'

const now = new Date(2026, 0, 15, 12, 0, 0)
const local = (...a: [number, number, number, number, number]) => new Date(...a).toISOString()

it('reads relative ranges', () => {
  for (const [text, rel] of [['15m', '15m'], ['last 2 hours', '2h'], ['past day', '1d'], ['30 min', '30m'], ['3 weeks', '3w'], ['1.5h', '90m'], ['0.5 min', '30s']] as const) {
    expect(parseRange(text, now), text).toEqual({ rel })
  }
})
it('reads fixed ranges in local time', () => {
  expect(parseRange('10:00 to 11:30', now)).toEqual({ start: local(2026, 0, 15, 10, 0), end: local(2026, 0, 15, 11, 30) })
  expect(parseRange('yesterday', now)).toEqual({ start: local(2026, 0, 14, 0, 0), end: local(2026, 0, 15, 0, 0) })
  expect(parseRange('yesterday 23:00 to today 01:00', now)).toEqual({ start: local(2026, 0, 14, 23, 0), end: local(2026, 0, 15, 1, 0) })
  expect(parseRange('2026-01-02 10:00 - 11:00', now)).toEqual({ start: local(2026, 0, 2, 10, 0), end: local(2026, 0, 2, 11, 0) })
  expect(parseRange('2026-01-02', now)).toEqual({ start: local(2026, 0, 2, 0, 0), end: local(2026, 0, 3, 0, 0) })
  expect(parseRange('2026-01-02T10:00:00Z to 2026-01-02T11:00:00Z', now)).toEqual({ start: '2026-01-02T10:00:00.000Z', end: '2026-01-02T11:00:00.000Z' })
})
it('rejects nonsense and backwards ranges', () => {
  for (const text of ['', 'soon', '25:00 to 26:00', '11:00 to 10:00', '0m', 'm']) expect(parseRange(text, now), text).toBeUndefined()
})
it('keeps relative ranges relative in requests', () => {
  expect(toRequest({ rel: '7d' })).toEqual({ start: 'now-7d', end: 'now' })
  expect(resolve({ rel: '1h' }, 36e5 * 2)).toEqual({ start: 36e5, end: 36e5 * 2 })
})
it('picks round bucket steps', () => {
  expect(step(36e5)).toBe('1m')
  expect(step(864e5)).toBe('30m')
  expect(step(3e5)).toBe('5s')
  expect(duration('x')).toBeNaN()
})
it('says durations plainly', () => {
  expect([span(0.4), span(812), span(1234), span(9e4), span(72e5)]).toEqual(['0.40 ms', '812 ms', '1.2 s', '1.5 min', '2 h'])
})
