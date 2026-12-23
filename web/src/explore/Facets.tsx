import { useContext, useState } from 'react'
import type { Field, LogSource } from '../api'
import { count } from '../lib/format'
import { useLoad } from '../lib/hooks'
import { toRequest, type Range } from '../lib/time'
import { append, clauses, eventsOf, removeClause, type Literal } from '../lql/edit'
import { QueryEdit, Value } from './value'
import './facets.css'

interface Props {
  source: LogSource
  fields: Field[]
  range: Range
  turn: number
}

const FIRST = ['level', 'service']
const SKIP = new Set(['_id', '_time', 'message', 'trace_id', 'span_id', 'parent_span_id', 'error.stack'])

/** Fields with their most common values. A click on a value filters by it. */
export function Facets({ source, fields, range, turn }: Props) {
  const [find, setFind] = useState('')
  const [open, setOpen] = useState<Record<string, boolean>>({ level: true, service: true })
  const usable = fields.filter((f) => !SKIP.has(f.name) && f.type !== 'dynamic')
  const ranked = [...usable].sort((a, b) => rank(a) - rank(b))
  const shown = ranked.filter((f) => f.name.toLowerCase().includes(find.trim().toLowerCase()))
  return (
    <div className="facets">
      <input className="input small" type="search" placeholder="Find a field" aria-label="Find a field" value={find} onChange={(e) => setFind(e.target.value)} />
      <ul>
        {shown.map((f) => (
          <li key={f.name}>
            <button type="button" className="facet-name" aria-expanded={!!open[f.name]} title={`${f.type}, in ${count(f.count)} events`} onClick={() => setOpen({ ...open, [f.name]: !open[f.name] })}>
              {f.name}
            </button>
            {open[f.name] && <Values source={source} field={f} range={range} turn={turn} />}
          </li>
        ))}
        {!shown.length && <li className="dim">{fields.length ? 'No field has this name.' : 'Fields appear with the first event.'}</li>}
      </ul>
    </div>
  )
}

const rank = (f: Field) => {
  const i = FIRST.indexOf(f.name)
  return i < 0 ? FIRST.length : i
}

/** The query without this field's own filter, so the other values stay visible to choose from. */
function without(q: string, field: string): string {
  let text = eventsOf(q)
  for (;;) {
    const c = clauses(text).find((x) => x.field === field)
    if (!c) return text
    text = removeClause(text, c)
  }
}

function Values({ source, field, range, turn }: { source: LogSource; field: Field; range: Range; turn: number }) {
  const { q } = useContext(QueryEdit)
  const text = append(append(without(q, field.name), `summarize n = count() by ${field.name}`), 'top 9 by n')
  const { data, error } = useLoad(JSON.stringify([text, range, turn]), (signal) => source.query({ query: text, ...toRequest(range) }, signal))
  if (error) return <p className="facet-note">{error.status === 400 ? 'Fix the query to see values.' : error.message}</p>
  if (!data) return <p className="facet-note">Counting</p>
  const at = data.columns.findIndex((c) => c.name === 'n')
  const rows = data.rows.map((r) => [r[at ? 0 : 1] as Literal, Number(r[at])] as const).filter(([v]) => v !== null && typeof v !== 'object')
  if (!rows.length) return <p className="facet-note">No values in this time range.</p>
  const most = rows[0]![1]
  return (
    <ul className="facet-values">
      {rows.slice(0, 8).map(([v, n]) => (
        <li key={String(v)}>
          <Value field={field.name} value={v} className="facet-value">
            <span className="facet-text">{String(v)}</span>
            <span className="num">{count(n)}</span>
            <i style={{ width: `${(n / most) * 100}%` }} />
          </Value>
        </li>
      ))}
      {rows.length > 8 && <li className="facet-note">and more</li>}
    </ul>
  )
}
