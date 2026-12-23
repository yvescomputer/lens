import { useState } from 'react'
import { parseRange, PRESETS, rangeLabel, type Range } from '../lib/time'
import { Field, Popover, useClosePopover } from '../ui'

export function TimePicker({ value, onChange }: { value: Range; onChange: (r: Range) => void }) {
  return (
    <Popover button={<><ClockIcon />{rangeLabel(value)}</>} label={`Time range: ${rangeLabel(value)}`} align="right" panelClass="popover time-picker" buttonClass="btn time-button">
      <Choices value={value} onChange={onChange} />
    </Popover>
  )
}

function Choices({ value, onChange }: { value: Range; onChange: (r: Range) => void }) {
  const close = useClosePopover()
  const [text, setText] = useState('')
  const parsed = text.trim() ? parseRange(text) : undefined
  const pick = (r: Range) => {
    close()
    onChange(r)
  }
  return (
    <>
      <form
        onSubmit={(e) => {
          e.preventDefault()
          if (parsed) pick(parsed)
        }}
      >
        <Field
          label="Any range"
          placeholder="45m, or 14:00 to 14:30"
          value={text}
          onChange={(e) => setText(e.target.value)}
          autoComplete="off"
          help={parsed ? `${rangeLabel(parsed)}. Press Enter.` : 'Also: yesterday, 2 days, 2026-01-31 08:00 to 09:15'}
          problem={text.trim().length > 3 && !parsed ? 'Write for example 45m or 14:00 to 14:30' : undefined}
        />
      </form>
      <div className="menu">
        {PRESETS.map(([rel, name]) => (
          <button key={rel} type="button" className="menu-item" aria-selected={'rel' in value && value.rel === rel} onClick={() => pick({ rel })}>
            <span>{name}</span><span className="dim">{rel}</span>
          </button>
        ))}
      </div>
    </>
  )
}

const ClockIcon = () => (
  <svg width="14" height="14" viewBox="0 0 14 14" fill="none" stroke="currentColor" strokeWidth="1.5" aria-hidden="true">
    <circle cx="7" cy="7" r="5.75" />
    <path d="M7 3.8V7l2.2 1.6" />
  </svg>
)
