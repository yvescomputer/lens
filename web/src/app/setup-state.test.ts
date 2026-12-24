import { expect, it } from 'vitest'
import type { Setup, SetupStep } from '../api'
import { headline, madeAfter, quiet, working } from './setup-state'

const at = '2026-12-23T12:00:00Z'
const run = (steps: SetupStep[], manage = true): Setup => ({
  id: 'set_01b', manage, created_at: at, expires_at: at, claimed_at: at, agent: 'Codex', app: 'shop', same_network: true, questions: [],
  steps: steps.map((step) => ({ step, note: '', time: at })),
})

it('knows which step the agent is at', () => {
  expect(working(run([]))).toBe('look')
  expect(working(run(['look', 'install', 'install']))).toBe('event')
  expect(working(run(['look', 'install', 'event'], false))).toBe('done')
  // An agent that forgets a report is not behind.
  expect(working(run(['look', 'event']))).toBe('watch')
  expect(working(run(['done']))).toBeUndefined()
})

it('never says that an app talks before Lens has heard it', () => {
  expect(headline(run(['look', 'install']), 0, false)).toBe('Waiting for a real event.')
  expect(headline(run(['look', 'install']), 3, false)).toBe('First log arrived.')
  expect(headline(run(['done']), 0, false)).toBe('shop is silent.')
  expect(headline(run(['done']), 3, false)).toBe('shop is talking.')
  expect(headline(undefined, 0, true)).toBe('This link expired.')
})

it('notices when an agent waits for an answer', () => {
  const now = Date.parse(at)
  expect(quiet(run(['look']), now + 3 * 6e4)).toBe(0)
  expect(quiet(run(['look']), now + 5 * 6e4)).toBe(5)
  expect(quiet(run(['done']), now + 9 * 6e4)).toBe(0)
})

it('finds what was made since', () => {
  expect(madeAfter('mon_01c', 'set_01b')).toBe(true)
  expect(madeAfter('dash_01a', 'set_01b')).toBe(false)
})
