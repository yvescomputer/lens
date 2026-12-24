import { useSyncExternalStore, type AnchorHTMLAttributes, type MouseEvent } from 'react'

const listeners = new Set<() => void>()
const notify = () => listeners.forEach((l) => l())
addEventListener('popstate', notify)

const subscribe = (l: () => void) => {
  listeners.add(l)
  return () => void listeners.delete(l)
}

/** `path?query` of the current page. */
export const useLocation = () => useSyncExternalStore(subscribe, () => location.pathname + location.search)
export const usePath = () => useSyncExternalStore(subscribe, () => location.pathname)
export const useSearch = () => useSyncExternalStore(subscribe, () => location.search)

/** Goes to the #part of a page as soon as it is there. Pages load after their address has changed. */
export function toPart(tries = 60): void {
  const id = decodeURIComponent(location.hash.slice(1))
  if (!id) return
  const part = document.getElementById(id)
  if (part) part.scrollIntoView()
  else if (tries) setTimeout(() => toPart(tries - 1), 50)
}

export function navigate(to: string, { replace = false, keepScroll = false } = {}): void {
  if (to === location.pathname + location.search + location.hash) return toPart()
  const pathBefore = location.pathname
  history[replace ? 'replaceState' : 'pushState'](null, '', to)
  notify()
  if (location.hash) return toPart()
  if (!keepScroll && location.pathname !== pathBefore) {
    scrollTo(0, 0)
    // Screen readers and the keyboard continue at the new page, not at the clicked link.
    requestAnimationFrame(() => document.getElementById('main')?.focus({ preventScroll: true }))
  }
}

/** Only same-origin paths, so ?next= cannot send anyone elsewhere. */
export function safePath(to: string | null, fallback = '/app'): string {
  if (!to) return fallback
  try {
    const url = new URL(to, location.origin)
    return url.origin === location.origin && to.startsWith('/') && !url.pathname.startsWith('//') ? url.pathname + url.search : fallback
  } catch {
    return fallback
  }
}

type LinkProps = AnchorHTMLAttributes<HTMLAnchorElement> & { href: string }

export function A({ onClick, ...props }: LinkProps) {
  const go = (e: MouseEvent<HTMLAnchorElement>) => {
    onClick?.(e)
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || props.target) return
    if (!props.href.startsWith('/')) return
    e.preventDefault()
    navigate(props.href)
  }
  return <a {...props} onClick={go} />
}
