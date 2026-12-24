import { useMemo, useRef, useState, type KeyboardEvent, type PointerEvent } from 'react'
import { api, type Dashboard, type Panel, type Viz } from '../api'
import { Loupe } from '../brand'
import { timeModel } from '../charts/model'
import { orderOf, TimeChart } from '../charts/TimeChart'
import { TimePicker } from '../explore/TimePicker'
import { QueryBar } from '../explore/QueryBar'
import { VIZ } from '../explore/ChartTab'
import { read, write } from '../explore/state'
import { plural } from '../lib/format'
import { useAction, useInterval, useLoad, useMedia, useTitle } from '../lib/hooks'
import { duration, toRequest, type Range } from '../lib/time'
import { source as datasetOf, sourceText } from '../lql/edit'
import { A, navigate, useSearch } from '../router'
import { Confirm, Dialog, Field, MenuItem, onSubmit, Popover, Problem, Select } from '../ui'
import { PanelView } from './Panel'
import { useSession } from './session'
import './dashboards.css'

export default function Dashboards({ id }: { id: string }) {
  return id ? <Board key={id} id={id} /> : <List />
}

function List() {
  useTitle('Dashboards')
  const { manages } = useSession()
  const list = useLoad('dashboards', (s) => api.dashboards(s))
  const [adding, setAdding] = useState(false)
  return (
    <div className="page">
      <div className="page-head">
        <h1>Dashboards</h1>
        {manages && <button type="button" className="btn primary" onClick={() => setAdding(true)}>New dashboard</button>}
      </div>
      <Problem error={list.error} />
      {list.data && list.data.length > 0 && (
        <ul className="boards">
          {list.data.map((d, i) => <Card key={d.id} d={d} curve={i < 12} />)}
        </ul>
      )}
      {list.data?.length === 0 && (
        <div className="empty">
          <Loupe mood="asleep" size={96} />
          <h2>No dashboards yet.</h2>
          <p>A dashboard puts your charts and numbers on one page. Start with an overview of a dataset, or make a chart in Explore and add it from the Share menu.</p>
          {manages && <button type="button" className="btn" onClick={() => setAdding(true)}>Create a dashboard</button>}
        </div>
      )}
      {adding && <New onClose={() => setAdding(false)} />}
    </div>
  )
}

