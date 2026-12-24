import { memo } from 'react'
import { api, toEvents, type Panel, type QueryResult } from '../api'
import { statOf, timeModel } from '../charts/model'
import { ResultView, type Trend } from '../charts/ResultView'
import { exploreLink } from '../explore/state'
import { useLoad } from '../lib/hooks'
import { duration, resolve, stamp, step, toRequest, type Range } from '../lib/time'
import { isAggregate } from '../lql/edit'
import { A } from '../router'
import { Problem, Warnings } from '../ui'
import { bucketed, measures } from './preview'

interface Props {
  panel: Panel
  range: Range
  /** Changes to load again. */
  tick: number
  height: number
  onZoom?: (start: number, end: number) => void
  linked?: boolean
}

const iso = (t: number) => new Date(t).toISOString()

/** One query drawn the way its panel says. */
export const PanelView = memo(function PanelView({ panel, range, tick, height, onZoom, linked = true }: Props) {
  const { data, error, loading } = useLoad(JSON.stringify([panel.query, range, tick]), (signal) =>
    api.query({ query: panel.query, ...toRequest(range), limit: panel.viz === 'logs' ? 100 : 5000 }, signal))
  const trend = useLoad(panel.viz === 'stat' ? JSON.stringify([panel.query, range, tick]) : null, async (signal): Promise<Trend | undefined> => {
    const { start, end } = resolve(range)
    const size = end - start
    const width = step(size, 60)
    const text = bucketed(panel.query, width)
    if (!text) return
    const [curve, before] = await Promise.all([
      api.query({ query: text, start: iso(start), end: iso(end), limit: 5000 }, signal),
      api.query({ query: panel.query, start: iso(start - size), end: iso(start) }, signal),
    ])
    return { values: timeModel(curve, duration(width))?.series[0]?.values ?? [], before: statOf(before) }
  })
  const link = exploreLink({ q: panel.query, range, tab: isAggregate(panel.query) ? 'chart' : 'logs', viz: isAggregate(panel.query) ? panel.viz : '' })
  return (
    <>
      <h2 className="panel-title">{linked ? <A href={link} title="Open in Explore">{panel.title || 'Untitled'}</A> : panel.title || 'Untitled'}</h2>
      <div className={loading && data ? 'panel-body stale' : 'panel-body'}>
        {!error && <Warnings of={data?.warnings} />}
        {error ? <Problem error={error} /> : data && (panel.viz === 'logs' ? <Lines result={data} /> : <ResultView result={data} viz={panel.viz} height={height} onZoom={onZoom} label={panel.title} trend={trend.data} format={measures(panel.query)} />)}
      </div>
    </>
  )
})

function Lines({ result }: { result: QueryResult }) {
  const events = toEvents(result)
  if (!events) return <ResultView result={result} viz="table" label="Rows" />
  if (!events.length) return <p className="dim">Nothing in this time range.</p>
  return (
    <ol className="panel-lines">
      {events.map((e) => (
        <li key={e._id}><span className="dim">{stamp(e._time)}</span> <span className={`lvl ${e.level ?? ''}`}>{e.level}</span> {e.service} {e.message}</li>
      ))}
    </ol>
  )
}
