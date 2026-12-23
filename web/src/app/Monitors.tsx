import { useEffect, useState } from 'react'
import { api, type CompareOp, type Monitor, type MonitorInput } from '../api'
import { Loupe } from '../brand'
import type { TimeModel } from '../charts/model'
import { TimeChart } from '../charts/TimeChart'
import { QueryBar } from '../explore/QueryBar'
import { exploreLink, read } from '../explore/state'
import { full, number, plural } from '../lib/format'
import { useAction, useInterval, useLoad, useTitle } from '../lib/hooks'
import { ago, duration, stamp } from '../lib/time'
import { source as datasetOf, sourceText } from '../lql/edit'
import { A, navigate, useSearch } from '../router'
import { Code, Confirm, Dialog, Field, MenuItem, Popover, Problem, Select, toast, Warnings } from '../ui'
import { alerts, preview } from './preview'
import { useSession } from './session'
import './monitors.css'

export default function Monitors({ id, edit }: { id: string; edit: boolean }) {
  if (id === 'new') return <NewMonitor />
  if (id) return <One key={id} id={id} edit={edit} />
  return <List />
}

const OPS: [CompareOp, string][] = [['>', 'above'], ['>=', 'at or above'], ['<', 'below'], ['<=', 'at or below'], ['==', 'exactly']]
const opWord = (op: CompareOp) => OPS.find(([o]) => o === op)![1]
const STATES: Record<Monitor['state'], string> = { firing: 'Firing', ok: 'OK', error: 'Check failed', pending: 'Not checked yet' }

function State({ m }: { m: Monitor }) {
  if (!m.enabled) return <span className="state off">Paused</span>
  return <span className={`state ${m.state}`}>{STATES[m.state]}</span>
}

function List() {
  useTitle('Monitors')
  const { manages } = useSession()
  const list = useLoad('monitors', (s) => api.monitors(s))
  useInterval(list.reload, 30_000)
  const order = { firing: 0, error: 1, pending: 2, ok: 3 }
  const sorted = [...(list.data ?? [])].sort((a, b) => order[a.state] - order[b.state] || a.name.localeCompare(b.name))
  return (
    <div className="page">
      <div className="page-head">
        <h1>Monitors</h1>
        {manages && <A className="btn primary" href="/app/monitors/new">New monitor</A>}
      </div>
      <Problem error={list.error} />
      {sorted.length > 0 && (
        <ul className="rows monitor-rows">
          {sorted.map((m) => (
            <li key={m.id}>
              <A href={`/app/monitors/${m.id}`}>
                <State m={m} />
                <b>{m.name}</b>
                <span className="dim">{opWord(m.op)} {full(m.threshold)} in {m.window}</span>
                <span className="right">{m.last_value === null ? '' : number(m.last_value)} <span className="dim">{m.last_checked_at ? ago(m.last_checked_at) : ''}</span></span>
              </A>
            </li>
          ))}
        </ul>
      )}
      {list.data?.length === 0 && (
        <div className="empty">
          <Loupe mood="asleep" size={96} />
          <h2>Nothing is being watched</h2>
          <p>A monitor runs a query every minute or so and tells you when the number crosses a line. You get one message when it starts and one when it is over.</p>
          {manages && <A className="btn" href="/app/monitors/new">New monitor</A>}
        </div>
      )}
    </div>
  )
}

