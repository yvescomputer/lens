import { useState } from 'react'
import type { Field } from '../api'
import { addCondition, clauses, insertFilterStage, literal, removeClause, type Clause, type Literal } from '../lql/edit'
import { Popover, Select, useClosePopover } from '../ui'

const WORDS: Record<string, string> = {
  '==': 'is', '!=': 'is not', '=~': 'is', '!~': 'is not', in: 'is one of', '!in': 'is none of', contains: 'contains', '!contains': 'does not contain', has: 'has the word', '!has': 'lacks the word',
  startswith: 'starts with', endswith: 'ends with', '>': 'over', '>=': 'at least', '<': 'under', '<=': 'at most', search: 'text',
}
const show = (v: Literal) => (v === null ? 'missing' : String(v))

/** The query's conditions in plain words, each with a way to take it out again. */
export function Filters({ q, fields, run }: { q: string; fields: Field[]; run: (q: string) => void }) {
  return (
    <div className="filters">
      {clauses(q).map((c) => <Chip key={`${c.start}`} c={c} onRemove={() => run(removeClause(q, c))} />)}
      <Popover button="Add filter" buttonClass="btn small quiet" panelClass="popover filter-form">
        <Form fields={fields} onAdd={(text) => run(text.startsWith('search ') ? insertFilterStage(q, text) : addCondition(q, text))} />
      </Popover>
    </div>
  )
}

function Chip({ c, onRemove }: { c: Clause; onRemove: () => void }) {
  const values = c.values.map(show).join(', ')
  const text = c.values[0] === null ? (c.op === '==' ? 'is missing' : 'exists') : `${WORDS[c.op] ?? c.op} `
  const label = `${c.field} ${text}${c.values[0] === null ? '' : values}`
  return (
    <span className="chip" title={label}>
      <span className="chip-text">{c.field && <span className="dim">{c.field} </span>}{c.op === 'search' ? <span className="dim">text </span> : <span className="dim">{text}</span>}{c.values[0] !== null && <b>{values}</b>}</span>
      <button type="button" aria-label={`Remove filter: ${label}`} onClick={onRemove}>×</button>
    </span>
  )
}

const OPS: [string, string][] = [
  ['==', 'is'], ['!=', 'is not'], ['contains', 'contains'], ['!contains', 'does not contain'], ['startswith', 'starts with'], ['>', 'over'], ['<', 'under'], ['exists', 'exists'], ['missing', 'is missing'],
]

function Form({ fields, onAdd }: { fields: Field[]; onAdd: (condition: string) => void }) {
  const close = useClosePopover()
  const [field, setField] = useState('')
  const [op, setOp] = useState('contains')
  const [value, setValue] = useState('')
  const info = fields.find((f) => f.name === field)
  const examples = field === 'level' ? ['error', 'warn', 'info', 'debug'] : (info?.examples ?? [])
  const bare = op === 'exists' || op === 'missing'
  const pickField = (name: string) => {
    setField(name)
    const next = fields.find((f) => f.name === name)
    setOp(!name || name === 'message' ? 'contains' : next && (next.type === 'long' || next.type === 'real') && next.count > 0 && !/status|code/.test(name) ? '>' : '==')
  }
  const typed: Literal = info && ['long', 'real'].includes(info.type) && value.trim() !== '' && !Number.isNaN(Number(value)) ? Number(value) : value === 'true' || value === 'false' ? value === 'true' : value
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault()
        if (!bare && value === '') return
        close()
        onAdd(!field ? `search ${literal(value)}` : bare ? `${op === 'exists' ? 'isnotnull' : 'isnull'}(${field})` : `${field} ${op} ${op.includes('contains') || op === 'startswith' ? literal(value) : literal(typed)}`)
      }}
    >
      <Select label="Field" value={field} onChange={(e) => pickField(e.target.value)} options={[['', 'Any field'], ...fields.filter((f) => f.type !== 'dynamic' && !['_id', '_time'].includes(f.name)).map((f): [string, string] => [f.name, f.name])]} />
      {field && <Select label="Condition" value={op} onChange={(e) => setOp(e.target.value)} options={OPS} />}
      {!bare && (
        <div className="field">
          <label htmlFor="filter-value">{field ? 'Value' : 'Text'}</label>
          <input id="filter-value" className="input" list="filter-values" value={value} onChange={(e) => setValue(e.target.value)} autoCapitalize="none" autoComplete="off" />
          <datalist id="filter-values">{examples.map((x) => <option key={x} value={x} />)}</datalist>
        </div>
      )}
      <button className="btn primary" disabled={!bare && value === ''}>Add</button>
    </form>
  )
}
