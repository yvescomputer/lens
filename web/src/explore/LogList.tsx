import { memo, useEffect, useImperativeHandle, useLayoutEffect, useRef, type ReactNode, type Ref } from 'react'
import { useVirtualizer } from '@tanstack/react-virtual'
import type { LogEvent } from '../api'
import { useMedia } from '../lib/hooks'
import { clock, clockMs, day } from '../lib/time'
import './logs.css'

const HIDDEN = new Set(['kind', 'message', 'stack', 'version', 'parent_span_id'])

/** The first few short attributes, so a closed row already says something beyond its message. */
export function summary(e: LogEvent): [string, string][] {
  const out: [string, string][] = []
  const message = e.message ?? ''
  const walk = (o: object, path: string) => {
    for (const [k, v] of Object.entries(o)) {
      if (out.length >= 6) return
      if (HIDDEN.has(k) || v === null || v === '') continue
      const key = path ? `${path}.${k}` : k
      if (typeof v === 'object') {
        if (!Array.isArray(v)) walk(v, key)
      } else if (String(v).length <= 32 && !(typeof v === 'string' && message.includes(v))) out.push([key, String(v)])
    }
  }
  walk(e.attrs ?? {}, '')
  return out
}

export const levelName = (level?: string) => level || 'none'

interface RowProps {
  event: LogEvent
  index: number
  open: boolean
  cursor: boolean
  first: boolean
  /** The list spans several days, so the time needs its date. */
  dated: boolean
  tall: boolean
  onToggle: (id: string, index: number) => void
}

const Row = memo(function Row({ event: e, index, open, cursor, first, dated, tall, onToggle }: RowProps) {
  return (
    <button
      type="button"
      className={`row-line lv-${levelName(e.level)} ${cursor ? 'cursor' : ''}`}
      data-row={index}
      aria-expanded={open}
      tabIndex={cursor || first ? 0 : -1}
      onClick={() => onToggle(e._id, index)}
    >
      <time dateTime={e._time}>{dated ? `${day(e._time)} ${clock(e._time)}` : tall ? clock(e._time) : clockMs(e._time)}</time>
      <span className={`lvl ${e.level ?? ''}`}>{e.level ?? '-'}</span>
      <span className="row-service">{e.service}</span>
      <span className="row-message">
        {e.message ?? <span className="dim">(no message)</span>}
        {!tall && summary(e).map(([k, v]) => <span key={k} className="row-attr"> {k}=<b>{v}</b></span>)}
      </span>
    </button>
  )
})

export interface LogListHandle {
  /** Moves the cursor by n rows and returns the event under it. */
  move: (n: number) => LogEvent | undefined
  focus: () => void
}

interface Props {
  events: LogEvent[]
  open: string
  cursor: string
  onCursor: (id: string) => void
  onToggle: (id: string) => void
  onEnd: () => void
  /** False while the reader is somewhere below the newest rows. */
  onTop: (atTop: boolean) => void
  detail: (e: LogEvent) => ReactNode
  footer: ReactNode
  ref?: Ref<LogListHandle>
}

export function LogList({ events, open, cursor, onCursor, onToggle, onEnd, onTop, detail, footer, ref }: Props) {
  const scroller = useRef<HTMLDivElement>(null)
  const tall = useMedia('(max-width: 760px)')
  const line = tall ? 50 : 24
  const openAt = open ? events.findIndex((e) => e._id === open) : -1
  const v = useVirtualizer({
    count: events.length + 1,
    getScrollElement: () => scroller.current,
    estimateSize: (i) => (i === events.length ? 56 : i === openAt ? line + 280 : line),
    getItemKey: (i) => events[i]?._id ?? 'end',
    overscan: 12,
  })
  // Closed rows have a fixed height that is known without measuring. Only a change of the layout moves it.
  useLayoutEffect(() => v.measure(), [line, openAt, v])

  const dated = events.length > 0 && day(events[0]!._time) !== day(events.at(-1)!._time)
  const items = v.getVirtualItems()
  const last = items.at(-1)?.index ?? 0
  useEffect(() => {
    if (events.length && last >= events.length - 20) onEnd()
  }, [last, events.length, onEnd])

  const cursorAt = cursor ? events.findIndex((e) => e._id === cursor) : -1
  useImperativeHandle(ref, () => ({
    move: (n) => {
      const next = Math.min(events.length - 1, Math.max(0, cursorAt + (cursorAt < 0 && n < 0 ? 1 : n)))
      const e = events[next]
      if (!e) return
      onCursor(e._id)
      v.scrollToIndex(next, { align: 'auto' })
      return e
    },
    focus: () => scroller.current?.querySelector<HTMLElement>('.row-line[tabindex="0"]')?.focus({ preventScroll: true }),
  }))

  const toggle = useRef<RowProps['onToggle']>(() => {})
  toggle.current = (id) => {
    onCursor(id)
    onToggle(id)
  }
  const stable = useRef<RowProps['onToggle']>((id, i) => toggle.current(id, i))

  return (
    <div
      ref={scroller}
      className="log-scroll"
      onScroll={(e) => onTop(e.currentTarget.scrollTop < line)}
    >
      <div className="log-rows" role="list" aria-label="Events" style={{ height: v.getTotalSize() }}>
        {items.map((item) => {
          const e = events[item.index]
          const place = { transform: `translateY(${item.start}px)` }
          if (!e) return <div key="end" className="row log-end" style={place}>{footer}</div>
          const isOpen = item.index === openAt
          return (
            <div
              key={item.key}
              ref={isOpen ? v.measureElement : undefined}
              data-index={item.index}
              className={isOpen ? 'row open' : 'row'}
              role="listitem"
              aria-posinset={item.index + 1}
              aria-setsize={events.length}
              style={place}
            >
              <Row
                event={e}
                index={item.index}
                open={isOpen}
                cursor={item.index === cursorAt}
                first={cursorAt < 0 && item.index === 0}
                dated={dated}
                tall={tall}
                onToggle={stable.current}
              />
              {isOpen && detail(e)}
            </div>
          )
        })}
      </div>
    </div>
  )
}