function One({ id, edit }: { id: string; edit: boolean }) {
  const { manages } = useSession()
  const m = useLoad(id, (s) => api.monitor(id, s))
  const history = useLoad(id, (s) => api.monitorHistory(id, s))
  useInterval(() => { m.reload(); history.reload() }, edit ? null : 30_000)
  const [removing, setRemoving] = useState(false)
  useTitle(m.data?.name ?? 'Monitor')
  const act = useAction(async (what: 'pause' | 'test' | 'delete') => {
    if (what === 'pause') {
      await api.updateMonitor(id, { enabled: !m.data!.enabled })
      m.reload()
    } else if (what === 'test') {
      await api.testMonitor(id, true)
      toast('Test message sent')
    } else {
      await api.deleteMonitor(id)
      navigate('/app/monitors')
    }
  })
  if (m.error) return <div className="page"><p><A className="crumb" href="/app/monitors">Monitors</A></p><Problem error={m.error} /></div>
  if (!m.data) return null
  const d = m.data
  if (edit) return <Form key="edit" monitor={d} />
  const checks = [...(history.data ?? [])].reverse()
  const every = duration(d.interval)
  const model: TimeModel | undefined = checks.length > 1
    ? { times: checks.map((c) => Date.parse(c.time)), step: every, start: Date.parse(checks[0]!.time), end: Date.parse(checks.at(-1)!.time), series: [{ name: 'value', values: checks.map((c) => c.value) }] }
    : undefined
  const changes = (history.data ?? []).filter((c, i, all) => c.state !== all[i + 1]?.state)
  return (
    <div className="page">
      <div className="page-head">
        <div>
          <A className="crumb" href="/app/monitors">Monitors</A>
          <h1>{d.name}</h1>
        </div>
        {manages && (
          <div className="actions">
            <A className="btn" href={`/app/monitors/${id}/edit`}>Edit</A>
            <button type="button" className="btn" disabled={act.busy} onClick={() => act.go('pause')}>{d.enabled ? 'Pause' : 'Resume'}</button>
            <Popover button="More" align="right">
              <MenuItem onPick={() => act.go('test')}>Send a test message</MenuItem>
              <MenuItem onPick={() => setRemoving(true)}>Delete</MenuItem>
            </Popover>
          </div>
        )}
      </div>
      {!removing && <Problem error={act.error} />}
      <dl className="facts">
        <div><dt>State</dt><dd><State m={d} /> <small>{d.state_since ? `since ${stamp(d.state_since)}` : ''}</small></dd></div>
        <div><dt>Last value</dt><dd>{d.last_value === null ? '-' : number(d.last_value)} <small>{ago(d.last_checked_at)}</small></dd></div>
        <div><dt>Alerts when</dt><dd>{opWord(d.op)} {full(d.threshold)}</dd></div>
        <div><dt>Looks at</dt><dd>{d.window} <small>every {d.interval}</small></dd></div>
        <div><dt>Tells</dt><dd className="tells">{[...d.notify.emails, d.notify.webhook ? 'webhook' : ''].filter(Boolean).join(', ') || 'nobody'}</dd></div>
      </dl>
      {d.last_error && <p className="notice bad">The last check failed: {d.last_error}</p>}
      {model && (
        <section className="section">
          <h2>Latest checks</h2>
          <TimeChart model={model} kind="line" height={200} threshold={{ value: d.threshold, label: `${opWord(d.op)} ${full(d.threshold)}` }} label={`${d.name}, latest ${checks.length} checks`} />
        </section>
      )}
      <section className="section">
        <h2>Query</h2>
        <Code label="Query">{d.query}</Code>
        <p className="after-code"><A href={exploreLink({ q: d.query, range: { rel: '24h' } })}>Open in Explore</A></p>
      </section>
      {d.webhook_secret && (
        <section className="section">
          <h2>Webhook</h2>
          <details>
            <summary>Show the secret that signs its messages</summary>
            <Code label="Webhook secret">{d.webhook_secret}</Code>
          </details>
        </section>
      )}
      {changes.length > 0 && (
        <section className="section">
          <h2>What happened</h2>
          <table className="table mono">
            <thead><tr><th scope="col">Time</th><th scope="col">Became</th><th scope="col" className="right">Value</th></tr></thead>
            <tbody>{changes.slice(0, 30).map((c) => <tr key={c.time}><td>{stamp(c.time)}</td><td><span className={`state ${c.state}`}>{STATES[c.state as Monitor['state']] ?? c.state}</span> {c.error && <span className="dim">{c.error}</span>}</td><td className="num">{c.value === null ? '' : number(c.value)}</td></tr>)}</tbody>
          </table>
        </section>
      )}
      {removing && <Confirm title="Delete monitor" action="Delete" busy={act.busy} error={act.error} onConfirm={() => act.go('delete')} onClose={() => setRemoving(false)}><p>“{d.name}” stops watching and its history is deleted.</p></Confirm>}
    </div>
  )
}

