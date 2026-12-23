import { createContext, useContext, type ReactNode } from 'react'
import { addCondition, toggleValue, valueState, type Literal } from '../lql/edit'
import { copy, MenuItem, Popover } from '../ui'

/** The query being shown and how to replace it. Every clickable value on the page edits it. */
export interface QueryContext {
  q: string
  run: (q: string) => void
}
export const QueryEdit = createContext<QueryContext>({ q: '', run: () => {} })

export const printValue = (v: unknown) => (typeof v === 'string' ? v : JSON.stringify(v))

/** A value that opens the include / exclude menu. */
export function Value({ field, value, children, className = 'value' }: { field: string; value: Literal; children?: ReactNode; className?: string }) {
  const { q, run } = useContext(QueryEdit)
  const state = valueState(q, field, value)
  const text = value === null ? '(none)' : printValue(value)
  const long = text.length > 60 ? `${text.slice(0, 60)}…` : text
  const isTime = typeof value === 'string' && /^\d{4}-\d\d-\d\dT[\d:.]+Z$/.test(value)
  return (
    <Popover
      button={children ?? (text || '""')}
      label={`${field}: ${long}. Filter or copy`}
      buttonClass={`${className} ${state ?? ''}`}
      panelClass="popover menu value-menu"
    >
      <MenuItem onPick={() => run(toggleValue(q, field, value, true))}>{state === 'in' ? 'Stop filtering by this' : 'Show only this'}</MenuItem>
      <MenuItem onPick={() => run(toggleValue(q, field, value, false))}>{state === 'out' ? 'Stop hiding this' : 'Hide this'}</MenuItem>
      {typeof value === 'number' && <MenuItem onPick={() => run(addCondition(q, `${field} >= ${value}`))}>Show this and higher</MenuItem>}
      {isTime && <MenuItem onPick={() => run(addCondition(q, `${field} <= datetime("${value}")`))}>Show this and earlier</MenuItem>}
      <hr />
      <MenuItem onPick={() => copy(text)}>Copy value</MenuItem>
      <MenuItem onPick={() => copy(field)}>Copy field name</MenuItem>
    </Popover>
  )
}
