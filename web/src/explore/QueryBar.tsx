import { useEffect, useId, useImperativeHandle, useMemo, useRef, useState, type KeyboardEvent, type Ref } from 'react'
import { flushSync } from 'react-dom'
import type { ApiError, Field } from '../api'
import { useMedia } from '../lib/hooks'
import { applyCompletion, complete, type Completion, type Completions } from '../lql/complete'
import { normalize, source, sourceText } from '../lql/edit'
import { highlight, lex } from '../lql/lex'
import { OPERATORS } from '../lql/reference'
import './query.css'

export interface QueryBarHandle {
  focus: () => void
}

interface Props {
  value: string
  dataset: string
  datasets: string[]
  fields: Field[]
  /** Gets a complete query, whatever was typed. */
  onRun: (query: string) => void
  /** Called on every keystroke with the complete query, for forms that save without running. */
  onDraft?: (query: string) => void
  error?: ApiError
  label?: string
  ref?: Ref<QueryBarHandle>
}

const STAGES = OPERATORS.map((o) => o.name)

/**
 * Completions for what is on screen. The source is hidden while it stands alone, and people
 * start with a bare condition, so the completer sees the query that Enter would make of it.
 */
function completionsFor(text: string, cursor: number, dataset: string, datasets: string[], fields: Field[]): Completions {
  const first = lex(text).find((t) => t.kind !== 'space')
  if (first && (first.text === '[' || first.text === '|' || text.includes('|'))) {
    if (first.text !== '|') return complete(text, cursor, datasets, fields)
  }
  const word = first?.text ?? ''
  const typingFirst = !first || cursor <= first.end
  const shift = (head: string): Completions => {
    const c = complete(head + text, head.length + cursor, datasets, fields)
    return { ...c, from: c.from - head.length, to: c.to - head.length }
  }
  const head = sourceText(dataset) + ' '
  if (first?.text === '|') return shift(head)
  const asStage = shift(`${head}| `)
  if (!typingFirst && STAGES.includes(word)) return asStage
  const asFilter = shift(`${head}| where `)
  if (!typingFirst) return asFilter
  const fieldsOnly = asFilter.items.filter((i) => i.kind === 'field')
  return { ...asFilter, items: [...fieldsOnly.slice(0, word ? 40 : 12), ...asStage.items.slice(0, 8)] }
}

