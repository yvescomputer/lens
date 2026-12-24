import { useId, useState, type KeyboardEvent, type PointerEvent } from 'react'
import { count, number } from '../lib/format'
import { useSize } from '../lib/hooks'
import { clock, day, stamp } from '../lib/time'
import { ticks, timeTicks, type TimeModel } from './model'
import './charts.css'

const LEVELS = ['fatal', 'error', 'warn', 'info', 'debug', 'trace', '(none)']

/** Levels go from the worst up, so errors stand on the axis where bars are easiest to compare. */
export function orderOf(names: string[]): (a: { name: string }, b: { name: string }) => number {
  const levels = names.every((n) => LEVELS.includes(n))
  return (a, b) => (levels ? LEVELS.indexOf(a.name) - LEVELS.indexOf(b.name) : a.name.localeCompare(b.name))
}

/**
 * The brand is monochrome, so series are told apart by grey step plus dash, and by name.
 * Log levels are the one place where colour carries meaning.
 */
export function look(names: string[], name: string): string {
  if (names.every((n) => LEVELS.includes(n))) return `lv-${name === '(none)' ? 'none' : name}`
  return `s${names.indexOf(name) + 1}`
}

interface Props {
  model: TimeModel
  kind: 'line' | 'bar' | 'area'
  height?: number
  /** Names in the order that fixes each series' look. */
  names?: string[]
  threshold?: { value: number; label: string }
  onZoom?: (start: number, end: number) => void
  label: string
  axis?: boolean
  max?: number
  /** How values are written, for example as durations. */
  format?: (n: number) => string
}

