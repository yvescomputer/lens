import { useState } from 'react'
import { api, ApiError, type Dataset } from '../api'
import { Loupe } from '../brand'
import { exploreLink } from '../explore/state'
import { bytes, count, plural } from '../lib/format'
import { useAction, useLoad, useTitle } from '../lib/hooks'
import { ago, stamp } from '../lib/time'
import { sourceText } from '../lql/edit'
import { A, navigate } from '../router'
import { Confirm, Dialog, Field, onSubmit, Problem, toast } from '../ui'
import { useSession } from './session'

// New events sit in the write-ahead log until enough of them make a file.
const onDisk = (d: Dataset) => (d.stats?.events && !d.stats.stored_bytes ? 'not packed yet' : bytes(d.stats?.stored_bytes ?? 0))

export default function Datasets({ id }: { id: string }) {
  return id ? <One key={id} name={id} /> : <List />
}

/** Stored size against what came in, like "15x smaller". */
const smaller = (d: Dataset) => {
  const s = d.stats
  return s && s.stored_bytes > 0 && s.raw_bytes > s.stored_bytes ? `${+(s.raw_bytes / s.stored_bytes).toPrecision(2)}x smaller` : ''
}

function List() {
  useTitle('Datasets')
  const { manages } = useSession()
  const list = useLoad('datasets', (s) => api.datasets(s))
  const [adding, setAdding] = useState(false)
  return (
    <div className="page">
      <div className="page-head">
        <h1>Datasets</h1>
        {manages && <button type="button" className="btn primary" onClick={() => setAdding(true)}>New dataset</button>}
        <p>A dataset is a stream of logs with its own retention. Most teams have one per environment and tell services apart by the service field.</p>
      </div>
      <Problem error={list.error} />
      {list.data && list.data.length > 0 && (
        <div className="scroll-x">
          <table className="table mono dataset-rows">
            <thead><tr><th scope="col">Name</th><th scope="col" className="right">Events</th><th scope="col" className="right">Stored</th><th scope="col" className="right">Kept for</th><th scope="col" className="right">Newest event</th></tr></thead>
            <tbody>
              {list.data.map((d) => (
                <tr key={d.name}>
                  <th scope="row" className="row-head"><A href={`/app/datasets/${encodeURIComponent(d.name)}`}>{d.name}</A>{d.description && <span className="dim">{d.description}</span>}</th>
                  <td className="num">{count(d.stats?.events ?? 0)}</td>
                  <td className="num">{onDisk(d)} <span className="dim">{smaller(d)}</span></td>
                  <td className="num">{plural(d.retention_days, 'day')}</td>
                  <td className="num">{ago(d.stats?.last_event)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {list.data?.length === 0 && (
        <div className="empty">
          <Loupe mood="asleep" size={96} />
          <h2>No datasets yet.</h2>
          <p>The first log you send creates one, so you rarely have to do it here.</p>
          <A className="btn" href="/app/connect">Send your first log</A>
        </div>
      )}
      {adding && <New onClose={() => setAdding(false)} />}
    </div>
  )
}

function New({ onClose }: { onClose: () => void }) {
  const { go, busy, error } = useAction(async (d: Record<string, string>) => {
    const made = await api.createDataset({ name: d.name!, description: d.description, ...(d.days ? { retention_days: Number(d.days) } : {}) })
    navigate(`/app/datasets/${encodeURIComponent(made.name)}`)
  })
  return (
    <Dialog title="New dataset" onClose={onClose}>
      <form className="dialog-form" onSubmit={onSubmit(go)}>
        <Field label="Name" name="name" required pattern="[a-z0-9][a-z0-9_\-]{0,62}" title="a-z, 0-9, _ and -" autoFocus autoComplete="off" autoCapitalize="none" spellCheck={false} placeholder="web-prod" help="Lower case letters, digits, _ and -. It cannot be changed later." />
        <Field label="Description" name="description" maxLength={200} autoComplete="off" />
        <Field label="Keep events for (days)" name="days" type="number" min={1} max={3650} help="Leave it empty for the longest your plan allows." />
        <Problem error={error} />
        <div className="actions end"><button className="btn primary" disabled={busy}>Create</button></div>
      </form>
    </Dialog>
  )
}

function One({ name }: { name: string }) {
  useTitle(name)
  const { manages } = useSession()
  const d = useLoad(name, async (s) => (await api.datasets(s)).find((x) => x.name === name) ?? Promise.reject(new ApiError(404, 'dataset_not_found', `There is no dataset named ${name}.`)))
  const fields = useLoad(name, (s) => api.fields(name, s))
  const [removing, setRemoving] = useState(false)
  const save = useAction(async (v: Record<string, string>) => {
    const next = await api.updateDataset(name, { description: v.description ?? '', retention_days: Number(v.days) })
    d.set((old) => ({ ...old!, ...next, stats: next.stats ?? old!.stats }))
    toast('Saved')
  })
  const remove = useAction(async () => {
    await api.deleteDataset(name)
    navigate('/app/datasets')
  })
  if (d.error) return <div className="page"><p><A className="crumb" href="/app/datasets">Datasets</A></p><Problem error={d.error} /></div>
  if (!d.data) return null
  const s = d.data.stats
  return (
    <div className="page">
      <div className="page-head">
        <div>
          <A className="crumb" href="/app/datasets">Datasets</A>
          <h1>{name}</h1>
        </div>
        <div className="actions">
          <A className="btn" href={`/app/connect/app?dataset=${encodeURIComponent(name)}`}>Send logs here</A>
          <A className="btn primary" href={exploreLink({ q: sourceText(name) })}>Explore</A>
        </div>
      </div>
      <dl className="facts">
        <div><dt>Events</dt><dd>{count(s?.events ?? 0)}</dd></div>
        <div><dt>On disk</dt><dd>{onDisk(d.data)} <small>{smaller(d.data)}</small></dd></div>
        <div><dt>As sent</dt><dd>{bytes(s?.raw_bytes ?? 0)}</dd></div>
        <div><dt>Oldest event</dt><dd>{s?.first_event ? stamp(s.first_event) : '-'}</dd></div>
        <div><dt>Newest event</dt><dd>{ago(s?.last_event)}</dd></div>
      </dl>
      <section className="section">
        <h2>Fields</h2>
        {fields.data?.length === 0 && <p>No fields yet. They appear with the first event.</p>}
        <Problem error={fields.error} />
        {fields.data && fields.data.length > 0 && (
          <div className="scroll-x fields-scroll" tabIndex={0} role="region" aria-label="Fields">
            <table className="table mono">
              <thead><tr><th scope="col">Name</th><th scope="col">Type</th><th scope="col" className="right">Events</th><th scope="col">Examples</th></tr></thead>
              <tbody>
                {fields.data.map((f) => (
                  <tr key={f.name}><td>{f.name}</td><td className="dim">{f.type}</td><td className="num">{count(f.count)}</td><td className="examples dim">{f.examples?.slice(0, 3).join(', ')}</td></tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
      {manages && (
        <>
          <section className="section">
            <h2>Settings</h2>
            <form className="form" onSubmit={onSubmit(save.go)} key={d.data.retention_days}>
              <Field label="Description" name="description" defaultValue={d.data.description} maxLength={200} />
              <Field label="Keep events for (days)" name="days" type="number" min={1} max={3650} required defaultValue={d.data.retention_days} help="Older events are deleted for good, also when you make this shorter." />
              <Problem error={save.error} />
              <div className="actions"><button className="btn" disabled={save.busy}>Save</button></div>
            </form>
          </section>
          <section className="section">
            <h2>Delete</h2>
            <p>Deletes the dataset and every event in it. Monitors and panels that use it will fail.</p>
            <button type="button" className="btn danger" onClick={() => setRemoving(true)}>Delete {name}</button>
          </section>
        </>
      )}
      {removing && (
        <Confirm title={`Delete ${name}`} word={name} action="Delete for good" busy={remove.busy} error={remove.error} onConfirm={() => remove.go()} onClose={() => setRemoving(false)}>
          <p>{plural(s?.events ?? 0, 'event')} will be deleted. There is no way to get them back.</p>
        </Confirm>
      )}
    </div>
  )
}
