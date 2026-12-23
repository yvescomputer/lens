import { describe, expect, it } from 'vitest'
import { ApiError, toEvents } from '../api'
import { INCIDENT_MS, sampleLogs } from './data'
import { compileFilter, run } from './eval'
import { compareEvents, findPatterns } from './source'

const now = Date.UTC(2026, 0, 15, 12)
const logs = sampleLogs(now, 36e5, 4000)
const range = { start: now - 36e5, end: now }
const q = (text: string, limit?: number) => run(text, logs, range, limit)

describe('demo engine', () => {
  it('filters events and keeps them whole, newest first', () => {
    const r = q('shop | where level == "error" and service in ("payments", "web")')
    const events = toEvents(r)!
    expect(events.length).toBeGreaterThan(20)
    expect(events.every((e) => e.level === 'error')).toBe(true)
    expect(events[0]!._time >= events.at(-1)!._time).toBe(true)
  })
  it('summarizes by time and field and agrees with a plain count', () => {
    const r = q('shop | summarize n = count() by bin(_time, 5m), level')
    expect(r.columns.map((c) => [c.name, c.type])).toEqual([['_time', 'datetime'], ['level', 'string'], ['n', 'long']])
    expect(r.rows.reduce((a, row) => a + Number(row[2]), 0)).toBe(q('shop | count').rows[0]![0])
  })
  it('handles nested fields, numbers, sorting and limits', () => {
    const r = q('shop | where http.status >= 500 and service == "web" | summarize p95 = percentile(duration_ms, 95), n = count() by http.path | top 1 by n')
    expect(r.rows[0]).toEqual(['/api/checkout', expect.any(Number), expect.any(Number)])
    expect(q('shop | take 7').rows).toHaveLength(7)
    expect(q('shop', 10).truncated).toBe(true)
  })
  it('explains mistakes with a position', () => {
    const e = (() => {
      try {
        q('shop | whre level == "x"')
      } catch (x) {
        return x
      }
    })()
    expect(e).toBeInstanceOf(ApiError)
    expect(e).toMatchObject({ hint: 'Did you mean where?', position: 7 })
    expect(() => compileFilter('level == ', range)).toThrow('stops too early')
  })
  it('tells the incident story', () => {
    const cut = new Date(now - INCIDENT_MS).toISOString()
    const c = compareEvents(logs.filter((e) => e._time >= cut), logs.filter((e) => e._time < cut))
    expect(c.differences!.map((d) => `${d.field}=${d.value}`)).toContain('version=2.14.0')
    expect(c.new_patterns!.some((p) => p.template.includes('provider timed out'))).toBe(true)
    expect(findPatterns(logs, range.start, range.end)[0]!.histogram.reduce((a, b) => a + b, 0)).toBe(findPatterns(logs, range.start, range.end)[0]!.count)
  })
})
