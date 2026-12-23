import { useCallback, useEffect, useRef, useState } from 'react'
import { toEvents, type ApiError, type LogEvent, type LogSource, type QueryResult } from '../api'
import { asError } from '../lib/hooks'
import { toRequest, type Range } from '../lib/time'
import { append, filterOf, hasStage, isAggregate, eventsOf, source as datasetOf } from '../lql/edit'

const PAGE = 1000
export const MAX_ROWS = 50_000

export interface Logs {
  /** Newest first unless the query sorts. Undefined when rows are not events. */
  events: LogEvent[]
  result: QueryResult | undefined
  /** Set when the query keeps rows but changes their columns, for example with project. */
  reshaped: boolean
  loading: boolean
  more: boolean
  error: ApiError | undefined
  loadMore: () => void
  /** Live events held back while the reader is looking at older rows. */
  waiting: number
  flush: () => void
  liveState: 'off' | 'connecting' | 'on' | 'retrying'
}

const NONE: LogEvent[] = []

/** Pages of events for a query, plus live tail on top. */
export function useLogs(source: LogSource, q: string, range: Range, live: boolean, hold: boolean, turn: number): Logs {
  const [state, setState] = useState<{ events: LogEvent[]; result?: QueryResult; reshaped: boolean; loading: boolean; more: boolean; error?: ApiError }>({ events: NONE, reshaped: false, loading: true, more: false })
  const [waiting, setWaiting] = useState<LogEvent[]>(NONE)
  const [liveState, setLiveState] = useState<Logs['liveState']>('off')
  const ids = useRef(new Set<string>())
  const paging = useRef<AbortController | undefined>(undefined)
  const rangeKey = JSON.stringify(range)

  const base = isAggregate(q) ? eventsOf(q) : q
  // Pages walk back in time, which only works when nothing else orders or cuts the rows.
  const paged = !!q && !hasStage(q, 'sort', 'order', 'top', 'take', 'limit')
  const text = paged || isAggregate(q) ? append(base, 'sort by _time desc') : base

  useEffect(() => {
    if (!q) return
    const abort = new AbortController()
    paging.current?.abort()
    paging.current = undefined
    setState((s) => ({ ...s, loading: true, error: undefined }))
    source.query({ query: text, ...toRequest(range), limit: PAGE }, abort.signal).then(
      (result) => {
        if (abort.signal.aborted) return
        const events = toEvents(result)
        ids.current = new Set(events?.map((e) => e._id))
        setWaiting(NONE)
        setState({ events: events ?? NONE, result, reshaped: !events, loading: false, more: result.truncated && !!events })
      },
      (e: unknown) => abort.signal.aborted || setState((s) => ({ ...s, loading: false, more: false, error: asError(e) })),
    )
    return () => abort.abort()
  }, [source, text, rangeKey, turn])

  const loadMore = useCallback(() => {
    setState((s) => {
      const oldest = s.events.at(-1)
      if (paging.current || !s.more || !oldest || !s.result || s.events.length >= MAX_ROWS) return s
      const abort = (paging.current = new AbortController())
      const done = (update: (s: typeof state) => typeof state) => {
        if (abort.signal.aborted) return
        paging.current = undefined
        setState(update)
      }
      const limit = paged ? PAGE : Math.min(MAX_ROWS, s.events.length * 4)
      const window = paged
        // The end is exclusive and several events can share a millisecond, so overlap by one and drop repeats.
        ? { start: s.result.start, end: new Date(Date.parse(oldest._time) + 1).toISOString() }
        : { start: s.result.start, end: s.result.end }
      source.query({ query: text, ...window, limit }, abort.signal).then(
        (r) => done((now) => {
          const fresh = (toEvents(r) ?? []).filter((e) => !ids.current.has(e._id))
          fresh.forEach((e) => ids.current.add(e._id))
          return { ...now, events: [...now.events, ...fresh], more: r.truncated && fresh.length > 0 }
        }),
        (e: unknown) => done((now) => ({ ...now, more: false, error: asError(e) })),
      )
      return s
    })
  }, [source, text, paged])

  const add = useCallback((fresh: LogEvent[]) => {
    setState((s) => ({ ...s, events: [...fresh.toReversed(), ...s.events].slice(0, MAX_ROWS) }))
  }, [])

  const held = useRef(hold)
  held.current = hold
  const filter = filterOf(q)
  const dataset = datasetOf(q)
  useEffect(() => {
    if (!live || !dataset) {
      setLiveState('off')
      return
    }
    const abort = new AbortController()
    let queue: LogEvent[] = []
    // A busy dataset sends hundreds of events a second; the screen needs four updates.
    const timer = setInterval(() => {
      if (!queue.length) return
      const batch = queue
      queue = []
      if (held.current) setWaiting((w) => [...w, ...batch].slice(-MAX_ROWS))
      else add(batch)
    }, 250)
    const listen = async () => {
      for (let wait = 1000; !abort.signal.aborted; wait = Math.min(wait * 2, 15_000)) {
        setLiveState((s) => (s === 'off' ? 'connecting' : 'retrying'))
        try {
          await source.tail(dataset, filter, (e) => {
            if (ids.current.has(e._id)) return
            ids.current.add(e._id)
            queue.push(e)
          }, abort.signal, () => {
            wait = 1000
            setLiveState('on')
          })
        } catch (e) {
          if (abort.signal.aborted) return
          const err = asError(e)
          if (err.status >= 400 && err.status < 500 && err.status !== 429) {
            setState((s) => ({ ...s, error: err }))
            setLiveState('off')
            return
          }
        }
        await new Promise((r) => setTimeout(r, wait))
      }
    }
    void listen()
    return () => {
      clearInterval(timer)
      abort.abort()
      setLiveState('off')
    }
  }, [source, live, dataset, filter, add])

  const flush = useCallback(() => {
    setWaiting((w) => {
      if (w.length) queueMicrotask(() => add(w))
      return NONE
    })
  }, [add])
  useEffect(() => {
    if (!hold && waiting.length) flush()
  }, [hold, waiting.length, flush])

  return { ...state, result: state.result, error: state.error, loadMore, waiting: waiting.length, flush, liveState }
}
