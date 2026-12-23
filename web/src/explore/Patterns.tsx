import type { LogSource, Pattern } from '../api'
import { count, percent, plural } from '../lib/format'
import { useLoad } from '../lib/hooks'
import { ago, toRequest, type Range } from '../lib/time'
import { addCondition, filterOf, literal, source as datasetOf } from '../lql/edit'
import { Problem } from '../ui'
import { HOLE, patternRegex } from './builder'
import './patterns.css'

interface Props {
  source: LogSource
  q: string
  range: Range
  turn: number
  onPick: (q: string) => void
}

export function Patterns({ source, q, range, turn, onPick }: Props) {
  const dataset = datasetOf(q)
  const filter = filterOf(q)
  const { data, error, loading } = useLoad(q ? JSON.stringify([dataset, filter, range, turn]) : null, (signal) => source.patterns({ dataset, filter, ...toRequest(range), limit: 60 }, signal))
  if (error) return <div className="pane"><Problem error={error} /></div>
  if (!data) return <p className="pane dim" role="status">{loading ? 'Grouping similar messages' : ''}</p>
  const patterns = data.patterns ?? []
  if (!patterns.length) return <p className="pane dim">No events in this time range.</p>
  return (
    <div className="pane" tabIndex={0} role="region" aria-label="Patterns">
      <p className="dim pane-note">
        {plural(patterns.length, 'pattern')} in {plural(data.matched, 'event')}{data.sampled ? ', found in a sample of them' : ''}. Changing parts are shown as gaps.
      </p>
      <ol className="patterns">
        {patterns.map((p) => <PatternRow key={p.template} p={p} onPick={() => onPick(addCondition(q, `message matches regex ${literal(patternRegex(p.template))}`))} />)}
      </ol>
    </div>
  )
}

export function PatternRow({ p, onPick }: { p: Pattern; onPick: () => void }) {
  // Most common first. One text can have several levels, so the chart takes the colour of the usual one.
  const levels = p.levels ?? []
  return (
    <li>
      <button type="button" className={`pattern lv-${levels[0] || 'none'}`} onClick={onPick} title="Show these events">
        <span className="pattern-count num">{count(p.count)}<small>{percent(p.share)}</small></span>
        <Spark values={p.histogram} />
        <span className="pattern-text">
          <Template text={p.template} />
          <small className="dim">{levels.map((l, i) => <span key={l}>{i > 0 && ', '}<span className={`lvl ${l}`}>{l}</span></span>)} {(p.services ?? []).slice(0, 3).join(', ')} <span>last {ago(p.last_seen)}</span></small>
        </span>
      </button>
    </li>
  )
}

function Template({ text }: { text: string }) {
  const holes = text.match(HOLE) ?? []
  return <span>{text.split(HOLE).map((s, i) => <span key={i}>{s}{i < holes.length && <span className="hole"><span className="sr">{holes[i]}</span></span>}</span>)}</span>
}

export function Spark({ values }: { values: number[] }) {
  const max = Math.max(...values, 1)
  const w = 96 / Math.max(values.length, 1)
  return (
    <svg className="spark" width="96" height="24" viewBox="0 0 96 24" aria-hidden="true">
      <path d="M0 23.5h96" className="spark-base" />
      {values.map((v, i) => v > 0 && <rect key={i} x={i * w} width={w - 1} y={23 - Math.max(1, (v / max) * 22)} height={Math.max(1, (v / max) * 22)} />)}
    </svg>
  )
}