export function QueryBar({ value, dataset, datasets, fields, onRun, onDraft, error, label = 'Query', ref }: Props) {
  const bare = value === '' || value === sourceText(dataset)
  const shown = bare ? '' : value
  const [draft, setDraft] = useState(shown)
  const [cursor, setCursor] = useState(shown.length)
  const [open, setOpen] = useState(false)
  const [picked, setPicked] = useState(-1)
  const area = useRef<HTMLTextAreaElement>(null)
  const list = useRef<HTMLUListElement>(null)
  const caret = useRef<HTMLSpanElement>(null)
  const id = useId()
  const phone = useMedia('(max-width: 760px)')

  useEffect(() => setDraft(shown), [shown])
  useImperativeHandle(ref, () => ({
    focus: () => {
      area.current!.focus()
      area.current!.setSelectionRange(draft.length, draft.length)
    },
  }))

  const found = useMemo(
    () => (open ? completionsFor(draft, cursor, dataset, datasets, fields) : undefined),
    [open, draft, cursor, dataset, datasets, fields],
  )
  const items = found?.items ?? []
  const listed = open && items.length > 0

  const change = (text: string, at: number, keepOpen = true) => {
    setDraft(text)
    setCursor(at)
    setPicked(-1)
    setOpen(keepOpen)
    onDraft?.(normalize(text, dataset))
  }
  const accept = (item: Completion) => {
    const next = applyCompletion(draft, found!, item)
    // A field or a value is usually followed by more.
    const space = item.kind === 'field' && next.cursor === next.text.length ? ' ' : ''
    const at = next.cursor + space.length
    // Rendered at once: with the caret set a frame later, the next keys of a fast typist land in the wrong place.
    flushSync(() => change(next.text + space, at))
    area.current!.focus()
    area.current!.setSelectionRange(at, at)
  }
  const run = () => {
    setOpen(false)
    onRun(normalize(draft, dataset))
  }

  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.nativeEvent.isComposing) return
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault()
      if (listed && picked >= 0) accept(items[picked]!)
      else run()
    } else if (e.key === 'Tab' && listed && !e.shiftKey && draft) {
      e.preventDefault()
      accept(items[Math.max(0, picked)]!)
    } else if (e.key === 'Escape') {
      e.stopPropagation()
      if (listed) setOpen(false)
      else area.current!.blur()
    } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      if (!listed) {
        if (e.key === 'ArrowDown' && !draft.slice(cursor).includes('\n')) setOpen(true)
        return
      }
      e.preventDefault()
      const next = (picked + (e.key === 'ArrowDown' ? 1 : -1) + items.length + (picked < 0 && e.key === 'ArrowUp' ? 1 : 0)) % items.length
      setPicked(next)
      list.current?.children[next]?.scrollIntoView({ block: 'nearest' })
    } else if (e.key === ' ' && e.ctrlKey) {
      e.preventDefault()
      setOpen(true)
    }
  }

  // The server counts bytes of the complete query; the editor may show a shorter text.
  const spot = error?.position === undefined || draft !== shown || bare ? undefined : new TextDecoder().decode(new TextEncoder().encode(value).slice(0, error.position)).length
  const spans = useMemo(() => highlight(draft), [draft])
  let offset = 0

  return (
    <div className="qbar" onBlur={(e) => !e.currentTarget.contains(e.relatedTarget) && setOpen(false)}>
      <div className="qbar-text">
        <pre className="lql" aria-hidden="true">
          {spans.map((s, i) => {
            const start = offset
            offset += s.text.length
            const wrong = spot !== undefined && start <= spot && spot < offset
            const at = listed && found!.from >= start && found!.from < offset ? found!.from - start : -1
            return (
              <span key={i} className={wrong ? `${s.cls} wrong` : s.cls}>
                {at >= 0 ? <>{s.text.slice(0, at)}<span ref={caret} />{s.text.slice(at)}</> : s.text}
              </span>
            )
          })}
          {listed && found!.from >= draft.length && <span ref={caret} />}
          {'\n'}
        </pre>
        <textarea
          ref={area}
          value={draft}
          rows={1}
          placeholder={phone ? 'Search, or level == "error"' : 'Search text, or filter: level == "error"'}
          aria-label={label}
          aria-invalid={error ? true : undefined}
          role="combobox"
          aria-expanded={listed}
          aria-controls={listed ? id : undefined}
          aria-activedescendant={listed && picked >= 0 ? `${id}-${picked}` : undefined}
          aria-autocomplete="list"
          autoCapitalize="none"
          autoCorrect="off"
          autoComplete="off"
          spellCheck={false}
          enterKeyHint="search"
          onChange={(e) => change(e.target.value, e.target.selectionStart)}
          onSelect={(e) => setCursor(e.currentTarget.selectionStart)}
          onMouseDown={() => document.activeElement === area.current && !draft && setOpen(true)}
          onKeyDown={onKeyDown}
        />
      </div>
      {listed && <Popup key={found!.from} anchor={caret}>
        <ul ref={list} id={id} role="listbox" aria-label="Suggestions">
          {items.map((c, i) => (
            <li
              key={`${c.kind}${c.label}`}
              id={`${id}-${i}`}
              role="option"
              aria-selected={i === picked}
              onMouseDown={(e) => {
                e.preventDefault()
                accept(c)
              }}
            >
              <span>{c.label}</span>
              <small>{c.detail}</small>
            </li>
          ))}
        </ul>
        <p className="qbar-keys"><kbd>Tab</kbd> insert <kbd>Enter</kbd> run <kbd>Shift Enter</kbd> new line</p>
      </Popup>}
    </div>
  )
}

/** Sits under the word being typed, and stays on screen. */
function Popup({ anchor, children }: { anchor: { current: HTMLElement | null }; children: React.ReactNode }) {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const at = anchor.current
    const el = ref.current!
    const box = el.offsetParent!.getBoundingClientRect()
    const r = at?.getBoundingClientRect()
    if (!r) return
    el.style.left = `${Math.max(8 - box.left, Math.min(r.left - box.left - 10, innerWidth - box.left - el.offsetWidth - 8))}px`
    el.style.top = `${r.bottom - box.top + 6}px`
  }, [anchor])
  return <div ref={ref} className="qbar-popup">{children}</div>
}

export const isBare = (q: string) => q === sourceText(source(q))