function NewMonitor() {
  const { me } = useSession()
  const q = read(useSearch()).q
  const datasets = useLoad(q ? null : 'datasets', (s) => api.datasets(s))
  useTitle('New monitor')
  const first = datasets.data?.[0]?.name
  if (!q && !first) {
    return (
      <div className="page">
        <div className="page-head"><h1>New monitor</h1></div>
        <Problem error={datasets.error} />
        {datasets.data && (
          <div className="empty">
            <Loupe mood="asleep" size={96} />
            <h2>Nothing to watch yet</h2>
            <p>A monitor looks at logs. Send the first one, then come back.</p>
            <A className="btn" href="/app/connect">Send the first log</A>
          </div>
        )}
      </div>
    )
  }
  return (
    <Form
      monitor={{
        name: '', query: q || `${sourceText(first!)}\n| where level in ("error", "fatal")\n| summarize errors = count()`,
        window: '5m', interval: '1m', op: '>', threshold: 0, notify: { emails: [me.user.email] }, enabled: true,
      }}
    />
  )
}

const WINDOWS: [string, string][] = [['1m', '1 minute'], ['5m', '5 minutes'], ['10m', '10 minutes'], ['15m', '15 minutes'], ['30m', '30 minutes'], ['1h', 'hour'], ['6h', '6 hours'], ['1d', 'day'], ['7d', '7 days']]
const withValue = (options: [string, string][], v: string) => (options.some(([o]) => o === v) ? options : [...options, [v, v] as [string, string]])

