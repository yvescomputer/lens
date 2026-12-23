import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import type { ApiError, LogEvent, LogSource } from '../api'
import { ResultTable } from '../charts/ResultView'
import { Loupe } from '../brand'
import { count, plural } from '../lib/format'
import { useKeys, useLoad, useMedia } from '../lib/hooks'
import { span } from '../lib/time'
import { filterOf, isAggregate, setSource, source as datasetOf, sourceText } from '../lql/edit'
import { Dialog, Problem, Select, Tabs, Warnings } from '../ui'
import { ChartTab } from './ChartTab'
import { Compare } from './Compare'
import { Detail } from './Detail'
import { Facets } from './Facets'
import { Filters } from './Filters'
import { Histogram } from './Histogram'
import { LogList, type LogListHandle } from './LogList'
import { Patterns } from './Patterns'
import { QueryBar, type QueryBarHandle } from './QueryBar'
import { Side } from './Side'
import { useExploreState, type ExploreState, type Tab } from './state'
import { TimePicker } from './TimePicker'
import { MAX_ROWS, useLogs } from './useLogs'
import { QueryEdit } from './value'
import './explore.css'

interface Props {
  source: LogSource
  /** Start state for the demo, which keeps its state out of the address bar. */
  memory?: string
  /** Extra buttons, for things only a signed-in account can do. */
  tools?: (state: ExploreState) => ReactNode
  /** Shown instead of the page while the account has no dataset. */
  empty?: ReactNode
  preferred?: string
  onDataset?: (name: string) => void
}

const TABS: [Tab, string][] = [['logs', 'Logs'], ['patterns', 'Patterns'], ['chart', 'Chart'], ['compare', 'Compare']]

