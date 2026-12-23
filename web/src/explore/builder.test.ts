import { expect, it } from 'vitest'
import { chartQuery, DEFAULT_CHART, MEASURES, patternRegex, readChart } from './builder'

const q = "['web']\n| where level == \"error\""

it('writes a query and reads the same choices back', () => {
  for (const m of MEASURES) {
    for (const by of ['', 'service', "http['x-y']"]) {
      for (const overTime of [true, false]) {
        const spec = { fn: m.id, field: m.needsField ? 'duration_ms' : '', by, overTime }
        expect(readChart(chartQuery(q, spec)), JSON.stringify(spec)).toEqual(spec)
      }
    }
  }
})
it('replaces an earlier chart and keeps the filters', () => {
  const p95 = chartQuery(q, { fn: 'p95', field: 'duration_ms', by: 'service', overTime: true })
  expect(p95).toBe(`${q}\n| summarize value = percentile(duration_ms, 95) by bin_auto(_time), service`)
  expect(chartQuery(p95, DEFAULT_CHART)).toBe(`${q}\n| summarize value = count() by bin_auto(_time)`)
})
it('leaves hand-written queries alone', () => {
  expect(readChart(`${q}\n| summarize n = count() by service`)).toBeUndefined()
  expect(readChart(`${chartQuery(q, DEFAULT_CHART)}\n| take 5`)).toBeUndefined()
  expect(readChart(q)).toBeUndefined()
})
it('turns a pattern into a regex that finds its events', () => {
  const re = new RegExp(patternRegex('charge failed (<*>) for ord_<hex>: 3.5 ms'))
  expect(re.test('charge failed (x y) for ord_1a: 3.5 ms')).toBe(true)
  expect(re.test('charge failed (x y) for ord_1a: 3x5 ms')).toBe(false)
})
