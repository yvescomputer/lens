import { describe, expect, it, vi } from 'vitest'
import { MemorySource } from '../demo/source'
import { alerts, bucketed, preview } from './preview'

const now = Date.UTC(2026, 0, 15, 12, 0, 30)
const at = (minutesAgo: number) => new Date(now - minutesAgo * 6e4).toISOString()

describe('bucketed', () => {
  it('groups simple queries by window', () => {
    expect(bucketed("['a'] | where x == 1", '5m')).toBe("['a'] | where x == 1\n| summarize value = count() by bin(_time, 5m)")
    expect(bucketed('a | summarize p = percentile(ms, 95)', '1h')).toBe('a | summarize p = percentile(ms, 95) by bin(_time, 1h)')
    expect(bucketed('a | where b == 2 | count', '1m')).toBe('a | where b == 2 | summarize value = count() by bin(_time, 1m)')
  })
  it('leaves the rest to sampling', () => {
    for (const q of ['a | summarize count() by service', 'a | summarize rate()', 'a | take 5', 'a | summarize n = count() by s | summarize max(n)']) expect(bucketed(q, '5m'), q).toBeUndefined()
  })
})

describe('preview', () => {
  const events = [3, 3, 3, 60, 61, 200].map((m, i) => ({ _id: String(i), _time: at(m), level: 'error', service: 's', message: 'x' })).sort((a, b) => (a._time < b._time ? -1 : 1))
  const source = new MemorySource('a', events, false)
  it('counts per window and leaves out the unfinished one', async () => {
    const p = await preview(source, 'a', '5m', new AbortController().signal, now)
    expect(p.sampled).toBe(false)
    expect(p.model.series[0]!.values.reduce<number>((a, b) => a + (b ?? 0), 0)).toBe(6)
    expect(Math.max(...(p.model.series[0]!.values as number[]))).toBe(3)
    expect(p.model.times.at(-1)! + 3e5).toBeLessThanOrEqual(now)
    expect(alerts(p.model, '>', 2)).toBe(1)
  })
  it('samples complex queries with a few calls at a time', async () => {
    let open = 0
    let most = 0
    const query = vi.fn(async (...a: Parameters<typeof source.query>) => {
      most = Math.max(most, ++open)
      await new Promise((r) => setTimeout(r))
      open--
      return source.query(...a)
    })
    const p = await preview({ query }, 'a | summarize n = count() by service | top 1 by n', '1h', new AbortController().signal, now)
    expect(p.sampled).toBe(true)
    expect(query).toHaveBeenCalledTimes(24)
    expect(most).toBeLessThanOrEqual(4)
  })
})
