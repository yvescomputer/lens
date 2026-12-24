import { expect, test } from 'vitest'
import { openStory } from './story'

test('the transcript agrees with the logs next to it', async () => {
  const { source, steps, answer } = await openStory(Date.parse('2026-05-04T12:00:00Z'), false)
  const [overview, compare, versions, deploy, trace] = steps
  expect(overview!.found).toBe(`${source.events.filter((e) => e.level === 'error').length} errors in the last hour`)
  expect(compare!.rows).toContainEqual(expect.arrayContaining(['new', 'error.type', 'ProviderTimeout']))
  const eu = versions!.rows.find((r) => r[0] === '2.14.0' && r[1] === 'eu-west')!
  const us = versions!.rows.find((r) => r[0] === '2.14.0' && r[1] === 'us-east')!
  const real = source.events.filter((e) => e.service === 'payments' && e.level === 'error').length
  expect(Number(eu[3])).toBe(real)
  expect(Number(us[3])).toBe(0)
  expect(answer.join(' ')).toContain(`${real} of ${eu[2]} charges`)
  expect(deploy!.rows[0]![1]).toBe('deployed payments 2.14.0')
  expect(trace!.rows.length).toBeGreaterThan(2)
  expect(trace!.rows[0]![3]).toContain('POST /api/checkout 502')
  // The provider was slower than the new timeout before the release, or the story makes no sense.
  expect(Number(versions!.rows.find((r) => r[0] === '2.13.4' && r[1] === 'eu-west')![4])).toBeGreaterThan(3000)
  expect(Number(versions!.rows.find((r) => r[0] === '2.13.4' && r[1] === 'us-east')![4])).toBeLessThan(3000)
})

test('follow-up questions are answered from the same logs', async () => {
  const now = Date.parse('2026-05-04T12:00:00Z')
  const { source, more } = await openStory(now, false)
  const lost = source.events.filter((e) => e.service === 'checkout' && e.level === 'error')
  const eur = lost.reduce((sum, e) => sum + Number(e.attrs!.amount), 0)
  expect(more[0]!.answer).toEqual([`€${Math.round(eur).toLocaleString('en-US')} in ${lost.length} orders.`])
  const recent = source.events.filter((e) => e.service === 'payments' && e.level === 'error' && Date.parse(e._time) >= now - 3e5).length
  expect(recent).toBeGreaterThan(5)
  expect(more[1]!.answer[0]).toContain(`${recent} charges`)
  const at = /(\d\d):(\d\d)\.$/.exec(more[2]!.answer[0]!)!
  const before = (new Date(now).getHours() * 60 + new Date(now).getMinutes()) - (Number(at[1]) * 60 + Number(at[2]))
  expect(before).toBeGreaterThan(18)
  expect(before).toBeLessThan(24)
})