/** A dashboard with its first chart drawn small. `curve` is off far down the list, because every curve is a query. */
function Card({ d, curve }: { d: Dashboard; curve: boolean }) {
  const chart = d.panels.find((p) => ['bar', 'line', 'area'].includes(p.viz) && /\bbin(_auto)?\s*\(/.test(p.query))
  const { data } = useLoad(curve && chart ? chart.query + d.range : null, (s) => api.query({ query: chart!.query, ...toRequest({ rel: d.range }), limit: 5000 }, s))
  const model = data && timeModel(data)
  const names = [...new Set(d.panels.map((p) => datasetOf(p.query)))].filter(Boolean).join(', ')
  return (
    <li>
      <A href={`/app/dashboards/${d.id}`}>
        <span className="board-chart" inert>{model && <TimeChart model={{ ...model, series: model.series.sort(orderOf(model.series.map((s) => s.name))).slice(0, 4) }} kind={chart!.viz as 'bar'} height={104} axis={false} label={`${d.name}, ${chart!.title}`} />}</span>
        <b>{d.name}</b>
        <span className="dim">{names ? `${names}, ` : ''}{plural(d.panels.length, 'panel')}</span>
      </A>
    </li>
  )
}

/** Four panels that are useful for any logs. */
function overview(dataset: string, timed: boolean): Panel[] {
  const ds = sourceText(dataset)
  const panel = (title: string, query: string, viz: Viz, w: number, h = 3): Panel => ({ id: '', title, query: `${ds}\n| ${query}`, viz, w, h })
  return [
    panel('Events by level', 'summarize n = count() by bin_auto(_time), level', 'bar', 8),
    panel('Errors', 'where level in ("error", "fatal")\n| summarize errors = count()', 'stat', 4),
    ...(timed ? [panel('95th percentile of duration by service', 'where isnotnull(duration_ms)\n| summarize p95 = percentile(duration_ms, 95) by bin_auto(_time), service', 'line', 6)] : []),
    panel('Errors by service', 'where level in ("error", "fatal")\n| summarize n = count() by service\n| top 10 by n', 'bar', timed ? 6 : 12),
    panel('Newest errors', 'where level in ("error", "fatal")\n| take 50', 'logs', 12),
  ]
}

function New({ onClose }: { onClose: () => void }) {
  const datasets = useLoad('datasets', (s) => api.datasets(s))
  const [from, setFrom] = useState<string>()
  const start = from ?? datasets.data?.[0]?.name ?? ''
  const { go, busy, error } = useAction(async (name: string) => {
    const timed = start ? (await api.fields(start)).some((f) => f.name === 'duration_ms') : false
    const d = await api.createDashboard({ name, range: '6h', panels: start ? overview(start, timed) : [] })
    navigate(`/app/dashboards/${d.id}`)
  })
  return (
    <Dialog title="New dashboard" onClose={onClose}>
      <form className="dialog-form" onSubmit={onSubmit((d) => go(d.name!))}>
        <Field label="Name" name="name" required maxLength={80} autoFocus autoComplete="off" />
        <Select label="Start with" value={start} onChange={(e) => setFrom(e.target.value)} options={[...(datasets.data ?? []).map((d): [string, string] => [d.name, `An overview of ${d.name}`]), ['', 'An empty page']]} />
        <Problem error={error} />
        <div className="actions end"><button className="btn primary" disabled={busy || datasets.loading}>Create</button></div>
      </form>
    </Dialog>
  )
}

const ROW = 88
const GAP = 24
const clamp = (n: number, lo: number, hi: number) => Math.max(lo, Math.min(hi, Math.round(n)))

function Board({ id }: { id: string }) {
  const { manages } = useSession()
  const board = useLoad(id, (s) => api.dashboard(id, s))
  const [draft, setDraft] = useState<Dashboard>()
  const [editing, setEditing] = useState<{ at: number; panel: Panel }>()
  const [removing, setRemoving] = useState(false)
  const [tick, setTick] = useState(0)
  const phone = useMedia('(max-width: 760px)')
  const search = useSearch()
  const d = draft ?? board.data
  useTitle(d?.name ?? 'Dashboard')

  const range = useMemo<Range>(() => (search ? read(search).range : { rel: d?.range ?? '1h' }), [search, d?.range])
  const live = 'rel' in range
  useInterval(() => setTick((t) => t + 1), live && !draft ? (duration(range.rel) <= 36e5 ? 15_000 : 60_000) : null)
  const setRange = (r: Range) => navigate(`${location.pathname}${write({ range: r }) || '?range=1h'}`, { keepScroll: true })

  const save = useAction(async () => {
    const saved = await api.updateDashboard(id, { name: draft!.name, range: 'rel' in range ? range.rel : draft!.range, panels: draft!.panels })
    board.set(() => saved)
    setDraft(undefined)
  })
  const remove = useAction(async () => {
    await api.deleteDashboard(id)
    navigate('/app/dashboards')
  })
  if (board.error) return <div className="page"><p><A className="crumb" href="/app/dashboards">Dashboards</A></p><Problem error={board.error} /></div>
  if (!d) return null

  const change = (panels: Panel[]) => setDraft({ ...d, panels })
  const patch = (i: number, p: Partial<Panel>) => change(d.panels.map((x, k) => (k === i ? { ...x, ...p } : x)))
  const move = (from: number, to: number) => {
    if (to < 0 || to >= d.panels.length || to === from) return
    const next = [...d.panels]
    next.splice(to, 0, ...next.splice(from, 1))
    change(next)
  }
  const add = () => {
    if (!draft) setDraft(d)
    setEditing({ at: d.panels.length, panel: { id: '', title: '', query: '', viz: 'line', w: 6, h: 3 } })
  }

  return (
    <div className="page board-page">
      <div className="page-head">
        <div>
          <A className="crumb" href="/app/dashboards">Dashboards</A>
          {draft ? <input className="input title-input" aria-label="Dashboard name" value={d.name} maxLength={80} onChange={(e) => setDraft({ ...d, name: e.target.value })} /> : <h1>{d.name}</h1>}
        </div>
        <div className="actions">
          <TimePicker value={range} onChange={setRange} />
          {draft ? (
            <>
              <button type="button" className="btn" onClick={add}>Add panel</button>
              <button type="button" className="btn" onClick={() => setDraft(undefined)}>Cancel</button>
              <button type="button" className="btn primary" disabled={save.busy || !d.name.trim()} onClick={() => save.go()}>Save</button>
            </>
          ) : (
            manages && (
              <>
                <button type="button" className="btn" onClick={() => setDraft(d)}>Edit</button>
                <Popover button="More" align="right">
                  <MenuItem onPick={add}>Add panel</MenuItem>
                  <MenuItem onPick={() => setRemoving(true)}>Delete dashboard</MenuItem>
                </Popover>
              </>
            )
          )}
        </div>
      </div>
      <Problem error={save.error} />
      {draft && !phone && d.panels.length > 0 && <p className="dim board-hint">Drag the title bar to move a panel and the corner to resize it. Both also work with the arrow keys.</p>}
      <div className={draft ? 'board editing' : 'board'}>
        {d.panels.map((p, i) => (
          <section key={p.id || `new-${i}`} data-panel={i} className="panel" style={phone ? undefined : { gridColumn: `span ${p.w}`, gridRow: `span ${p.h}` }}>
            {draft && (
              <div className="panel-tools">
                <Grip label={p.title} onStep={(n) => move(i, i + n)} onOver={(to) => move(i, to)} />
                <button type="button" className="btn small" onClick={() => setEditing({ at: i, panel: p })}>Edit</button>
                <button type="button" className="btn small danger" onClick={() => change(d.panels.filter((_, k) => k !== i))} aria-label={`Remove ${p.title}`}>Remove</button>
              </div>
            )}
            <PanelView panel={p} range={range} tick={tick} height={p.h * ROW + (p.h - 1) * GAP - 40 - (draft ? 34 : 0)} linked={!draft} onZoom={draft ? undefined : (s, e) => setRange({ start: new Date(s).toISOString(), end: new Date(e).toISOString() })} />
            {draft && !phone && <Corner label={p.title} w={p.w} h={p.h} onSize={(w, h) => patch(i, { w, h })} />}
          </section>
        ))}
      </div>
      {!d.panels.length && (
        <div className="empty">
          <h2>This dashboard is empty.</h2>
          <p>Add a panel for each question you ask often. Every panel is a query and a way to display it.</p>
          {manages && <button type="button" className="btn" onClick={add}>Add panel</button>}
        </div>
      )}
      {editing && (
        <PanelEditor
          panel={editing.panel}
          range={range}
          onClose={() => setEditing(undefined)}
          onDone={(p) => {
            change(editing.at < d.panels.length ? d.panels.map((x, k) => (k === editing.at ? p : x)) : [...d.panels, p])
            setEditing(undefined)
          }}
        />
      )}
      {removing && <Confirm title="Delete dashboard" action="Delete" busy={remove.busy} error={remove.error} onConfirm={() => remove.go()} onClose={() => setRemoving(false)}><p>“{d.name}” and its panels are deleted for everyone. Your logs stay.</p></Confirm>}
    </div>
  )
}

function Grip({ label, onStep, onOver }: { label: string; onStep: (n: number) => void; onOver: (to: number) => void }) {
  const down = useRef(false)
  return (
    <button
      type="button"
      className="grip"
      aria-label={`Move ${label || 'panel'}. Use the arrow keys`}
      onPointerDown={(e) => {
        down.current = true
        e.currentTarget.setPointerCapture(e.pointerId)
      }}
      onPointerMove={(e: PointerEvent) => {
        if (!down.current) return
        const over = document.elementsFromPoint(e.clientX, e.clientY).map((x) => x.closest<HTMLElement>('[data-panel]')).find(Boolean)
        if (over) onOver(Number(over.dataset.panel))
      }}
      onPointerUp={() => (down.current = false)}
      onPointerCancel={() => (down.current = false)}
      onKeyDown={(e: KeyboardEvent) => {
        const n = { ArrowLeft: -1, ArrowUp: -1, ArrowRight: 1, ArrowDown: 1 }[e.key]
        if (!n) return
        e.preventDefault()
        onStep(n)
      }}
    />
  )
}

function Corner({ label, w, h, onSize }: { label: string; w: number; h: number; onSize: (w: number, h: number) => void }) {
  const from = useRef<{ x: number; y: number; w: number; h: number; column: number }>(undefined)
  return (
    <button
      type="button"
      className="corner"
      aria-label={`Resize ${label || 'panel'}, ${w} of 12 columns wide, ${h} rows high. Use the arrow keys`}
      onPointerDown={(e) => {
        const board = e.currentTarget.closest('.board')!.clientWidth
        from.current = { x: e.clientX, y: e.clientY, w, h, column: (board + GAP) / 12 }
        e.currentTarget.setPointerCapture(e.pointerId)
      }}
      onPointerMove={(e) => {
        const f = from.current
        if (!f) return
        const next = [clamp(f.w + (e.clientX - f.x) / f.column, 2, 12), clamp(f.h + (e.clientY - f.y) / (ROW + GAP), 1, 8)] as const
        if (next[0] !== w || next[1] !== h) onSize(...next)
      }}
      onPointerUp={() => (from.current = undefined)}
      onPointerCancel={() => (from.current = undefined)}
      onKeyDown={(e) => {
        const d = ({ ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] } as Record<string, [number, number]>)[e.key]
        if (!d) return
        e.preventDefault()
        onSize(clamp(w + d[0], 2, 12), clamp(h + d[1], 1, 8))
      }}
    />
  )
}

