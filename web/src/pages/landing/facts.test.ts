import { expect, test } from 'vitest'
import { openStory } from '../../demo/story'
import { EVENT, EVENT_BYTES, openFacts } from './facts'
import { pack } from './field'

test('the opening counts the same logs as the transcript', async () => {
  const now = Date.parse('2026-05-04T12:00:00Z')
  const facts = openFacts(now)
  const { answer, steps } = await openStory(now, false)
  expect(answer.join(' ')).toContain(`${facts.failed} of ${facts.charges} charges`)
  expect(steps[0]!.found).toContain(`${facts.errors} errors in the last hour`)
  expect(answer[0]).toContain(`3 seconds at ${facts.deployed}`)
  expect(facts.errors).toBe(facts.failed * 3)
})

test('the event on the page has the size that the page says', () => {
  expect(JSON.parse(EVENT)).toHaveProperty('service', 'payments')
  expect(new TextEncoder().encode(EVENT)).toHaveLength(EVENT_BYTES)
})

test('lines become rows of printable ASCII', () => {
  const bytes = pack(['ab\u2192'], ['x'])
  expect([...bytes.slice(0, 4)]).toEqual([97, 98, 63, 32])
  expect(bytes[768 * 128]).toBe(120)
  expect(bytes.every((b) => b > 31 && b < 127)).toBe(true)
})