function Form({ monitor }: { monitor: MonitorInput & { id?: string } }) {
  const { manages, me } = useSession()
  const [f, setF] = useState<MonitorInput>({ name: monitor.name, query: monitor.query, window: monitor.window, interval: monitor.interval, op: monitor.op, threshold: monitor.threshold, notify: monitor.notify, enabled: monitor.enabled })
  const [threshold, setThreshold] = useState(String(monitor.threshold))
  const [typed, setTyped] = useState(monitor.query)
  const [secret, setSecret] = useState<{ id: string; value: string }>()
  const datasets = useLoad('datasets', (s) => api.datasets(s))
  const members = useLoad('members', (s) => api.members(s))
  const names = datasets.data?.map((d) => d.name) ?? []
  const dataset = datasetOf(f.query) || names[0] || ''
  const fields = useLoad(dataset || null, (s) => api.fields(dataset, s))
  const past = useLoad(f.query ? `${f.query} ${f.window}` : null, (s) => preview(api, f.query, f.window, s))
  const limit = Number(threshold)
  const valid = threshold.trim() !== '' && Number.isFinite(limit)

  // A fresh monitor starts just above what was normal, so it is quiet until something changes.
  const [touched, setTouched] = useState(!!monitor.id)
  useEffect(() => {
    if (touched || !past.data) return
    const values = past.data.model.series[0]!.values.filter((v): v is number => v !== null).sort((a, b) => a - b)
    const usual = values[Math.floor(values.length * 0.9)] ?? 0
    setThreshold(String(nice(usual * 1.5)))
  }, [past.data, touched])

  const save = useAction(async () => {
    const body: MonitorInput = { ...f, query: typed || f.query, threshold: limit, name: f.name.trim() }
    if (monitor.id && !monitor.notify.webhook && !body.notify.webhook) delete body.notify.webhook
    const m = monitor.id ? await api.updateMonitor(monitor.id, body) : await api.createMonitor(body)
    if (m.webhook_secret) setSecret({ id: m.id, value: m.webhook_secret })
    else navigate(`/app/monitors/${m.id}`)
  })
  if (!manages) return <div className="page"><p>Members cannot create monitors. Ask an owner or admin of your organisation.</p></div>

  const set = (patch: Partial<MonitorInput>) => setF({ ...f, ...patch })
  const emails = members.data?.map((m) => m.email) ?? [me.user.email]
  const starts = past.data && valid ? alerts(past.data.model, f.op, limit) : undefined
  const unit = past.data?.model.series[0]?.name

  return (
    <div className="page">
      <div className="page-head">
        <div>
          <A className="crumb" href={monitor.id ? `/app/monitors/${monitor.id}` : '/app/monitors'}>{monitor.id ? monitor.name : 'Monitors'}</A>
          <h1>{monitor.id ? 'Edit monitor' : 'New monitor'}</h1>
        </div>
      </div>
      <form className="monitor-form" onSubmit={(e) => { e.preventDefault(); void save.go() }}>
        <Field label="Name" value={f.name} onChange={(e) => set({ name: e.target.value })} required maxLength={120} placeholder="Checkout errors" autoComplete="off" autoFocus={!monitor.id} />
        <div className="field">
          <span className="label">What to count or measure</span>
          <QueryBar value={f.query} dataset={dataset} datasets={names} fields={fields.data ?? []} label="Query" onDraft={setTyped} onRun={(q) => { setTyped(q); set({ query: q }) }} error={past.error} />
          <span className="help">
            Without a summarize step the number of matching events is used.{typed !== f.query && <> <button type="button" className="link" onClick={() => set({ query: typed })}>Update the preview</button></>}
          </span>
        </div>
        <fieldset className="sentence">
          <legend className="sr">Condition</legend>
          <span>Alert when the last</span>
          <Select label="Time window" hideLabel value={f.window} onChange={(e) => set({ window: e.target.value })} options={withValue(WINDOWS, f.window)} />
          <span>{f.query.includes('summarize') ? 'give a value' : 'have a number of events'}</span>
          <Select label="Comparison" hideLabel value={f.op} onChange={(e) => set({ op: e.target.value as CompareOp })} options={OPS} />
          <input className="input threshold-input" aria-label="Threshold" inputMode="decimal" value={threshold} aria-invalid={!valid || undefined} onChange={(e) => { setTouched(true); setThreshold(e.target.value) }} />
          <span>and check every</span>
          <Select label="Check every" hideLabel value={f.interval} onChange={(e) => set({ interval: e.target.value })} options={withValue(WINDOWS.slice(0, 8), f.interval)} />
        </fieldset>
        <section className="preview-box" aria-label="Preview">
          <p>
            <b>{past.data ? (starts === undefined ? 'Enter a number to see how often this alerts.' : starts === 0 ? 'Quiet for the whole time shown.' : `Would have alerted ${plural(starts, 'time')}.`) : past.error ? 'No preview' : 'Loading the past day'}</b>{' '}
            {past.data && <span className="dim">{past.data.sampled ? '24 samples' : 'Every window'} from {stamp(past.data.model.start)} until now.</span>}
          </p>
          <Problem error={past.error} />
          {!past.error && <Warnings of={past.data?.warnings} />}
          {past.data && !past.error && <TimeChart model={past.data.model} kind="line" height={210} threshold={valid ? { value: limit, label: `alerts ${opWord(f.op)} ${full(limit)}` } : undefined} label={`${unit} per ${f.window} over the past day`} />}
        </section>
        <fieldset className="tell">
          <legend className="label">Tell</legend>
          {emails.map((e) => (
            <label key={e} className="check">
              <input type="checkbox" checked={f.notify.emails.includes(e)} onChange={(x) => set({ notify: { ...f.notify, emails: x.target.checked ? [...f.notify.emails, e] : f.notify.emails.filter((y) => y !== e) } })} />
              <span>{e}</span>
            </label>
          ))}
          <Field label="Webhook" type="url" pattern="https://.*" title="An https URL" placeholder="https://example.com/hooks/lens" value={f.notify.webhook ?? ''} onChange={(e) => set({ notify: { ...f.notify, webhook: e.target.value } })} help="Optional. It gets a signed JSON message." autoComplete="off" />
          <label className="check"><input type="checkbox" checked={f.notify.repeat ?? false} onChange={(e) => set({ notify: { ...f.notify, repeat: e.target.checked } })} /><span>Remind every 24 hours while it keeps firing</span></label>
        </fieldset>
        <Problem error={save.error} />
        <div className="actions">
          <button className="btn primary" disabled={save.busy || !valid}>{monitor.id ? 'Save' : 'Start watching'}</button>
          <A className="btn" href={monitor.id ? `/app/monitors/${monitor.id}` : '/app/monitors'}>Cancel</A>
        </div>
      </form>
      {secret && (
        <Dialog title="Webhook secret" onClose={() => navigate(`/app/monitors/${secret.id}`)}>
          <p>Lens signs every webhook with this secret in the header X-Lens-Signature. You find it again on the page of the monitor.</p>
          <Code label="Webhook secret">{secret.value}</Code>
          <div className="actions end"><button type="button" className="btn primary" onClick={() => navigate(`/app/monitors/${secret.id}`)}>I stored it</button></div>
        </Dialog>
      )}
    </div>
  )
}

/** Rounds up to 1, 2 or 5 times a power of ten. */
export function nice(x: number): number {
  if (!(x > 0)) return 0
  const power = 10 ** Math.floor(Math.log10(x))
  const n = [1, 2, 5, 10].find((m) => m * power >= x)! * power
  return +n.toPrecision(3)
}
