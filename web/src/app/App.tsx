import { lazy, Suspense, useEffect, useRef, useState } from 'react'
import { api, type Dataset } from '../api'
import { Mark } from '../brand'
import { useInterval, useKeys, useLoad } from '../lib/hooks'
import { A, navigate, usePath } from '../router'
import { Dialog, MenuItem, Popover, Problem } from '../ui'
import { ThemePicker } from '../ui/ThemePicker'
import AppExplore from './AppExplore'
import { SessionGate, useSession } from './session'
import './app.css'

const Dashboards = lazy(() => import('./Dashboards'))
const Now = lazy(() => import('./Now'))
const Monitors = lazy(() => import('./Monitors'))
const Datasets = lazy(() => import('./Datasets'))
const Connect = lazy(() => import('./Connect'))
const Settings = lazy(() => import('./Settings'))
const Palette = lazy(() => import('./Palette'))

const NAV = [['now', 'Now'], ['explore', 'Explore'], ['dashboards', 'Dashboards'], ['monitors', 'Monitors'], ['datasets', 'Datasets'], ['connect', 'Connect']] as const

export default function App({ path }: { path: string }) {
  return (
    <SessionGate>
      <Shell path={path} />
    </SessionGate>
  )
}

function Shell({ path }: { path: string }) {
  const [, page = '', id = '', more = ''] = path.split('/')
  const [palette, setPalette] = useState(false)
  const [help, setHelp] = useState(false)
  useCommandK(() => setPalette((p) => !p))
  // Fetched ahead of time, so that no keystroke after Ctrl K is lost.
  useEffect(() => {
    const t = setTimeout(() => void import('./Palette'), 1000)
    return () => clearTimeout(t)
  }, [])
  useKeys({ '?': () => setHelp(true) })
  const monitors = useLoad('monitors', (s) => api.monitors(s))
  useInterval(monitors.reload, 60_000)
  const firing = monitors.data?.filter((m) => m.state === 'firing').length ?? 0

  const nav = (className: string) => (
    <nav className={className} aria-label="Main">
      {NAV.map(([key, name]) => (
        <A key={key} href={`/app/${key}`} aria-current={page === key || (key === 'now' && !page) ? 'page' : undefined}>
          {name}
          {key === 'monitors' && firing > 0 && <span className="nav-count" title={`${firing} firing`}>{firing}<span className="sr"> firing</span></span>}
        </A>
      ))}
    </nav>
  )
  return (
    <div className="app">
      <a className="btn skip" href="#main">Skip to content</a>
      <header className="app-bar">
        <A href="/app/now" className="app-mark" aria-label="Lens"><Mark size={24} /></A>
        {nav('app-nav')}
        <button type="button" className="btn small quiet palette-button" onClick={() => setPalette(true)}>
          <span className="wide-only">Go to </span><kbd>{/Mac|iPhone|iPad/.test(navigator.userAgent) ? '⌘' : 'Ctrl'} K</kbd>
        </button>
        <Account onHelp={() => setHelp(true)} />
      </header>
      <main id="main" tabIndex={-1} className={page === 'explore' ? 'app-main full' : 'app-main'}>
        <Suspense fallback={<p className="sr" role="status">Loading</p>}>
          <Page page={page} id={decodeURIComponent(id)} more={more} />
        </Suspense>
      </main>
      {nav('app-tabs')}
      {palette && <Suspense><Palette onClose={() => setPalette(false)} onHelp={() => setHelp(true)} /></Suspense>}
      {help && <Help onClose={() => setHelp(false)} />}
    </div>
  )
}

function Page({ page, id, more }: { page: string; id: string; more: string }) {
  switch (page) {
    case '': case 'now': return <Start />
    case 'explore': return <AppExplore />
    case 'dashboards': return <Dashboards id={id} />
    case 'monitors': return <Monitors id={id} edit={more === 'edit'} />
    case 'datasets': return <Datasets id={id} />
    case 'connect': return <Connect kind={id} />
    case 'settings': return <Settings page={id} />
  }
  return <p className="page">There is no such page. <A href="/app/explore">Open Explore</A></p>
}

export const hasLogs = (d: Dataset[]) => d.some((x) => (x.stats?.events ?? 0) > 0)

/** A new account goes to the page that gets it to its first log; everyone else sees how things are. */
function Start() {
  const { data, error } = useLoad('start', (s) => api.datasets(s))
  if (error) return <div className="page"><Problem error={error} /></div>
  if (!data) return null
  return hasLogs(data) ? <Now datasets={data} /> : <Redirect to="/app/connect" />
}

function Redirect({ to }: { to: string }) {
  useEffect(() => navigate(to, { replace: true }), [to])
  return null
}

function useCommandK(open: () => void) {
  const latest = useRef(open)
  latest.current = open
  useEffect(() => {
    const on = (e: KeyboardEvent) => {
      if (e.key.toLowerCase() !== 'k' || !(e.metaKey || e.ctrlKey) || e.shiftKey || e.altKey) return
      e.preventDefault()
      latest.current()
    }
    addEventListener('keydown', on)
    return () => removeEventListener('keydown', on)
  }, [])
}

function Account({ onHelp }: { onHelp: () => void }) {
  const { me, org, switchOrg } = useSession()
  usePath()
  const initials = (me.user.name || me.user.email).split(/[\s@.]+/).slice(0, 2).map((w) => w[0]?.toUpperCase()).join('')
  return (
    <Popover button={<span aria-hidden="true">{initials}</span>} label="Account" align="right" buttonClass="avatar" panelClass="popover account">
      <div className="account-who">
        <b>{me.user.name}</b>
        <span className="dim">{me.user.email}</span>
      </div>
      <div className="menu">
        {me.orgs.length > 1 && (
          <>
            {me.orgs.map((o) => <MenuItem key={o.id} onPick={() => switchOrg(o.id)} hint={o.id === org.id ? 'open' : o.role}>{o.name}</MenuItem>)}
            <hr />
          </>
        )}
        <MenuItem href="/app/settings">Settings</MenuItem>
        <MenuItem href="/docs">Docs</MenuItem>
        <MenuItem onPick={onHelp} hint={<kbd>?</kbd>}>Keyboard shortcuts</MenuItem>
        <hr />
        <ThemePicker />
        <hr />
        <MenuItem onPick={() => void api.logout().catch(() => {}).then(() => navigate('/login'))}>Sign out</MenuItem>
      </div>
    </Popover>
  )
}

const KEYS: [string, string][] = [
  ['/', 'Write a query'], ['j  k', 'Next and previous event'], ['Enter', 'Open or close the event'], ['Esc', 'Close what is open'], ['t', 'Live tail on and off'], ['Space', 'Pause live tail'], ['f', 'Show or hide the fields'], ['Ctrl K', 'Go to anything'], ['?', 'This list'],
]

function Help({ onClose }: { onClose: () => void }) {
  return (
    <Dialog title="Keyboard shortcuts" onClose={onClose}>
      <dl className="keys">
        {KEYS.map(([k, what]) => <div key={k}><dt>{k.split('  ').map((x) => <kbd key={x}>{x}</kbd>)}</dt><dd>{what}</dd></div>)}
      </dl>
      <p className="dim">In the query bar: <kbd>Tab</kbd> inserts the suggestion, <kbd>Enter</kbd> runs, <kbd>Shift Enter</kbd> starts a new line. On a chart, the arrow keys read values.</p>
    </Dialog>
  )
}
