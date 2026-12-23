import {
  createContext, useContext, useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore,
  type ComponentProps, type FormEvent, type KeyboardEvent, type ReactNode, type RefObject,
} from 'react'
import type { ApiError } from '../api'
import { A } from '../router'

/* Toasts */
let toasts: { id: number; text: string }[] = []
let nextToast = 0
const toastListeners = new Set<() => void>()
const setToasts = (next: typeof toasts) => {
  toasts = next
  toastListeners.forEach((l) => l())
}
export function toast(text: string): void {
  const id = nextToast++
  setToasts([...toasts.slice(-2), { id, text }])
  setTimeout(() => setToasts(toasts.filter((t) => t.id !== id)), 2600)
}
export function Toasts() {
  const list = useSyncExternalStore(
    (l) => (toastListeners.add(l), () => void toastListeners.delete(l)),
    () => toasts,
  )
  return (
    <div className="toasts" role="status" aria-live="polite">
      {list.map((t) => (
        <div className="toast" key={t.id}>{t.text}</div>
      ))}
    </div>
  )
}

export async function copy(text: string, said = 'Copied'): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    toast(said)
  } catch {
    toast('The browser blocked the clipboard. Select the text and copy it.')
  }
}

export function CopyButton({ text, label = 'Copy', className = 'btn small' }: { text: string; label?: string; className?: string }) {
  const [done, setDone] = useState(false)
  useEffect(() => {
    if (!done) return
    const t = setTimeout(() => setDone(false), 1600)
    return () => clearTimeout(t)
  }, [done])
  return (
    <button
      type="button"
      className={className}
      onClick={() => navigator.clipboard.writeText(text).then(() => setDone(true), () => toast('The browser blocked the clipboard. Select the text and copy it.'))}
    >
      <span aria-live="polite">{done ? 'Copied' : label}</span>
    </button>
  )
}

export function Code({ children, label, copyable = true }: { children: string; label?: string; copyable?: boolean }) {
  return (
    <div className={copyable ? 'code has-copy' : 'code'}>
      <pre tabIndex={0} aria-label={label}><code>{children}</code></pre>
      {copyable && <CopyButton text={children} />}
    </div>
  )
}

/* Messages */
/** Server messages mark names and values with backticks. */
export const ticked = (text: string) => text.split('`').map((part, i) => (i % 2 ? <code key={i}>{part}</code> : part))

export function Problem({ error, children }: { error?: ApiError; children?: ReactNode }) {
  if (!error) return null
  return (
    <div className="notice bad" role="alert">
      {ticked(error.message)} {error.hint && <span className="hint">{ticked(error.hint)}</span>}
      {children}
    </div>
  )
}

/** What the server noticed about a query that ran, such as a field name that no event has. */
export function Warnings({ of }: { of?: string[] }) {
  return of?.length ? <div className="notice" role="status">{of.map((w) => <p key={w}>{ticked(w)}</p>)}</div> : null
}

/* Form pieces */
type FieldProps = Omit<ComponentProps<'input'>, 'children'> & { label: string; help?: ReactNode; problem?: string }

export function Field({ label, help, problem, id, className = '', ...input }: FieldProps) {
  const auto = useId()
  const key = id ?? auto
  const describedBy = help || problem ? `${key}-help` : undefined
  return (
    <div className="field">
      <label htmlFor={key}>{label}</label>
      <input id={key} className={`input ${className}`} aria-invalid={problem ? true : undefined} aria-describedby={describedBy} {...input} />
      {(help || problem) && (
        <div id={describedBy} className={problem ? 'help error-text' : 'help'}>{problem ?? help}</div>
      )}
    </div>
  )
}

export function Select({ label, options, hideLabel, className = '', ...rest }: Omit<ComponentProps<'select'>, 'children'> & { label: string; options: (string | [string, string])[]; hideLabel?: boolean }) {
  const id = useId()
  const select = (
    <select id={id} className={`select ${className}`} aria-label={hideLabel ? label : undefined} {...rest}>
      {options.map((o) => {
        const [value, text] = typeof o === 'string' ? [o, o] : o
        return <option key={value} value={value}>{text}</option>
      })}
    </select>
  )
  if (hideLabel) return select
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      {select}
    </div>
  )
}

