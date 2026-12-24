import { useState } from 'react'
import { toEvents, type QueryResult, type Viz } from '../api'
import { cell, full, number } from '../lib/format'
import { stamp } from '../lib/time'
import { Mini } from './Mini'
import { barModel, type Bar, shapeOf, statOf, timeModel, type TimeModel } from './model'
import { look, orderOf, TimeChart } from './TimeChart'
import './charts.css'

/** The form that suits a result when nobody chose one. */
export function bestViz(r: QueryResult): Viz {
  if (toEvents(r)) return 'logs'
  const s = shapeOf(r)
  if (s.time >= 0 && s.values.length) return 'line'
  if (r.rows.length === 1 && s.values.length === 1 && !s.groups.length) return 'stat'
  if (s.groups.length && s.values.length === 1) return 'bar'
  return 'table'
}

const total = (m: TimeModel, i: number) => m.series[i]!.values.reduce<number>((a, v) => a + (v ?? 0), 0)

export function ResultView({ result, viz, height = 240, onZoom, label, trend, format }: { result: QueryResult; viz: Viz; height?: number; onZoom?: (start: number, end: number) => void; label: string; trend?: Trend; format?: (n: number) => string }) {
  if (!result.rows.length) return <Empty height={height}>Nothing in this time range.</Empty>
  if (viz === 'stat') return <Stat result={result} height={height} trend={trend} format={format} />
  if (viz === 'table' || viz === 'logs') return <ResultTable result={result} maxHeight={height} />
  const time = timeModel(result)
  if (time) return <TimeSeries model={time} kind={viz} height={height} onZoom={onZoom} label={label} format={format} />
  const bars = barModel(result)
  if (bars) return <Bars bars={bars} height={height} label={label} />
  return <ResultTable result={result} maxHeight={height} />
}

function Empty({ children, height }: { children: string; height: number }) {
  return <div className="chart-empty" style={{ minHeight: Math.min(height, 200) }}>{children}</div>
}

function TimeSeries({ model, kind, height, onZoom, label, format }: { model: TimeModel; kind: 'line' | 'bar' | 'area'; height: number; onZoom?: (s: number, e: number) => void; label: string; format?: (n: number) => string }) {
  const byName = orderOf(model.series.map((s) => s.name))
  const ranked = model.series.map((s, i) => ({ s, n: total(model, i) })).sort((a, b) => b.n - a.n).map((x) => x.s)
  if (ranked.length <= 4) {
    const series = [...ranked].sort(byName)
    const names = series.map((s) => s.name)
    const legend = names.length > 1
    return (
      <div>
        {legend && (
          <ul className="legend">
            {series.map((s) => (
              <li key={s.name}><i className={`key ${kind === 'line' ? '' : 'box'} ${look(names, s.name)}`} />{s.name}</li>
            ))}
          </ul>
        )}
        <TimeChart model={{ ...model, series }} kind={kind} height={height - (legend ? 26 : 0)} names={names} onZoom={onZoom} label={label} format={format} />
      </div>
    )
  }
  // Past four series greys stop being tellable apart: one small chart per series, same scale.
  const shown = ranked.slice(0, 12).sort(byName)
  const max = Math.max(...shown.flatMap((s) => s.values.map((v) => v ?? 0))) * 1.06 || 1
  return (
    <div>
      <div className="multiples">
        {shown.map((s) => (
          <figure key={s.name}>
            <figcaption title={s.name}>{s.name}</figcaption>
            <TimeChart model={{ ...model, series: [s] }} kind={kind} height={92} max={max} onZoom={onZoom} label={`${label}, ${s.name}`} format={format} />
          </figure>
        ))}
      </div>
      {ranked.length > 12 && <p className="chart-note">The 12 largest of {ranked.length} series. The table has all of them.</p>}
    </div>
  )
}

function Bars({ bars, height, label }: { bars: Bar[]; height: number; label: string }) {
  const max = Math.max(...bars.map((b) => b.value ?? 0), 0) || 1
  return (
    <ol className="bars" aria-label={label} style={{ maxHeight: Math.max(height, 160) }} tabIndex={0}>
      {bars.slice(0, 200).map((b, i) => (
        <li key={i}>
          <span className="bar-name" title={b.name}>{b.name || '(empty)'}</span>
          <span className="bar-track"><span style={{ width: `${Math.max(0, ((b.value ?? 0) / max) * 100)}%` }} /></span>
          <span className="num">{b.value === null ? 'no data' : number(b.value)}</span>
        </li>
      ))}
    </ol>
  )
}

/** What a single number was before: over the same range, and in the range just before it. */
export interface Trend {
  values: (number | null)[]
  before: number | null
}

function change(now: number, before: number, format: (n: number) => string): string {
  if (now === before) return 'the same as before'
  if (!before) return `${format(before)} before`
  const by = Math.abs(now / before - 1)
  return `${by >= 10 ? `${number(now / before)} times` : `${by < 0.01 ? '<1' : Math.round(by * 100)}% ${now > before ? 'more than' : 'less than'}`} the ${format(before)} before`
}

function Stat({ result, height, trend, format = number }: { result: QueryResult; height: number; trend?: Trend; format?: (n: number) => string }) {
  const value = statOf(result)
  const s = shapeOf(result)
  const time = timeModel(result)
  return (
    <div className="stat">
      <div className="stat-value">{value === null ? 'no data' : format(value)}</div>
      <div className="stat-label">{s.values.length ? result.columns[s.values[0]!]!.name : 'rows'}{trend && value !== null && trend.before !== null && <span>{change(value, trend.before, format)}</span>}</div>
      {trend && height > 120 && <Mini values={trend.values} height={64} />}
      {time && height > 120 && <TimeChart model={{ ...time, series: time.series.slice(0, 1) }} kind="line" height={48} axis={false} label="Trend" />}
    </div>
  )
}

export function ResultTable({ result, maxHeight }: { result: QueryResult; maxHeight?: number }) {
  const [all, setAll] = useState(false)
  const rows = all ? result.rows : result.rows.slice(0, 200)
  const numeric = result.columns.map((c) => ['long', 'real', 'int', 'double', 'decimal'].includes(c.type))
  return (
    <div className="scroll-x result-table" style={{ maxHeight }} tabIndex={0} role="region" aria-label="Result table">
      <table className="table mono">
        <thead>
          <tr>{result.columns.map((c, i) => <th key={i} scope="col" className={numeric[i] ? 'right' : undefined}>{c.name}</th>)}</tr>
        </thead>
        <tbody>
          {rows.map((row, r) => (
            <tr key={r}>
              {row.map((v, i) => (
                <td key={i} className={numeric[i] ? 'num' : undefined} title={numeric[i] && v !== null ? full(Number(v)) : undefined}>
                  {result.columns[i]!.type === 'datetime' && v ? stamp(String(v)) : cell(v)}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
      {rows.length < result.rows.length && <button type="button" className="btn quiet small" onClick={() => setAll(true)}>Show all {result.rows.length} rows</button>}
    </div>
  )
}
