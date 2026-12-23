import { useEffect } from 'react'
import type { LogSource } from '../api'
import { timeModel, type TimeModel } from '../charts/model'
import { TimeChart } from '../charts/TimeChart'
import { count } from '../lib/format'
import { useInterval, useLoad } from '../lib/hooks'
import { duration, resolve, step, toRequest, type Range } from '../lib/time'
import { append, eventsOf } from '../lql/edit'

const ORDER = ['fatal', 'error', 'warn', 'info', 'debug', 'trace', '(none)']

export const totalOf = (m: TimeModel) => m.series.reduce((n, s) => n + s.values.reduce<number>((a, v) => a + (v ?? 0), 0), 0)

interface Props {
  source: LogSource
  q: string
  range: Range
  turn: number
  live: boolean
  height: number
  onZoom: (start: number, end: number) => void
  onTotal: (n: number | undefined) => void
}

/** Events over time by level, errors at the bottom where bars are easiest to compare. */
export function Histogram({ source, q, range, turn, live, height, onZoom, onTotal }: Props) {
  const { start, end } = resolve(range)
  const size = step(end - start)
  const text = append(eventsOf(q), `summarize n = count() by bin(_time, ${size}), level`)
  const { data, error, reload } = useLoad(q ? JSON.stringify([text, range, turn]) : null, (signal) => source.query({ query: text, ...toRequest(range), limit: 5000 }, signal))
  useInterval(reload, live ? 5000 : null)
  const model = data && timeModel(data, duration(size))
  const total = data ? (model ? totalOf(model) : 0) : undefined
  useEffect(() => onTotal(total), [total, onTotal])
  if (model) model.series = model.series
    .map((s) => ({ ...s, name: s.name.toLowerCase() }))
    .sort((a, b) => ORDER.indexOf(a.name) - ORDER.indexOf(b.name))
  return (
    <div className="histogram" style={{ height }}>
      {model && (
        <TimeChart
          model={{ ...model, start: Math.max(model.start, Date.parse(data.start) - model.step), end: Math.min(model.end, Date.parse(data.end)) }}
          kind="bar"
          height={height}
          onZoom={onZoom}
          label={`${count(total!)} events over time by level`}
        />
      )}
      {error && !data && <p className="chart-empty">{error.status === 400 ? '' : error.message}</p>}
    </div>
  )
}