export const onSubmit = (run: (data: Record<string, string>) => unknown) => (e: FormEvent<HTMLFormElement>) => {
  e.preventDefault()
  void run(Object.fromEntries([...new FormData(e.currentTarget)].map(([k, v]) => [k, String(v)])))
}

/* Dialog on the native element: focus trap, Escape and inert background come with it */
export function Dialog({ title, onClose, children, wide }: { title: string; onClose: () => void; children: ReactNode; wide?: boolean }) {
  const ref = useRef<HTMLDialogElement>(null)
  const id = useId()
  useEffect(() => {
    const d = ref.current!
    if (!d.open) d.showModal()
    // The browser would start at the Close button.
    d.querySelector<HTMLElement>('.dialog-body :is(input:not([type=hidden], [type=checkbox]), textarea, select)')?.focus()
    return () => d.close()
  }, [])
  return (
    <dialog
      ref={ref}
      className={wide ? 'wide' : undefined}
      aria-labelledby={id}
      onCancel={(e) => {
        // `cancel` also bubbles up from file inputs.
        if (e.target !== ref.current) return
        e.preventDefault()
        onClose()
      }}
      onMouseDown={(e) => e.target === ref.current && onClose()}
    >
      <div className="dialog-head">
        <h2 id={id}>{title}</h2>
        <button type="button" className="btn quiet small" onClick={onClose}>Close</button>
      </div>
      <div className="dialog-body">{children}</div>
    </dialog>
  )
}

/* Popover with menu keys */
const PopoverContext = createContext<() => void>(() => {})
export const useClosePopover = () => useContext(PopoverContext)

export function Popover({ button, label, buttonClass = 'btn', align = 'left', children, panelClass = 'popover menu', open: controlled, onOpen }: {
  button: ReactNode
  label?: string
  buttonClass?: string
  align?: 'left' | 'right'
  children: ReactNode
  panelClass?: string
  open?: boolean
  onOpen?: (open: boolean) => void
}) {
  const [own, setOwn] = useState(false)
  const open = controlled ?? own
  const setOpen = (v: boolean) => (onOpen ? onOpen(v) : setOwn(v))
  const root = useRef<HTMLDivElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const id = useId()
  const close = () => {
    setOpen(false)
    trigger.current?.focus()
  }
  useDismiss(root, open, () => setOpen(false))
  const panel = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    if (!open) return
    const el = panel.current!
    // The top layer keeps the panel above dialogs and out of any scroll container's clipping.
    el.showPopover()
    const place = () => {
      const t = trigger.current!.getBoundingClientRect()
      const { offsetWidth: w, offsetHeight: h } = el
      const x = align === 'right' ? t.right - w : t.left
      const below = t.bottom + 4 + h <= innerHeight - 8 || t.top < innerHeight - t.bottom
      el.style.left = `${Math.max(8, Math.min(x, innerWidth - w - 8))}px`
      el.style.top = below ? `${t.bottom + 4}px` : `${Math.max(8, t.top - 4 - h)}px`
      el.style.maxHeight = `${(below ? innerHeight - t.bottom : t.top) - 12}px`
    }
    place()
    el.querySelector<HTMLElement>('input, button, a, select')?.focus({ preventScroll: true })
    addEventListener('resize', place)
    addEventListener('scroll', place, true)
    return () => {
      removeEventListener('resize', place)
      removeEventListener('scroll', place, true)
    }
  }, [open, align])
  return (
    <div
      className="popover-anchor"
      ref={root}
      onKeyDown={(e) => {
        if (!open) return
        if (e.key === 'Escape') {
          e.stopPropagation()
          e.preventDefault()
          close()
        }
        arrowKeys(e)
      }}
    >
      <button ref={trigger} type="button" className={buttonClass} aria-expanded={open} aria-controls={open ? id : undefined} aria-label={label} onClick={() => setOpen(!open)}>
        {button}
      </button>
      {open && (
        <div id={id} ref={panel} popover="manual" className={panelClass}>
          <PopoverContext value={close}>{children}</PopoverContext>
        </div>
      )}
    </div>
  )
}

