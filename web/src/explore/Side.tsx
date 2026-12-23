import { useState } from 'react'
import type { LogEvent, LogSource } from '../api'
import { plural } from '../lib/format'
import { useLoad } from '../lib/hooks'
import { clockMs, span } from '../lib/time'
import { Problem } from '../ui'
import { Detail } from './Detail'
import { levelName } from './LogList'
import './side.css'

interface Props {
  source: LogSource
  dataset: string
  q: string
  /** `trace:<id>` or `around:<id>` */
  side: string
  onSide: (side: string) => void
  onClose: () => void
}

/** What belongs to one event: its trace, or the lines right before and after it. */
export function Side(props: Props) {
  const [kind, id = ''] = props.side.split(/:(.*)/s)
  return kind === 'trace' ? <Trace key={id} id={id} {...props} /> : <Around key={id} id={id} {...props} />
}

function Head({ title, note, onClose }: { title: string; note: string; onClose: () => void }) {
  return (
    <header className="side-head">
      <div>
        <h2>{title}</h2>
        <p className="dim">{note}</p>
      </div>
      <button type="button" className="btn small" onClick={onClose}>Close</button>
    </header>
  )
}

const durationOf = (e: LogEvent) => Number(e.attrs?.duration_ms) || 0

export function depths(events: LogEvent[]): number[] {
  const parent = new Map<string, string>()
  for (const e of events) if (e.span_id && typeof e.attrs?.parent_span_id === 'string') parent.set(e.span_id, e.attrs.parent_span_id)
  return events.map((e) => {
    let n = 0
    // Ids come from outside, so a loop between them must not hang the page.
    for (let at = parent.get(e.span_id ?? ''); at && n < 12; at = parent.get(at)) n++
    return n
  })
}

function Trace({ id, source, dataset, q, onSide, onClose }: Props & { id: string }) {
  const { data, error } = useLoad(`${dataset} ${id}`, (s) => source.trace(dataset, id, s))
  const [open, setOpen] = useState('')
  if (error) return <><Head title="Trace" note={id} onClose={onClose} /><Problem error={error} /></>
  if (!data) return <Head title="Trace" note="Loading" onClose={onClose} />
  const start = Math.min(...data.map((e) => Date.parse(e._time)))
  const end = Math.max(...data.map((e) => Date.parse(e._time) + (e.attrs?.kind === 'span' ? durationOf(e) : 0)), start + 1)
  const depth = depths(data)
  const services = new Set(data.map((e) => e.service).filter(Boolean)).size
  return (
    <>
      <Head title="Trace" note={`${span(end - start)}, ${plural(data.length, 'event')}, ${plural(services, 'service')}`} onClose={onClose} />
      <ol className="trace">
        {data.map((e, i) => {
          const spanned = e.attrs?.kind === 'span'
          const at = ((Date.parse(e._time) - start) / (end - start)) * 100
          const width = spanned ? (durationOf(e) / (end - start)) * 100 : 0
          return (
            <li key={e._id}>
              <button type="button" className={`trace-row lv-${levelName(e.level)}`} aria-expanded={open === e._id} onClick={() => setOpen(open === e._id ? '' : e._id)}>
                <span className="trace-name" style={{ paddingLeft: depth[i]! * 12 }}>
                  <b>{e.service || '-'}</b> {spanned ? String(e.attrs?.name ?? e.message ?? '') : e.message}
                </span>
                <span className="num dim">{spanned ? span(durationOf(e)) : `+${span(Date.parse(e._time) - start)}`}</span>
                <span className="trace-track"><i className={spanned ? '' : 'point'} style={{ left: `${Math.min(99, at)}%`, width: spanned ? `${Math.max(0.8, Math.min(width, 100 - at))}%` : undefined }} /></span>
              </button>
              {open === e._id && <Detail event={e} dataset={dataset} q={q} onSide={onSide} />}
            </li>
          )
        })}
      </ol>
    </>
  )
}

function Around({ id, source, dataset, q, onSide, onClose }: Props & { id: string }) {
  const [n, setN] = useState({ before: 15, after: 15 })
  const { data, error, loading } = useLoad(`${dataset} ${id} ${n.before} ${n.after}`, (s) => source.surrounding(dataset, id, n.before, n.after, s))
  const [open, setOpen] = useState('')
  const at = data?.findIndex((e) => e._id === id) ?? -1
  return (
    <>
      <Head title="Before and after" note="Every line of the dataset around this event, without your filters" onClose={onClose} />
      <Problem error={error} />
      {data && (
        <ol className="around">
          <li><button type="button" className="btn quiet small" disabled={loading || at < n.before || n.before >= 500} onClick={() => setN({ ...n, before: Math.min(500, n.before + 50) })}>{at < n.before ? 'This is where the dataset starts' : 'Show earlier'}</button></li>
          {data.map((e) => (
            <li key={e._id} ref={e._id === id ? scrollHere : undefined}>
              <button type="button" className={`around-row lv-${levelName(e.level)} ${e._id === id ? 'this' : ''}`} aria-current={e._id === id || undefined} aria-expanded={open === e._id} onClick={() => setOpen(open === e._id ? '' : e._id)}>
                <time>{clockMs(e._time)}</time> <b>{e.service}</b> {e.message}
              </button>
              {open === e._id && <Detail event={e} dataset={dataset} q={q} onSide={onSide} />}
            </li>
          ))}
          <li><button type="button" className="btn quiet small" disabled={loading || data.length - 1 - at < n.after || n.after >= 500} onClick={() => setN({ ...n, after: Math.min(500, n.after + 50) })}>{data.length - 1 - at < n.after ? 'Nothing newer yet' : 'Show later'}</button></li>
        </ol>
      )}
    </>
  )
}

const scrollHere = (el: HTMLElement | null) => {
  const box = el?.closest('.side')
  if (box && el) box.scrollTop = el.offsetTop - box.clientHeight / 2
}
