import { useCallback, useState } from 'react'
import { api, type Dashboard, type Viz } from '../api'
import { Loupe } from '../brand'
import { Explore } from '../explore/Explore'
import { exploreLink, write, type ExploreState } from '../explore/state'
import { chartQuery, DEFAULT_CHART } from '../explore/builder'
import { useAction, useLoad, useTitle } from '../lib/hooks'
import { store, stored } from '../lib/theme'
import { isAggregate, oneLine, source as datasetOf } from '../lql/edit'
import { A, navigate } from '../router'
import { copy, Dialog, Field, MenuItem, onSubmit, Popover, Problem, Select, toast, useClosePopover } from '../ui'
import { useSession } from './session'

const RECENT = 'lens.recent'
export const recents = (org: string): string[] => {
  try {
    return (JSON.parse(stored(`${RECENT}.${org}`) ?? '[]') as unknown[]).filter((x) => typeof x === 'string')
  } catch {
    return []
  }
}

export default function AppExplore() {
  const { org } = useSession()
  const [dataset, setDataset] = useState('')
  useTitle(dataset ? `Explore ${dataset}` : 'Explore')
  const onDataset = useCallback((name: string) => {
    setDataset(name)
    store(`lens.dataset.${org.id}`, name)
  }, [org.id])
  return (
    <Explore
      source={api}
      preferred={stored(`lens.dataset.${org.id}`) ?? undefined}
      onDataset={onDataset}
      empty={
        <div className="nothing">
          <Loupe mood="asleep" size={120} />
          <h1>No logs yet.</h1>
          <p>Your agent can add logging to your project while you watch, or you can send the first log yourself.</p>
          <div className="actions">
            <A className="btn primary" href="/app/connect">Set up with your agent</A>
            <A className="btn" href="/app/connect/app">Send a log yourself</A>
          </div>
        </div>
      }
      tools={(state) => <Tools state={state} />}
    />
  )
}

function Tools({ state }: { state: ExploreState }) {
  const { manages, org } = useSession()
  const [dialog, setDialog] = useState<'save' | 'dashboard' | ''>('')
  const { q, range } = state
  if (q) remember(org.id, q)
  const rel = 'rel' in range ? range.rel : '1h'
  const asChart = isAggregate(q) ? q : chartQuery(q, DEFAULT_CHART)
  return (
    <>
      <Popover button="Saved" buttonClass="btn small quiet" align="right" panelClass="popover menu saved">
        <SavedList />
      </Popover>
      <Popover button="Share" buttonClass="btn small quiet" align="right">
        <MenuItem onPick={() => copy(`${location.origin}/app/explore${write(state) || '?'}&org=${org.id}`, 'Link copied')} hint="same view">Copy link</MenuItem>
        <MenuItem onPick={() => copy(q)}>Copy query</MenuItem>
        {manages && (
          <>
            <hr />
            <MenuItem onPick={() => setDialog('save')}>Save this query</MenuItem>
            <MenuItem onPick={() => setDialog('dashboard')}>Add to a dashboard</MenuItem>
            <MenuItem onPick={() => navigate(`/app/monitors/new${write({ q })}`)}>Alert on this query</MenuItem>
          </>
        )}
      </Popover>
      {dialog === 'save' && <SaveDialog q={q} range={rel} onClose={() => setDialog('')} />}
      {dialog === 'dashboard' && <AddToDashboard q={asChart} viz={(state.viz || (isAggregate(q) ? 'line' : 'bar')) as Viz} range={rel} onClose={() => setDialog('')} />}
    </>
  )
}

function remember(org: string, q: string): void {
  const text = q.trim()
  const old = recents(org)
  if (old[0] !== text) store(`${RECENT}.${org}`, JSON.stringify([text, ...old.filter((x) => x !== text)].slice(0, 12)))
}

function SavedList() {
  const { org, manages } = useSession()
  const close = useClosePopover()
  const saved = useLoad('saved', (s) => api.saved(s))
  const open = (q: string, rel?: string) => {
    close()
    navigate(exploreLink({ q, range: { rel: rel ?? '1h' } }))
  }
  return (
    <>
      <p className="menu-title">Saved</p>
      {saved.data?.map((s) => (
        <div key={s.id} className="saved-row">
          <button type="button" className="menu-item" title={s.query} onClick={() => open(s.query, s.range)}><span>{s.name}</span><span className="dim">{s.range}</span></button>
          {manages && <button type="button" className="btn quiet small" aria-label={`Delete ${s.name}`} onClick={() => api.deleteSaved(s.id).then(saved.reload, () => toast('It could not be deleted. Try again.'))}>×</button>}
        </div>
      ))}
      {saved.data?.length === 0 && <p className="menu-note">Nothing saved. Use Share to save a query.</p>}
      <Problem error={saved.error} />
      <hr />
      <p className="menu-title">Recent on this device</p>
      {recents(org.id).slice(0, 8).map((q) => <button key={q} type="button" className="menu-item recent" onClick={() => open(q)}><span>{oneLine(q)}</span></button>)}
    </>
  )
}

function SaveDialog({ q, range, onClose }: { q: string; range: string; onClose: () => void }) {
  const { go, busy, error } = useAction(async (name: string) => {
    await api.saveQuery({ name, query: q, range })
    toast('Saved')
    onClose()
  })
  return (
    <Dialog title="Save this query" onClose={onClose}>
      <form className="dialog-form" onSubmit={onSubmit((d) => go(d.name!))}>
        <Field label="Name" name="name" required maxLength={80} autoFocus autoComplete="off" help="Everyone in your organisation can open it." />
        <pre className="quoted">{q}</pre>
        <Problem error={error} />
        <div className="actions end"><button className="btn primary" disabled={busy}>Save</button></div>
      </form>
    </Dialog>
  )
}

function AddToDashboard({ q, viz, range, onClose }: { q: string; viz: Viz; range: string; onClose: () => void }) {
  const list = useLoad('dashboards', (s) => api.dashboards(s))
  const [target, setTarget] = useState<string>()
  const chosen = target ?? list.data?.[0]?.id ?? ''
  const { go, busy, error } = useAction(async (d: Record<string, string>) => {
    const panel = { id: '', title: d.title!, query: q, viz, w: 6, h: 3 }
    let board: Dashboard
    if (chosen) board = await api.updateDashboard(chosen, { panels: [...list.data!.find((x) => x.id === chosen)!.panels, panel] })
    else board = await api.createDashboard({ name: d.name || `${datasetOf(q)} dashboard`, range, panels: [panel] })
    onClose()
    navigate(`/app/dashboards/${board.id}`)
  })
  return (
    <Dialog title="Add to a dashboard" onClose={onClose}>
      <form className="dialog-form" onSubmit={onSubmit(go)}>
        <Field label="Panel title" name="title" required maxLength={80} autoFocus autoComplete="off" />
        <Select label="Dashboard" value={chosen} onChange={(e) => setTarget(e.target.value)} options={[...(list.data ?? []).map((d): [string, string] => [d.id, d.name]), ['', 'A new one']]} />
        {!chosen && <Field label="Name of the new dashboard" name="name" maxLength={80} autoComplete="off" />}
        <Problem error={error ?? list.error} />
        <div className="actions end"><button className="btn primary" disabled={busy || !list.data}>Add</button></div>
      </form>
    </Dialog>
  )
}