function PanelEditor({ panel, range, onDone, onClose }: { panel: Panel; range: Range; onDone: (p: Panel) => void; onClose: () => void }) {
  const datasets = useLoad('datasets', (s) => api.datasets(s))
  const names = datasets.data?.map((d) => d.name) ?? []
  const [title, setTitle] = useState(panel.title)
  const [viz, setViz] = useState<Viz>(panel.viz)
  const [query, setQuery] = useState(panel.query)
  const draft = useRef(panel.query)
  const dataset = datasetOf(query) || names[0] || ''
  const fields = useLoad(dataset || null, (s) => api.fields(dataset, s))
  return (
    <Dialog title={panel.query ? 'Edit panel' : 'Add panel'} onClose={onClose} wide>
      <div className="panel-editor">
        <Field label="Title" value={title} onChange={(e) => setTitle(e.target.value)} maxLength={80} autoComplete="off" autoFocus />
        <Select label="Drawn as" value={viz} onChange={(e) => setViz(e.target.value as Viz)} options={[...VIZ, ['logs', 'Log lines']]} />
        <div className="field wide">
          <span className="label">Query</span>
          <QueryBar value={query || sourceText(dataset)} dataset={dataset} datasets={names} fields={fields.data ?? []} onRun={(q) => { draft.current = q; setQuery(q) }} onDraft={(q) => (draft.current = q)} />
          <span className="help">For example <code>summarize n = count() by bin_auto(_time), level</code>. Enter shows a preview.</span>
        </div>
      </div>
      {query && <div className="panel preview"><PanelView panel={{ ...panel, title: title || 'Preview', viz, query }} range={range} tick={0} height={240} linked={false} /></div>}
      <div className="actions end">
        <button type="button" className="btn" onClick={() => setQuery(draft.current || sourceText(dataset))}>Preview</button>
        <button type="button" className="btn primary" disabled={!title.trim() || !dataset} onClick={() => onDone({ ...panel, title: title.trim(), viz, query: draft.current || sourceText(dataset) })}>Done</button>
      </div>
    </Dialog>
  )
}