export function Explore({ source, memory, tools, empty, preferred, onDataset }: Props) {
  const [state, set] = useExploreState(memory)
  const [turn, setTurn] = useState(0)
  const [total, setTotal] = useState<number>()
  const [cursor, setCursor] = useState('')
  const [atTop, setAtTop] = useState(true)
  const [paused, setPaused] = useState(false)
  const [facets, setFacets] = useState(false)
  const root = useRef<HTMLDivElement>(null)
  const bar = useRef<QueryBarHandle>(null)
  const list = useRef<LogListHandle>(null)
  const phone = useMedia('(max-width: 760px)')
  const wide = useMedia('(min-width: 1080px)')
  const demo = memory !== undefined

  const datasets = useLoad('datasets', (s) => source.datasets(s))
  const names = useMemo(() => datasets.data?.map((d) => d.name) ?? [], [datasets.data])
  const { q, range, tab, live } = state
  const dataset = datasetOf(q)

  // An address without a query opens the dataset used last, or the busiest one.
  useEffect(() => {
    if (q || !names.length) return
    const first = names.includes(preferred ?? '') ? preferred! : [...datasets.data!].sort((a, b) => (b.stats?.events ?? 0) - (a.stats?.events ?? 0))[0]!.name
    set({ q: sourceText(first) }, true)
  }, [q, names, datasets.data, preferred, set])
  useEffect(() => {
    if (dataset && names.includes(dataset)) onDataset?.(dataset)
  }, [dataset, names, onDataset])

  const fields = useLoad(dataset ? `${dataset} ${turn}` : null, (s) => source.fields(dataset, s))
  const fieldList = fields.data ?? NO_FIELDS

  // Other tabs keep the last log page instead of loading one nobody sees.
  const frozen = useRef({ q: '', range, turn })
  if (tab === 'logs') frozen.current = { q, range, turn }
  const f = frozen.current
  const logs = useLogs(source, f.q, f.range, live && tab === 'logs', paused || !atTop || !!state.event, f.turn)

  const run = useCallback(
    (next: string) => {
      const aggregate = isAggregate(next)
      const nextTab: Tab = aggregate && tab !== 'chart' ? 'chart' : tab
      if (next === q && nextTab === tab) setTurn((t) => t + 1)
      else set({ q: next, tab: nextTab, event: '', viz: aggregate === isAggregate(q) ? state.viz : '' })
      setCursor('')
    },
    [q, tab, set, state.viz],
  )
  const edit = useMemo(() => ({ q, run }), [q, run])
  const zoom = useCallback((start: number, end: number) => set({ range: { start: new Date(start).toISOString(), end: new Date(end).toISOString() }, live: false }), [set])
  const toggleLive = () => {
    setPaused(false)
    set({ live: !live, tab: 'logs', ...(!live && !('rel' in range) ? { range: { rel: '15m' } } : {}) })
  }
  const move = (n: number) => {
    const e = list.current?.move(n)
    if (e && state.event && e._id !== state.event) set({ event: e._id }, true)
  }
  useKeys(
    {
      '/': () => bar.current?.focus(),
      j: () => move(1),
      k: () => move(-1),
      ArrowDown: () => move(1),
      ArrowUp: () => move(-1),
      Enter: () => cursor && set({ event: state.event === cursor ? '' : cursor }, true),
      Escape: () => (state.side ? set({ side: '' }, true) : state.event ? set({ event: '' }, true) : setCursor('')),
      t: toggleLive,
      ' ': () => live && setPaused(!paused),
      f: () => setFacets(!facets),
    },
    demo ? root : undefined,
  )

  if (datasets.error) return <div className="pane"><Problem error={datasets.error} /></div>
  if (datasets.data && !names.length && empty) return empty

  const error = logs.error
  const detail = (e: LogEvent) => (
    <Detail event={e} dataset={dataset} q={q} shareable={!demo} onSide={(side) => set({ side })} />
  )
  const facetPanel = <Facets source={source} fields={fieldList} range={range} turn={turn} />
  const inList = !state.event || logs.events.some((e) => e._id === state.event)

  return (
    <QueryEdit value={edit}>
      <div className={`explore ${state.side ? 'with-side' : ''}`} ref={root}>
        <div className="explore-query">
          {names.length > 1 || (dataset && names.length && !names.includes(dataset)) ? (
            <Select label="Dataset" hideLabel value={names.includes(dataset) ? dataset : ''} onChange={(e) => run(setSource(q, e.target.value))} options={names.includes(dataset) ? names : [['', 'Dataset'], ...names.map((n): [string, string] => [n, n])]} />
          ) : (
            <span className="explore-dataset">{names[0] ?? ''}</span>
          )}
          <QueryBar ref={bar} value={q} dataset={dataset || names[0] || ''} datasets={names} fields={fieldList} onRun={run} error={error} />
          <TimePicker value={range} onChange={(r) => set({ range: r, live: 'rel' in r && live })} />
          <button type="button" className="btn live-button" aria-pressed={live} onClick={toggleLive}><i className={live && !paused ? 'on' : ''} />Live</button>
        </div>
        <div className="explore-sub">
          <Filters q={q} fields={fieldList} run={run} />
          <div className="actions">{tools?.(state)}</div>
        </div>
        <Histogram source={source} q={q} range={range} turn={turn} live={live && !paused} height={phone ? 64 : 88} onZoom={zoom} onTotal={setTotal} />
        <div className="explore-tabs">
          <button type="button" className="btn small quiet facets-button" aria-expanded={wide ? !facets : facets} onClick={() => setFacets(!facets)}>Fields</button>
          <Tabs label="View" value={tab} options={TABS} onChange={(t) => set({ tab: t })} />
          <p className="explore-status" role="status">
            {live && tab === 'logs' ? <LiveStatus state={logs.liveState} paused={paused} waiting={logs.waiting} onPause={() => setPaused(!paused)} /> : <Status total={total} tab={tab} logs={logs} />}
          </p>
        </div>
        <div className="explore-body">
          {wide && <aside className="explore-facets" aria-label="Fields" hidden={facets}>{facetPanel}</aside>}
          {!wide && facets && <Dialog title="Fields" onClose={() => setFacets(false)}>{facetPanel}</Dialog>}
          <div className="explore-main" id={`tab-${tab}`} role="tabpanel" aria-label={TABS.find(([t]) => t === tab)![1]}>
            {tab === 'patterns' ? (
              <Patterns source={source} q={q} range={range} turn={turn} onPick={(next) => set({ q: next, tab: 'logs' })} />
            ) : tab === 'compare' ? (
              <Compare source={source} q={q} range={range} turn={turn} base={state.base} onBase={(base) => set({ base })} onPick={(next) => set({ q: next, tab: 'logs' })} />
            ) : tab === 'chart' ? (
              <ChartTab source={source} q={q} range={range} turn={turn} fields={fieldList} viz={state.viz} onViz={(viz) => set({ viz })} onQuery={(next) => set({ q: next, tab: 'chart' })} onZoom={zoom} />
            ) : (
              <>
                {error && <div className="explore-error"><Problem error={error} /></div>}
                {!error && !!logs.result?.warnings?.length && <div className="explore-error"><Warnings of={logs.result.warnings} /></div>}
                {!inList && !logs.loading && <Pinned source={source} dataset={dataset} id={state.event} onClose={() => set({ event: '' }, true)}>{detail}</Pinned>}
                {logs.waiting > 0 && !paused && <button type="button" className="new-rows" onClick={() => { set({ event: '' }, true); logs.flush(); root.current?.querySelector('.log-scroll')?.scrollTo({ top: 0 }) }}>{plural(logs.waiting, 'new event')}</button>}
                {logs.reshaped && logs.result ? (
                  <div className="pane"><ResultTable result={logs.result} /></div>
                ) : logs.events.length ? (
                  <div className={`log-wrap ${logs.loading ? 'stale' : ''}`}>
                    <LogList
                      ref={list}
                      events={logs.events}
                      open={state.event}
                      cursor={cursor}
                      onCursor={setCursor}
                      onToggle={(id) => set({ event: state.event === id ? '' : id }, true)}
                      onEnd={logs.loadMore}
                      onTop={setAtTop}
                      detail={detail}
                      footer={logs.more ? 'Loading older events' : logs.events.length >= MAX_ROWS ? `The newest ${count(MAX_ROWS)} are shown. Narrow the time range or the filters to see others.` : 'That is all in this time range.'}
                    />
                  </div>
                ) : (
                  !error && !logs.loading && <Nothing q={q} live={live} onWiden={() => set({ range: { rel: '7d' } })} onClear={() => run(sourceText(dataset))} wide={'rel' in range && range.rel === '7d'} asleep={(datasets.data?.find((d) => d.name === dataset)?.stats?.events ?? 1) === 0} />
                )}
              </>
            )}
          </div>
          {state.side && (
            <aside className="side" aria-label={state.side.startsWith('trace') ? 'Trace' : 'Before and after'}>
              <Side source={source} dataset={dataset} q={q} side={state.side} onSide={(side) => set({ side })} onClose={() => set({ side: '' }, true)} />
            </aside>
          )}
        </div>
      </div>
    </QueryEdit>
  )
}

