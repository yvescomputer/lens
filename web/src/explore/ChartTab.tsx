import type { Field, LogSource, Viz } from '../api'
import { bestViz, ResultView } from '../charts/ResultView'
import { count, plural } from '../lib/format'
import { useLoad } from '../lib/hooks'
import { span, toRequest, type Range } from '../lib/time'
import { isAggregate } from '../lql/edit'
import { Problem, Select, Warnings } from '../ui'
import { chartQuery, DEFAULT_CHART, MEASURES, readChart, type ChartSpec } from './builder'

interface Props {
  source: LogSource
  q: string
  range: Range
  turn: number
  fields: Field[]
  viz: string
  onViz: (viz: string) => void
  onQuery: (q: string) => void
  onZoom: (start: number, end: number) => void
}

export const VIZ: [Viz, string][] = [['line', 'Lines'], ['bar', 'Bars'], ['area', 'Areas'], ['stat', 'One number'], ['table', 'Table']]

export function ChartTab({ source, q, range, turn, fields, viz, onViz, onQuery, onZoom }: Props) {
  const custom = isAggregate(q)
  const text = custom ? q : chartQuery(q, DEFAULT_CHART)
  const spec = readChart(text)
  const { data, error, loading } = useLoad(q ? JSON.stringify([text, range, turn]) : null, (signal) => source.query({ query: text, ...toRequest(range), limit: 5000 }, signal))
  const best = data ? bestViz(data) : 'line'
  const shown = (viz || (best === 'logs' ? 'table' : best)) as Viz

  const numeric = fields.filter((f) => f.type === 'long' || f.type === 'real')
  const groups = fields.filter((f) => !['_id', '_time', 'message', 'trace_id', 'span_id'].includes(f.name) && f.type !== 'dynamic' && f.type !== 'real')
  const set = (patch: Partial<ChartSpec>) => {
    const next = { ...(spec ?? DEFAULT_CHART), ...patch }
    const m = MEASURES.find((x) => x.id === next.fn)!
    const choices = m.id === 'dcount' ? groups : numeric
    if (!m.needsField) next.field = ''
    else if (!choices.some((f) => f.name === next.field)) next.field = (choices.find((f) => /duration|latency|ms$/.test(f.name)) ?? choices[0])?.name ?? 'duration_ms'
    onQuery(chartQuery(q, next))
  }
  const measure = MEASURES.find((m) => m.id === spec?.fn)

  return (
    <div className="pane chart-pane">
      <div className="chart-form">
        {spec ? (
          <>
            <Select label="Show" value={spec.fn} onChange={(e) => set({ fn: e.target.value })} options={MEASURES.map((m) => [m.id, m.label])} />
            {measure?.needsField && <Select label="Field" value={spec.field} onChange={(e) => set({ field: e.target.value })} options={(spec.fn === 'dcount' ? groups : numeric).map((f) => f.name)} />}
            <Select label="Split by" value={spec.by} onChange={(e) => set({ by: e.target.value })} options={[['', 'Nothing'], ...groups.map((f): [string, string] => [f.name, f.name])]} />
            <Select label="As" value={spec.overTime ? 'time' : 'total'} onChange={(e) => set({ overTime: e.target.value === 'time' })} options={[['time', 'Over time'], ['total', 'Totals']]} />
          </>
        ) : (
          <p className="chart-custom">Drawn from your own query. <button type="button" className="link" onClick={() => onQuery(chartQuery(q, DEFAULT_CHART))}>Start over with the form</button></p>
        )}
        <Select label="Drawn as" value={shown} onChange={(e) => onViz(e.target.value)} options={VIZ} />
      </div>
      <Problem error={error} />
      {!error && data && (
        <div className={loading ? 'stale' : undefined}>
          <Warnings of={data.warnings} />
          <ResultView result={data} viz={shown} height={320} onZoom={onZoom} label={measure ? `${measure.label} ${spec!.field} ${spec!.by && `by ${spec!.by}`}` : 'Query result'} />
          <p className="chart-note">
            {plural(data.rows.length, 'row')}{data.truncated ? ', cut at the limit' : ''}. Read {count(data.stats.rows_scanned)} events in {span(data.stats.elapsed_ms)}.
          </p>
        </div>
      )}
    </div>
  )
}
