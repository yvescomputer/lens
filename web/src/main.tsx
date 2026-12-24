import { Component, lazy, Suspense, useEffect, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { Loupe } from './brand'
import { useTitle } from './lib/hooks'
import { A, navigate, usePath } from './router'
import './styles.css'
import { Toasts } from './ui'

const Landing = lazy(() => import('./pages/Landing'))
const Docs = lazy(() => import('./pages/Docs'))
const Auth = lazy(() => import('./pages/Auth'))
const App = lazy(() => import('./app/App'))

const AUTH = /^\/(login|signup|verify|forgot|reset|oauth\/consent|device|invite)$/
// Mails, monitors and agents link to these short forms.
const MOVED = /^\/(now|settings|dashboards|monitors|datasets|explore|connect)(\/|$)/

const LEGAL = /^\/(terms|privacy)\/?$/

function Route() {
  const path = usePath().replace(/(.)\/+$/, '$1')
  const moved = MOVED.test(path) || LEGAL.test(path)
  useEffect(() => {
    if (moved) navigate((LEGAL.test(location.pathname) ? '/docs' : '/app') + location.pathname + location.search, { replace: true })
  }, [moved])
  if (moved) return null
  if (path === '/') return <Landing />
  if (path === '/docs' || path.startsWith('/docs/')) return <Docs slug={path.slice(6)} />
  if (AUTH.test(path)) return <Auth page={path.slice(1)} />
  if (path === '/app' || path.startsWith('/app/')) return <App path={path.slice(4)} />
  return <NotFound />
}

export function NotFound() {
  useTitle('Not found')
  return (
    <main id="main" className="centre">
      <Loupe mood="asleep" size={120} />
      <h1>There is nothing at this address</h1>
      <p>The link may be old or cut off.</p>
      <div className="actions">
        <A className="btn" href="/">Start page</A>
        <A className="btn" href="/app">Open Lens</A>
      </div>
    </main>
  )
}

class Boundary extends Component<{ children: ReactNode }, { error?: Error }> {
  state: { error?: Error } = {}
  static getDerivedStateFromError = (error: Error) => ({ error })
  render() {
    const { error } = this.state
    if (!error) return this.props.children
    // After a release the old page asks for files that no longer exist.
    const outdated = /dynamically imported module|module script|Failed to fetch/i.test(error.message)
    return (
      <main className="centre">
        <Loupe mood="alert" size={120} />
        <h1>{outdated ? 'Lens was updated' : 'This page broke'}</h1>
        <p>{outdated ? 'Reload to get the new version.' : error.message}</p>
        <button type="button" className="btn primary" onClick={() => location.reload()}>Reload</button>
      </main>
    )
  }
}

createRoot(document.getElementById('root')!).render(
  <Boundary>
    <Suspense fallback={<p className="sr" role="status">Loading</p>}>
      <Route />
    </Suspense>
    <Toasts />
  </Boundary>,
)
