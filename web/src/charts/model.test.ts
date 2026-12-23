import { expect, it } from 'vitest'
import type { QueryResult } from '../api'
import { barModel, statOf, ticks, timeModel } from './model'

const result = (columns: [string, string][], rows: unknown[][]): QueryResult => ({
  dataset: 'web', start: '2026-01-01T00:00:00Z', end: '2026-01-01T00:05:00Z', truncated: false,
  columns: columns.map(([name, type]) => ({ name, type })), rows, stats: { elapsed_ms: 0, rows_scanned: 0, bytes_scanned: 0, segments: 0 },
})
const t = (m: number) => `2026-01-01T00:0${m}:00Z`

it('fills missing count buckets with zero and leaves gaps in measures', () => {
  const m = timeModel(result([['_time', 'datetime'], ['service', 'string'], ['n', 'long'], ['ms', 'real']], [[t(1), 'a', 5, 1.5], [t(2), 'a', 2, 2.5], [t(4), 'b', 1, null]]))!
  expect(m.times).toHaveLength(5)
  expect(m.series.find((s) => s.name === 'a n')!.values).toEqual([0, 5, 2, 0, 0])
  expect(m.series.find((s) => s.name === 'a ms')!.values).toEqual([null, 1.5, 2.5, null, null])
})
it('uses the group as the series name when there is one number', () => {
  expect(timeModel(result([['_time', 'datetime'], ['level', 'string'], ['n', 'long']], [[t(0), 'info', 1], [t(1), null, 2]]))!.series.map((s) => s.name)).toEqual(['info', '(none)'])
})
it('treats a leading number as the group of a bar chart', () => {
  expect(barModel(result([['status', 'long'], ['n', 'long']], [[200, 9], [502, 1]]))).toEqual([{ name: '200', value: 9 }, { name: '502', value: 1 }])
})
it('keeps a group with nothing to measure apart from a zero', () => {
  expect(barModel(result([['service', 'string'], ['avg', 'real']], [['web', 0], ['auth', null]]))).toEqual([{ name: 'web', value: 0 }, { name: 'auth', value: null }])
})
it('reads a single number like monitors do', () => {
  expect(statOf(result([['n', 'long']], [[4], [7]]))).toBe(7)
  expect(statOf(result([['message', 'string']], [['a'], ['b']]))).toBe(2)
})
it('makes round ticks', () => {
  expect(ticks(87)).toEqual([0, 50])
  expect(ticks(100)).toEqual([0, 50, 100])
  expect(ticks(0.9)).toEqual([0, 0.5])
  expect(ticks(0)).toEqual([0])
})

it('keeps the first bucket when it begins before the range', () => {
  const r = result([['_time', 'datetime'], ['n', 'long']], [[t(0), 7], [t(1), 2]])
  const m = timeModel({ ...r, start: new Date(Date.parse(t(0)) + 20_000).toISOString() })!
  expect(m.series[0]!.values.slice(0, 2)).toEqual([7, 2])
})
