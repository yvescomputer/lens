import { useCallback, useEffect, useRef, useState, type RefObject } from 'react'
import { ApiError } from '../api'

export interface Loaded<T> {
  data: T | undefined
  error: ApiError | undefined
  loading: boolean
  reload: () => void
  set: (update: (old: T | undefined) => T | undefined) => void
}

export const asError = (e: unknown): ApiError =>
  e instanceof ApiError ? e : new ApiError(0, 'internal', e instanceof Error ? e.message : String(e), 'Reload the page. If it happens again, please open an issue.')

/** Loads on mount and whenever `key` changes. Old data stays visible while new data loads. `null` waits. */
export function useLoad<T>(key: string | null, load: (signal: AbortSignal) => Promise<T>): Loaded<T> {
  const [state, setState] = useState<{ data?: T; error?: ApiError; loading: boolean }>({ loading: key !== null })
  const [turn, setTurn] = useState(0)
  const latest = useRef(load)
  latest.current = load
  useEffect(() => {
    if (key === null) return
    const abort = new AbortController()
    setState((s) => ({ ...s, loading: true }))
    latest.current(abort.signal).then(
      (data) => abort.signal.aborted || setState({ data, loading: false }),
      (e: unknown) => abort.signal.aborted || setState((s) => ({ data: s.data, error: asError(e), loading: false })),
    )
    return () => abort.abort()
  }, [key, turn])
  return {
    data: state.data,
    error: state.error,
    loading: state.loading,
    reload: useCallback(() => setTurn((t) => t + 1), []),
    set: useCallback((update) => setState((s) => ({ ...s, data: update(s.data) })), []),
  }
}

/** Wraps a write: tracks the pending flag and keeps the error for display. */
export function useAction<A extends unknown[]>(run: (...args: A) => Promise<unknown>) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<ApiError>()
  const go = async (...args: A): Promise<boolean> => {
    setBusy(true)
    setError(undefined)
    try {
      await run(...args)
      return true
    } catch (e) {
      setError(asError(e))
      return false
    } finally {
      setBusy(false)
    }
  }
  return { go, busy, error, clear: () => setError(undefined) }
}

export function useSize<T extends HTMLElement>(): [RefObject<T | null>, number] {
  const ref = useRef<T>(null)
  const [width, setWidth] = useState(0)
  useEffect(() => {
    if (!ref.current) return
    const o = new ResizeObserver(([e]) => setWidth(Math.round(e!.contentRect.width)))
    o.observe(ref.current)
    return () => o.disconnect()
  }, [])
  return [ref, width]
}

export function useMedia(query: string): boolean {
  const [on, setOn] = useState(() => matchMedia(query).matches)
  useEffect(() => {
    const m = matchMedia(query)
    const change = () => setOn(m.matches)
    change()
    m.addEventListener('change', change)
    return () => m.removeEventListener('change', change)
  }, [query])
  return on
}

export function useTitle(title: string): void {
  useEffect(() => {
    document.title = title === 'Lens' ? title : `${title} · Lens`
  }, [title])
}

export function useInterval(fn: () => void, ms: number | null): void {
  const latest = useRef(fn)
  latest.current = fn
  useEffect(() => {
    if (ms === null) return
    const t = setInterval(() => document.hidden || latest.current(), ms)
    return () => clearInterval(t)
  }, [ms])
}

const typing = (t: EventTarget | null) => t instanceof HTMLElement && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName))

/** Page-wide shortcuts. Ignored while typing or while a dialog is open. `scope` limits them to an element. */
export function useKeys(keys: Record<string, (e: KeyboardEvent) => void>, scope?: RefObject<HTMLElement | null>): void {
  const latest = useRef(keys)
  latest.current = keys
  useEffect(() => {
    const on = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey || typing(e.target)) return
      if (document.querySelector('dialog[open]')) return
      if (scope && !scope.current?.contains(e.target as Node)) return
      const run = latest.current[e.key]
      if (!run) return
      // Enter and space belong to whatever button has the focus.
      if ((e.key === 'Enter' || e.key === ' ') && e.target instanceof HTMLElement && e.target.closest('button, a, summary')) return
      e.preventDefault()
      run(e)
    }
    addEventListener('keydown', on)
    return () => removeEventListener('keydown', on)
  }, [scope])
}