const NO_FIELDS: never[] = []

function Status({ total, tab, logs }: { total: number | undefined; tab: Tab; logs: ReturnType<typeof useLogs> }) {
  if (total === undefined) return <>{logs.loading ? 'Loading' : ''}</>
  const took = tab === 'logs' && logs.result ? ` in ${span(logs.result.stats.elapsed_ms)}` : ''
  return <>{plural(total, 'event')}<span className="dim">{took}</span></>
}

function LiveStatus({ state, paused, waiting, onPause }: { state: string; paused: boolean; waiting: number; onPause: () => void }) {
  return (
    <>
      {state === 'on' ? (paused ? `Paused, ${plural(waiting, 'event')} waiting` : <span className="live-word">Live</span>) : state === 'retrying' ? 'Connection lost, trying again' : 'Connecting'}{' '}
      <button type="button" className="btn small" onClick={onPause}>{paused ? 'Resume' : 'Pause'}</button>
    </>
  )
}

function Nothing({ q, live, wide, asleep, onWiden, onClear }: { q: string; live: boolean; wide: boolean; asleep: boolean; onWiden: () => void; onClear: () => void }) {
  const filtered = !!filterOf(q)
  return (
    <div className="nothing">
      <Loupe mood={asleep ? 'asleep' : 'searching'} size={104} />
      <h2>{asleep ? 'This dataset is empty' : live ? 'Waiting for the next event' : filtered ? 'No event matches' : 'No events in this time range'}</h2>
      <div className="actions">
        {!wide && !live && !asleep && <button type="button" className="btn" onClick={onWiden}>Search the last 7 days</button>}
        {filtered && <button type="button" className="btn" onClick={onClear}>Remove the filters</button>}
      </div>
    </div>
  )
}

/** An event from a link that is not among the loaded rows. */
function Pinned({ source, dataset, id, onClose, children }: { source: LogSource; dataset: string; id: string; onClose: () => void; children: (e: LogEvent) => ReactNode }) {
  const { data, error } = useLoad(dataset ? `${dataset} ${id}` : null, (s) => source.surrounding(dataset, id, 0, 0, s))
  const e = data?.[0]
  if (!e && !error) return null
  return (
    <div className="pinned">
      <p><span>{e ? 'The linked event. It is outside of the loaded rows.' : (error as ApiError).message}</span> <button type="button" className="btn small" onClick={onClose}>Close</button></p>
      {e && children(e)}
    </div>
  )
}
