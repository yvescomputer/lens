// What the setup page says, worked out from what the agent reported and from what Lens itself has seen.
import type { Setup, SetupStep } from '../api'

export const LIFE = 2 * 36e5 // of the agent's token

export const stepsOf = (s: Pick<Setup, 'manage'>): SetupStep[] => ['look', 'install', 'event', ...(s.manage ? (['watch'] as const) : []), 'done']

/** The step the agent is at now, or undefined when it is done. */
export function working(s: Setup): SetupStep | undefined {
  const all = stepsOf(s)
  const last = Math.max(-1, ...s.steps.map((x) => all.indexOf(x.step)))
  return all[last + 1]
}

/** One short sentence that fits on the wall. `events` counts what has arrived since the agent came. */
export function headline(s: Setup | undefined, events: number, expired: boolean): string {
  if (!s) return expired ? 'This link expired.' : 'Hand it to your agent.'
  switch (working(s)) {
    case 'look': return `${s.agent} is in.`
    case 'install': return 'Adding logging.'
    case 'event': return events ? 'First log arrived.' : 'Waiting for a real event.'
    case 'watch': return 'Setting up monitoring.'
    case 'done': return 'Finishing up.'
  }
  return events ? `${s.app} is talking.` : `${s.app} is silent.`
}

/** The agent has not been heard for a while. It may be waiting for an answer in the terminal. */
export function quiet(s: Setup, now: number): number {
  if (!s.claimed_at || !working(s)) return 0
  const last = Math.max(Date.parse(s.claimed_at), ...s.steps.map((x) => Date.parse(x.time)))
  const minutes = Math.floor((now - last) / 6e4)
  return minutes >= 4 ? minutes : 0
}

/** Ids begin with the time they were made, so this finds what was made during the setup. */
export const madeAfter = (id: string, setup: string) => id.slice(id.indexOf('_') + 1) > setup.slice(setup.indexOf('_') + 1)
