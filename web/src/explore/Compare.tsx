import type { Difference, LogSource } from '../api'
import { percent, plural } from '../lib/format'
import { useLoad } from '../lib/hooks'
import { duration, rangeLabel, resolve, type Range } from '../lib/time'
import { addCondition, filterOf, literal, source as datasetOf } from '../lql/edit'
import { Problem, Select } from '../ui'
import { patternRegex } from './builder'
import { PatternRow } from './Patterns'
import { Value } from './value'
import './patterns.css'

interface Props {
  source: LogSource
  q: string
  range: Range
  turn: number
  base: string
  onBase: (base: string) => void
  onPick: (q: string) => void
}

const KINDS: Record<Difference['kind'], string> = { new: 'new', more: 'more often', less: 'less often', gone: 'gone' }

/** Which field values became more or less common than in an earlier window of the same length. */
export function Compare({ source, q, range, turn, base, onBase, onPick }: Props) {
  const dataset = datasetOf(q)
  const filter = filterOf(q)
  const { data, error } = useLoad(q ? JSON.stringify([dataset, filter, range, base, turn]) : null, (signal) => {
    const { start, end } = resolve(range)
    const back = duration(base) || end - start
    const iso = (t: number) => new Date(t).toISOString()
    return source.compare({ dataset, filter, start: iso(start), end: iso(end), baseline_start: iso(start - back), baseline_end: iso(end - back), limit: 40 }, signal)
  })
  const differences = data?.differences ?? []
  const fresh = data?.new_patterns ?? []
  return (
    <div className="pane" tabIndex={0} role="region" aria-label="Compare">
      <div className="compare-bar">
        <span>{rangeLabel(range)} against</span>
        <Select
          label="Compare with"
          hideLabel
          className="small"
          value={base}
          onChange={(e) => onBase(e.target.value)}
          options={[['', 'the time right before'], ['1d', 'the same time yesterday'], ['7d', 'the same time last week']]}
        />
        {data && <span className="dim">{plural(data.matched, 'event')}, {plural(data.baseline_matched, 'event')} before</span>}
      </div>
      <Problem error={error} />
      {!data && !error && <p className="dim" role="status">Comparing</p>}
      {data && !data.baseline_matched && <p>There are no events in the earlier window, so there is nothing to compare with.</p>}
      {data && data.baseline_matched > 0 && !differences.length && !fresh.length && <p>Nothing stands out. Both windows have the same mix of values.</p>}
      {data && data.baseline_matched > 0 && differences.length > 0 && (
        <Differences list={differences} />
      )}
      {data && data.baseline_matched > 0 && fresh.length > 0 && (
        <>
          <h2>Messages that did not appear before</h2>
          <ol className="patterns">
            {fresh.map((p) => <PatternRow key={p.template} p={p} onPick={() => onPick(addCondition(q, `message matches regex ${literal(patternRegex(p.template))}`))} />)}
          </ol>
        </>
      )}
    </div>
  )
}

export function Differences({ list }: { list: Difference[] }) {
  return (
    <table className="differences">
      <thead><tr><th scope="col">Value</th><th scope="col">Share of events, now and before</th><th scope="col">Change</th></tr></thead>
      <tbody>
        {list.map((d) => (
          <tr key={`${d.field}\0${d.value}`}>
            <td><span className="field-name">{d.field}</span> <Value field={d.field} value={d.value} /></td>
            <td>
              <div className="shares">
                <span>{percent(d.share)}</span><i style={{ width: `${d.share * 100}%` }} />
                <span className="was">{percent(d.baseline_share)}</span><i className="was" style={{ width: `${d.baseline_share * 100}%` }} />
              </div>
            </td>
            <td className={`kind ${d.kind}`}>{KINDS[d.kind]}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}
