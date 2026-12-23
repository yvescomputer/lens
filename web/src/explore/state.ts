import { useCallback, useMemo, useState } from 'react'
import { duration, type Range } from '../lib/time'
import { isAggregate } from '../lql/edit'
import { navigate, useSearch } from '../router'

export type Tab = 'logs' | 'patterns' | 'chart' | 'compare'

export interface ExploreState {
  /** Complete LQL, or '' before the first dataset is known. */
  q: string
  range: Range
  tab: Tab
  live: boolean
  /** Id of the open event. */
  event: string
  /** `trace:<id>` or `around:<id>`. */
  side: string
  viz: string
  /** How far back the comparison window lies: '' = just before, else like `1d`. */
  base: string
}

export const EMPTY: ExploreState = { q: '', range: { rel: '1h' }, tab: 'logs', live: false, event: '', side: '', viz: '', base: '' }
const TABS: Tab[] = ['logs', 'patterns', 'chart', 'compare']
/** What an address without a tab shows. The Logs tab would hide the result of a summarize. */
const usualTab = (q: string): Tab => (isAggregate(q) ? 'chart' : 'logs')

export function read(search: string): ExploreState {
  const p = new URLSearchParams(search)
  const [start, end, rel] = [p.get('start'), p.get('end'), p.get('range')]
  const fixed = start && end && Date.parse(start) < Date.parse(end)
  const tab = p.get('tab') as Tab
  const q = p.get('q') ?? ''
  return {
    q,
    range: fixed ? { start: new Date(start).toISOString(), end: new Date(end).toISOString() } : { rel: rel && duration(rel) > 0 ? rel : '1h' },
    tab: TABS.includes(tab) ? tab : usualTab(q),
    live: p.get('live') === '1',
    event: p.get('event') ?? '',
    side: p.get('side') ?? '',
    viz: p.get('viz') ?? '',
    base: p.get('base') ?? '',
  }
}

export function write(s: Partial<ExploreState>): string {
  const p = new URLSearchParams()
  if (s.q) p.set('q', s.q)
  if (s.range && 'rel' in s.range) {
    if (s.range.rel !== '1h') p.set('range', s.range.rel)
  } else if (s.range) {
    p.set('start', s.range.start)
    p.set('end', s.range.end)
  }
  if (s.tab && s.tab !== usualTab(s.q ?? '')) p.set('tab', s.tab)
  if (s.live) p.set('live', '1')
  for (const key of ['event', 'side', 'viz', 'base'] as const) if (s[key]) p.set(key, s[key])
  const text = p.toString()
  return text ? `?${text}` : ''
}

export const exploreLink = (s: Partial<ExploreState>) => `/app/explore${write(s)}`

export type SetState = (patch: Partial<ExploreState>, replace?: boolean) => void

/** State in the URL, or in memory for the demo on the landing page. */
export function useExploreState(memory?: string): [ExploreState, SetState] {
  const url = useSearch()
  const [local, setLocal] = useState(memory ?? '')
  const search = memory === undefined ? url : local
  const state = useMemo(() => read(search), [search])
  const set = useCallback<SetState>(
    (patch, replace) => {
      if (memory === undefined) navigate(location.pathname + write({ ...read(location.search), ...patch }), { replace, keepScroll: true })
      else setLocal((s) => write({ ...read(s), ...patch }))
    },
    [memory],
  )
  return [state, set]
}
