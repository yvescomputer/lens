import { expect, test, vi } from 'vitest'
import type { Monitor, Pattern, QueryResult } from '../api'
import { monitorPrompt } from './ask'
import { sentence, servicesOf, totals, verdict } from './now'
import { measures } from './preview'

const result = (rows: unknown[][]): QueryResult =>
  ({ dataset: 'shop', start: '', end: '', columns: [{ name: 'service', type: 'string' }, { name: 'events', type: 'long' }, { name: 'errors', type: 'long' }, { name: 'p95', type: 'real' }], rows, truncated: false }) as unknown as QueryResult
const monitor = (m: Partial<Monitor>) => ({ id: 'mon_1', name: 'Checkout errors', enabled: true, state: 'ok', op: '>', threshold: 3, window: '5m', query: "['shop']\n| count", last_value: 11, ...m }) as Monitor
const t = (events: number, errors: number, eventsBefore: number, errorsBefore: number) => ({ events, errors, eventsBefore, errorsBefore })

test('services keep the one that stopped talking', () => {
  const list = servicesOf(result([['web', 90, 1, 12.5], ['auth', 100, 0, null]]), result([['web', 80, 0, 10], ['mail', 5, 0, null]]))
  expect(list.map((s) => s.name)).toEqual(['web', 'auth', 'mail'])
  expect(list[0]!.before).toEqual({ events: 80, errors: 0, p95: 10 })
  expect(list[2]).toMatchObject({ events: 0, before: { events: 5 } })
  expect(totals(list)).toEqual(t(190, 1, 85, 0))
})

test('the headline names the worst thing', () => {
  const fresh = [{ levels: ['error'] }] as Pattern[]
  expect(verdict(t(9, 9, 9, 0), [monitor({ state: 'firing' })], []).title).toBe('Alarm: Checkout errors.')
  expect(verdict(t(9, 0, 9, 0), [monitor({ state: 'firing' }), monitor({ state: 'firing' })], []).title).toBe('2 monitors are firing.')
  expect(verdict(t(9, 0, 9, 0), [monitor({ state: 'firing', enabled: false })], [])).toMatchObject({ title: 'All quiet.', bad: false })
  expect(verdict(t(0, 0, 9, 0), [], []).title).toBe('It went silent.')
  expect(verdict(t(0, 0, 0, 0), [], [])).toMatchObject({ title: 'No logs lately.', bad: false })
  expect(verdict(t(900, 9, 900, 2), [], []).title).toBe('More errors than usual.')
  expect(verdict(t(900, 3, 900, 2), [], fresh).title).toBe('A new error appeared.')
  // In the first hour of an app everything is new.
  expect(verdict(t(900, 9, 0, 0), [], fresh).title).toBe('Nothing unusual.')
  expect(verdict(t(900, 0, 900, 0), [monitor({ state: 'error' })], []).title).toBe('A check does not run.')
})

test('the line below it', () => {
  expect(sentence(t(1200, 1, 900, 0), 'hour')).toBe('1,200 events in the last hour, 1 of them an error. The hour before had no errors.')
  expect(sentence(t(5, 0, 0, 0), 'day')).toBe('5 events in the last day, none of them an error. There is no day before that to compare with.')
  expect(sentence(t(0, 0, 4, 0), 'hour')).toBe('Nothing arrived in the last hour. The hour before had 4 events.')
})

test('prompts and units', () => {
  vi.stubGlobal('location', { origin: 'https://lens.example.com' })
  const text = monitorPrompt(monitor({ state: 'firing', state_since: '2026-12-24T01:00:00Z' }))
  expect(text).toContain('The Lens monitor "Checkout errors" is firing since 2026-12-24T01:00:00Z. Find out why.')
  expect(text).toContain("['shop'] | count")
  expect(measures("['a'] | summarize p95 = percentile(duration_ms, 95) by service")?.(1500)).toBe('1.5 s')
  expect(measures("['a'] | summarize count() by service")).toBeUndefined()
  expect(measures("['a'] | summarize avg(http.took_ms), count()")).toBeUndefined()
})
