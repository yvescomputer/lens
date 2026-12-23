import { expect, test } from 'vitest'
import { openStory } from './story'

test('the transcript agrees with the logs next to it', async () => {
  const { source, steps, answer } = await openStory(Date.parse('2026-05-04T12:00:00Z'), false)
  const [overview, compare, versions, deploy, trace] = steps
  expect(overview!.note).toContain(`${source.events.length} events`)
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