export function MenuItem({ children, onPick, href, hint }: { children: ReactNode; onPick?: () => void; href?: string; hint?: ReactNode }) {
  const close = useClosePopover()
  const inside = (
    <>
      <span>{children}</span>
      {hint && <span className="dim">{hint}</span>}
    </>
  )
  if (href) return <A className="menu-item" href={href} onClick={close}>{inside}</A>
  return (
    <button type="button" className="menu-item" onClick={() => { close(); onPick?.() }}>
      {inside}
    </button>
  )
}

/** Up and down move between the focusable children of a menu. */
export function arrowKeys(e: KeyboardEvent<HTMLElement>): void {
  if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return
  if (e.target instanceof HTMLSelectElement || (e.target instanceof HTMLInputElement && e.target.type === 'number')) return
  const all = [...e.currentTarget.querySelectorAll<HTMLElement>('.menu-item, .popover input')]
  const i = all.indexOf(document.activeElement as HTMLElement)
  const next = all[(i + (e.key === 'ArrowDown' ? 1 : -1) + all.length) % all.length]
  if (next) {
    e.preventDefault()
    next.focus()
  }
}

export function useDismiss(ref: RefObject<HTMLElement | null>, active: boolean, close: () => void): void {
  const latest = useRef(close)
  latest.current = close
  useEffect(() => {
    if (!active) return
    const on = (e: Event) => ref.current?.contains(e.target as Node) || latest.current()
    document.addEventListener('pointerdown', on)
    document.addEventListener('focusin', on)
    return () => {
      document.removeEventListener('pointerdown', on)
      document.removeEventListener('focusin', on)
    }
  }, [active, ref])
}

/* Tabs with roving focus */
export function Tabs<T extends string>({ label, value, options, onChange, className = 'tabs' }: { label: string; value: T; options: [T, ReactNode][]; onChange: (v: T) => void; className?: string }) {
  return (
    <div
      className={className}
      role="tablist"
      aria-label={label}
      onKeyDown={(e) => {
        const d = e.key === 'ArrowRight' ? 1 : e.key === 'ArrowLeft' ? -1 : 0
        if (!d) return
        e.preventDefault()
        const i = options.findIndex(([v]) => v === value)
        const next = (i + d + options.length) % options.length
        onChange(options[next]![0])
        ;(e.currentTarget.children[next] as HTMLElement).focus()
      }}
    >
      {options.map(([v, text]) => (
        <button key={v} type="button" role="tab" aria-selected={v === value} tabIndex={v === value ? 0 : -1} onClick={() => onChange(v)}>{text}</button>
      ))}
    </div>
  )
}

export function Confirm({ title, children, word, action, danger = true, onConfirm, onClose, error, busy }: {
  title: string
  children: ReactNode
  /** Must be typed exactly before the button works. */
  word?: string
  action: string
  danger?: boolean
  onConfirm: () => void
  onClose: () => void
  error?: ApiError
  busy?: boolean
}) {
  const [typed, setTyped] = useState('')
  const ready = !word || typed === word
  return (
    <Dialog title={title} onClose={onClose}>
      <form className="dialog-form" onSubmit={(e) => { e.preventDefault(); if (ready && !busy) onConfirm() }}>
        <div>{children}</div>
        {word && <Field label={`Type ${word} to confirm`} value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" autoCapitalize="none" spellCheck={false} autoFocus />}
        <Problem error={error} />
        <div className="actions end">
          <button type="button" className="btn" onClick={onClose}>Cancel</button>
          <button className={danger ? 'btn danger' : 'btn primary'} disabled={!ready || busy}>{action}</button>
        </div>
      </form>
    </Dialog>
  )
}