export function TimeChart({ model, kind, height = 220, names = model.series.map((s) => s.name), threshold, onZoom, label, axis = true, max: fixedMax, format = number }: Props) {
  const [ref, width] = useSize<HTMLDivElement>()
  const [hover, setHover] = useState<number>()
  const [drag, setDrag] = useState<[number, number]>()
  const hint = useId()
  const { times, step, start, end, series } = model

  const totals = times.map((_, i) => series.reduce((n, s) => n + (s.values[i] ?? 0), 0))
  const peak = kind === 'line' ? Math.max(...series.flatMap((s) => s.values.map((v) => v ?? 0))) : Math.max(...totals)
  const max = fixedMax ?? (Math.max(peak, threshold?.value ?? 0) * 1.06 || 1)
  const yTicks = axis ? ticks(max, height > 160 ? 4 : 2) : []
  const left = axis ? 8 + Math.max(...yTicks.map((t) => format(t).length), 1) * 7 : 0
  const bottom = axis ? 20 : 0
  const top = 6
  const right = axis ? 6 : 0
  const w = Math.max(10, width - left - right)
  const h = height - bottom - top
  const x = (t: number) => left + ((t - start) / (end - start)) * w
  const y = (v: number) => top + h - (v / max) * h
  const slot = (step / (end - start)) * w
  const mid = (i: number) => (kind === 'bar' ? x(times[i]!) + slot / 2 : x(times[i]!))

  const indexAt = (clientX: number, el: Element) => {
    const px = clientX - el.getBoundingClientRect().left
    const t = start + ((px - left) / w) * (end - start) - (kind === 'bar' ? step / 2 : 0)
    let best = 0
    for (let i = 1; i < times.length; i++) if (Math.abs(times[i]! - t) < Math.abs(times[best]! - t)) best = i
    return best
  }
  const zoom = ([a, b]: [number, number]) => onZoom?.(times[Math.min(a, b)]!, times[Math.max(a, b)]! + step)

  const pointer = {
    onPointerDown: (e: PointerEvent<SVGSVGElement>) => {
      if (!onZoom || e.button !== 0) return
      e.currentTarget.setPointerCapture(e.pointerId)
      const i = indexAt(e.clientX, e.currentTarget)
      setDrag([i, i])
    },
    onPointerMove: (e: PointerEvent<SVGSVGElement>) => {
      const i = indexAt(e.clientX, e.currentTarget)
      setHover(i)
      if (drag) setDrag([drag[0], i])
    },
    onPointerUp: () => {
      if (drag) zoom(drag)
      setDrag(undefined)
    },
    onPointerCancel: () => setDrag(undefined),
    onPointerLeave: () => !drag && setHover(undefined),
  }
  const keys = (e: KeyboardEvent) => {
    const d = e.key === 'ArrowRight' ? 1 : e.key === 'ArrowLeft' ? -1 : 0
    if (d) {
      e.preventDefault()
      const from = hover ?? (d > 0 ? -1 : times.length)
      const next = Math.min(times.length - 1, Math.max(0, from + d))
      setHover(next)
      if (e.shiftKey && onZoom) setDrag([drag?.[0] ?? Math.max(0, from), next])
      else setDrag(undefined)
    } else if (e.key === 'Enter' && onZoom && hover !== undefined) {
      e.preventDefault()
      e.stopPropagation()
      zoom(drag ?? [hover, hover])
      setDrag(undefined)
    } else if (e.key === 'Escape' && (drag || hover !== undefined)) {
      e.stopPropagation()
      setDrag(undefined)
      setHover(undefined)
    }
  }

  const line = (values: (number | null)[]) => {
    let d = ''
    let pen = false
    values.forEach((v, i) => {
      if (v === null) pen = false
      else {
        d += `${pen ? 'L' : 'M'}${mid(i).toFixed(1)} ${y(v).toFixed(1)}`
        // A lone point between gaps would be invisible as a path.
        if (!pen && (values[i + 1] ?? null) === null) d += 'h.01'
        pen = true
      }
    })
    return d
  }

  const base = times.map(() => 0)
  const stacks = kind === 'line' ? [] : series.map((s) => {
    const from = [...base]
    s.values.forEach((v, i) => (base[i]! += v ?? 0))
    return { name: s.name, from, to: [...base] }
  })
  const bar = Math.min(24, Math.max(1, slot - (slot > 5 ? 2 : slot > 3 ? 1 : 0)))
  const shown = hover !== undefined ? hover : undefined
  const zoomBand = drag && ([Math.min(...drag), Math.max(...drag)] as const)

  return (
    <div className="chart" ref={ref}>
      {width > 0 && (
        <svg
          width={width}
          height={height}
          tabIndex={0}
          role="application"
          aria-roledescription="chart"
          aria-label={label}
          aria-describedby={hint}
          className={onZoom ? 'zoomable' : undefined}
          {...pointer}
          onKeyDown={keys}
          onBlur={() => setHover(undefined)}
        >
          {yTicks.map((t) => (
            <g key={t}>
              <line className="grid" x1={left} x2={left + w} y1={y(t)} y2={y(t)} />
              <text className="tick" x={left - 7} y={y(t) + 4} textAnchor="end">{format(t)}</text>
            </g>
          ))}
          {zoomBand && <rect className="band" x={x(times[zoomBand[0]]!)} width={x(times[zoomBand[1]]! + step) - x(times[zoomBand[0]]!)} y={top} height={h} />}
          {kind === 'bar' && shown !== undefined && !zoomBand && <rect className="slot" x={x(times[shown]!)} width={slot} y={top} height={h} />}
          {kind === 'bar' && stacks.map((s) => (
            <g key={s.name} className={`fill ${look(names, s.name)}`}>
              {s.to.map((to, i) => {
                const size = y(s.from[i]!) - y(to)
                if (to === s.from[i]) return null
                const gap = s.from[i]! > 0 && size > 4 ? 1.5 : 0
                const from = x(times[i]!) + (slot - bar) / 2
                // The newest bucket usually reaches past the end of the range.
                return <rect key={i} x={from} width={Math.max(0, Math.min(bar, left + w - from))} y={y(to)} height={Math.max(1, size - gap)} />
              })}
            </g>
          ))}
          {kind === 'area' && stacks.map((s) => (
            <path key={s.name} className={`fill wash ${look(names, s.name)}`} d={`${line(s.to)}${[...s.from.keys()].reverse().map((i) => `L${mid(i).toFixed(1)} ${y(s.from[i]!).toFixed(1)}`).join('')}Z`} />
          ))}
          {kind === 'area' && stacks.map((s) => <path key={s.name} className={`line ${look(names, s.name)}`} d={line(s.to)} />)}
          {kind === 'line' && series.map((s) => <path key={s.name} className={`line ${look(names, s.name)}`} d={line(s.values)} />)}
          {threshold && (
            <g className="threshold">
              <line x1={left} x2={left + w} y1={y(threshold.value)} y2={y(threshold.value)} />
              <text x={left + w} y={y(threshold.value) - 5} textAnchor="end">{threshold.label}</text>
            </g>
          )}
          {kind !== 'bar' && shown !== undefined && (
            <g>
              <line className="cross" x1={mid(shown)} x2={mid(shown)} y1={top} y2={top + h} />
              {(kind === 'line' ? series.map((s) => ({ name: s.name, v: s.values[shown] })) : stacks.map((s) => ({ name: s.name, v: s.to[shown] }))).map(({ name, v }) =>
                v === null || v === undefined ? null : <circle key={name} className={`dot ${look(names, name)}`} cx={mid(shown)} cy={y(v)} r={4} />,
              )}
            </g>
          )}
          {axis && <line className="axis" x1={left} x2={left + w} y1={top + h} y2={top + h} />}
          {axis && timeTicks(start, end, Math.max(2, Math.floor(w / 90))).map((t) => (
            <text key={t} className="tick" x={Math.min(left + w - 16, Math.max(left + 16, x(t)))} y={height - 5} textAnchor="middle">
              {end - start > 2 * 864e5 || (new Date(t).getHours() === 0 && new Date(t).getMinutes() === 0) ? day(t) : clock(t).slice(0, end - start < 3e5 ? 8 : 5)}
            </text>
          ))}
        </svg>
      )}
      <span id={hint} className="sr">Left and right arrows read values.{onZoom ? ' Shift and arrows select a range, Enter zooms in.' : ''}</span>
      {shown !== undefined && width > 0 && (
        <div className="tip" role="status" style={mid(shown) > width / 2 ? { right: width - mid(shown) + 12 } : { left: mid(shown) + 12 }}>
          <div className="tip-time">{zoomBand ? `${stamp(times[zoomBand[0]]!)} to ${clock(times[zoomBand[1]]! + step)}` : stamp(times[shown]!)}</div>
          {series.filter((s) => series.length < 4 || s.values[shown]).map((s) => (
            <div key={s.name} className="tip-row">
              <i className={`key ${look(names, s.name)}`} />
              <b>{s.values[shown] === null ? 'no data' : format(s.values[shown]!)}</b>
              <span>{s.name}</span>
            </div>
          ))}
          {kind === 'bar' && series.length > 1 && <div className="tip-row"><i /><b>{count(totals[shown]!)}</b><span>all</span></div>}
          {threshold && <div className="tip-row"><i /><b>{format(threshold.value)}</b><span>threshold</span></div>}
        </div>
      )}
    </div>
  )
}
