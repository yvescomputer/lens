import { lazy, Suspense, useEffect, useRef, useState } from 'react'
import { api, type AuditEntry, type Invite, type Member, type Role, type Scope } from '../api'
import { bytes, count, percent } from '../lib/format'
import { asError, useAction, useLoad, useTitle } from '../lib/hooks'
import { ago, day, stamp } from '../lib/time'
import { A, navigate } from '../router'
import { Confirm, CopyButton, Dialog, Field, onSubmit, Problem, Select, toast } from '../ui'
import { Plan } from './Plan'
import { useSession } from './session'
import { SETTINGS } from './settings-pages'
import './settings.css'

const Security = lazy(() => import('./Security'))

export default function Settings({ page }: { page: string }) {
  const nav = useRef<HTMLElement>(null)
  const current = SETTINGS.find(([k]) => k === page) ?? SETTINGS[0]!
  useTitle(current[1])
  // On a phone the pages are a strip that scrolls sideways.
  useEffect(() => {
    nav.current?.querySelector('[aria-current]')?.scrollIntoView({ block: 'nearest', inline: 'center' })
  }, [page])
  return (
    <div className="page settings">
      <nav aria-label="Settings" ref={nav}>
        {SETTINGS.map(([key, name]) => <A key={key} href={`/app/settings/${key}`} aria-current={key === current[0] ? 'page' : undefined}>{name}</A>)}
      </nav>
      <div>
        <h1>{current[1]}</h1>
        <Suspense fallback={<p className="sr" role="status">Loading</p>}>
          {{ profile: <Profile />, security: <Security />, tokens: <Tokens />, members: <Members />, plan: <Plan />, usage: <Usage />, audit: <Audit /> }[current[0]]}
        </Suspense>
      </div>
    </div>
  )
}

function Profile() {
  const { me, org, manages, reload } = useSession()
  const name = useAction(async (v: string) => {
    await api.rename(v)
    toast('Saved')
    reload()
  })
  const orgName = useAction(async (v: string) => {
    await api.renameOrg(org.id, v)
    toast('Saved')
    reload()
  })
  const [leaving, setLeaving] = useState(false)
  return (
    <>
      <form className="form" onSubmit={onSubmit((d) => name.go(d.name!))}>
        <Field label="Your name" name="name" defaultValue={me.user.name} required maxLength={80} autoComplete="name" />
        <Field label="Email" value={me.user.email} readOnly />
        <Problem error={name.error} />
        <div className="actions"><button className="btn" disabled={name.busy}>Save</button></div>
      </form>
      <section className="section">
        <h2>Organisation</h2>
        <form className="form" onSubmit={onSubmit((d) => orgName.go(d.org!))}>
          <Field label="Name" name="org" defaultValue={org.name} required maxLength={80} readOnly={!manages} help={`Your role is ${org.role}.`} />
          <Problem error={orgName.error} />
          {manages && <div className="actions"><button className="btn" disabled={orgName.busy}>Save</button></div>}
        </form>
      </section>
      <section className="section">
        <h2>Delete account</h2>
        <p>Deletes your account, and every organisation that has no other owner, with all its logs.</p>
        <button type="button" className="btn danger" onClick={() => setLeaving(true)}>Delete my account</button>
      </section>
      {leaving && <DeleteAccount onClose={() => setLeaving(false)} />}
    </>
  )
}

function DeleteAccount({ onClose }: { onClose: () => void }) {
  const { me } = useSession()
  const { go, busy, error } = useAction(async (d: Record<string, string>) => {
    await api.deleteAccount({ password: d.password!, ...(d.code ? { code: d.code } : {}) })
    navigate('/')
    toast('Your account is deleted')
  })
  return (
    <Dialog title="Delete my account" onClose={onClose}>
      <form className="dialog-form" onSubmit={onSubmit(go)}>
        <p>This cannot be undone. The keys that decrypt your logs are destroyed with it.</p>
        <Field label="Password" name="password" type="password" autoComplete="current-password" required autoFocus />
        {me.user.two_factor && <Field label="Two-factor code" name="code" inputMode="numeric" autoComplete="one-time-code" required />}
        <Problem error={error} />
        <div className="actions end">
          <button type="button" className="btn" onClick={onClose}>Cancel</button>
          <button className="btn danger" disabled={busy}>Delete for good</button>
        </div>
      </form>
    </Dialog>
  )
}

const SCOPES: [Scope, string][] = [['ingest', 'Send logs'], ['query', 'Read logs, dashboards and monitors'], ['manage', 'Change datasets, dashboards and monitors']]

function Tokens() {
  const { manages } = useSession()
  const tokens = useLoad('tokens', (s) => api.tokens(s))
  const grants = useLoad('grants', (s) => api.grants(s))
  const [adding, setAdding] = useState(false)
  const [removing, setRemoving] = useState<{ id: string; name: string; app: boolean }>()
  const remove = useAction(async () => {
    if (removing!.app) await api.revokeGrant(removing!.id)
    else await api.revokeToken(removing!.id)
    ;(removing!.app ? grants : tokens).reload()
    setRemoving(undefined)
  })
  return (
    <>
      <p className="lead">For apps that send logs and for scripts. {manages ? 'You see the tokens of everyone in the organisation.' : 'You see your own tokens.'}</p>
      <button type="button" className="btn primary" onClick={() => setAdding(true)}>New token</button>
      <Problem error={tokens.error} />
      {tokens.data && tokens.data.length > 0 && (
        <div className="scroll-x section">
          <table className="table mono stacks">
            <thead><tr><th scope="col">Name</th><th scope="col">May</th><th scope="col">Datasets</th><th scope="col">Last used</th><th scope="col">Expires</th><th><span className="sr">Actions</span></th></tr></thead>
            <tbody>
              {tokens.data.map((t) => (
                <tr key={t.id}>
                  <td><b>{t.name}</b><span className="under">{t.prefix}… by {t.created_by ?? 'unknown'}</span></td>
                  <td data-label="May">{t.scopes.join(', ')}</td>
                  <td data-label="Datasets">{t.datasets?.length ? t.datasets.join(', ') : 'all'}</td>
                  <td data-label="Last used">{ago(t.last_used_at)}</td>
                  <td data-label="Expires">{t.expires_at ? day(t.expires_at) : 'never'}</td>
                  <td className="right"><button type="button" className="btn small" aria-label={`Delete ${t.name}`} onClick={() => setRemoving({ id: t.id, name: t.name, app: false })}>Delete</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <section className="section">
        <h2>Connected apps</h2>
        <p>Agents and other programs that signed in through the browser. <A href="/app/connect/agent">Connect one</A></p>
        <Problem error={grants.error} />
        {grants.data && grants.data.length > 0 && (
          <div className="scroll-x">
            <table className="table mono stacks">
              <thead><tr><th scope="col">App</th><th scope="col">May</th><th scope="col">Last used</th><th><span className="sr">Actions</span></th></tr></thead>
              <tbody>
                {grants.data.map((g) => (
                  <tr key={g.id}>
                    <td><b>{g.client_name}</b><span className="under">{g.redirect_host}{g.created_by ? `, by ${g.created_by}` : ''}</span></td>
                    <td data-label="May">{g.scopes.join(', ')}</td>
                    <td data-label="Last used">{ago(g.last_used_at)}</td>
                    <td className="right"><button type="button" className="btn small" aria-label={`Disconnect ${g.client_name}`} onClick={() => setRemoving({ id: g.id, name: g.client_name, app: true })}>Disconnect</button></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
      {adding && <NewToken onClose={() => { setAdding(false); tokens.reload() }} />}
      {removing && (
        <Confirm title={removing.app ? `Disconnect ${removing.name}` : `Delete ${removing.name}`} action={removing.app ? 'Disconnect' : 'Delete'} busy={remove.busy} error={remove.error} onConfirm={() => remove.go()} onClose={() => { setRemoving(undefined); remove.clear() }}>
          <p>Whatever uses it stops working at once.</p>
        </Confirm>
      )}
    </>
  )
}

function NewToken({ onClose }: { onClose: () => void }) {
  const { manages } = useSession()
  const datasets = useLoad('datasets', (s) => api.datasets(s))
  const [scopes, setScopes] = useState<Scope[]>(['ingest'])
  const [only, setOnly] = useState<string[]>([])
  const [token, setToken] = useState('')
  const { go, busy, error } = useAction(async (d: Record<string, string>) => {
    const t = await api.createToken({ name: d.name!, scopes, ...(only.length ? { datasets: only } : {}), ...(d.days ? { expires_in_days: Number(d.days) } : {}) })
    setToken(t.token)
  })
  const flip = <T,>(list: T[], x: T, on: boolean) => (on ? [...list, x] : list.filter((y) => y !== x))
  if (token) {
    return (
      <Dialog title="Your new token" onClose={onClose}>
        <p>Copy it now. Lens stores only a hash and cannot show it again.</p>
        <div className="fresh"><code>{token}</code><CopyButton text={token} className="btn primary" /></div>
        <div className="actions end"><button type="button" className="btn" onClick={onClose}>Done</button></div>
      </Dialog>
    )
  }
  return (
    <Dialog title="New token" onClose={onClose}>
      <form className="dialog-form" onSubmit={onSubmit(go)}>
        <Field label="Name" name="name" required maxLength={80} autoFocus autoComplete="off" placeholder="web production" />
        <fieldset className="choices">
          <legend className="label">It may</legend>
          {SCOPES.filter(([s]) => manages || s !== 'manage').map(([s, text]) => (
            <label key={s} className="check"><input type="checkbox" checked={scopes.includes(s)} onChange={(e) => setScopes(flip(scopes, s, e.target.checked))} /><span>{text} <span className="dim mono">{s}</span></span></label>
          ))}
        </fieldset>
        {(datasets.data?.length ?? 0) > 0 && (
          <fieldset className="choices">
            <legend className="label">Only these datasets</legend>
            {datasets.data!.map((d) => <label key={d.name} className="check"><input type="checkbox" checked={only.includes(d.name)} onChange={(e) => setOnly(flip(only, d.name, e.target.checked))} /><span className="mono">{d.name}</span></label>)}
            <p className="dim">Pick none to allow all, also new ones.</p>
          </fieldset>
        )}
        <Select label="Expires" name="days" defaultValue="" options={[['', 'Never'], ['1', 'In a day'], ['7', 'In a week'], ['30', 'In 30 days'], ['90', 'In 90 days'], ['365', 'In a year']]} />
        <Problem error={error} />
        <div className="actions end"><button className="btn primary" disabled={busy || !scopes.length}>Create token</button></div>
      </form>
    </Dialog>
  )
}

const ROLES: [Role, string][] = [['member', 'Member'], ['admin', 'Admin'], ['owner', 'Owner']]

function Members() {
  const { me, org, manages } = useSession()
  const members = useLoad('members', (s) => api.members(s))
  const invites = useLoad(manages ? 'invites' : null, (s) => api.invites(s))
  const [removing, setRemoving] = useState<Member>()
  const invite = useAction(async (d: Record<string, string>) => {
    await api.invite({ email: d.email!, role: d.role as Role })
    toast(`Invite sent to ${d.email}`)
    invites.reload()
  })
  const role = useAction(async (m: Member, r: Role) => {
    await api.setRole(m.user_id, r)
    members.reload()
  })
  const remove = useAction(async () => {
    await api.removeMember(removing!.user_id)
    if (removing!.user_id === me.user.id) location.assign('/app')
    else members.reload()
    setRemoving(undefined)
  })
  const revoke = (i: Invite) => api.revokeInvite(i.id).then(invites.reload, (e: unknown) => toast(asError(e).message))
  // Only owners manage owners.
  const mayChange = (m: Member) => org.role === 'owner' || (org.role === 'admin' && m.role !== 'owner')
  const roles = org.role === 'owner' ? ROLES : ROLES.slice(0, 2)
  return (
    <>
      <p className="lead">Members read and send logs. Admins also change datasets, monitors, dashboards and people. Owners can do everything.</p>
      {manages && (
        <form className="invite-form" onSubmit={(e) => { const f = e.currentTarget; onSubmit(async (d) => { if (await invite.go(d)) f.reset() })(e) }}>
          <Field label="Invite by email" name="email" type="email" required autoComplete="off" placeholder="grace@example.com" />
          <Select label="Role" name="role" options={roles} />
          <button className="btn primary" disabled={invite.busy}>Invite</button>
        </form>
      )}
      <Problem error={invite.error ?? role.error ?? members.error} />
      {members.data && (
        <div className="scroll-x section">
          <table className="table members">
            <thead><tr><th scope="col">Person</th><th scope="col">Role</th><th scope="col">Two-factor</th><th><span className="sr">Actions</span></th></tr></thead>
            <tbody>
              {members.data.map((m) => (
                <tr key={m.user_id}>
                  <td><b>{m.name}</b>{m.user_id === me.user.id && <span className="dim"> you</span>}<span className="under">{m.email}</span></td>
                  <td>{mayChange(m) ? <Select label={`Role of ${m.name}`} hideLabel className="small" value={m.role} disabled={role.busy} onChange={(e) => role.go(m, e.target.value as Role)} options={roles} /> : ROLES.find(([r]) => r === m.role)?.[1]}</td>
                  <td>{m.two_factor ? 'On' : <span className="dim">Off</span>}</td>
                  <td className="right">{(mayChange(m) || m.user_id === me.user.id) && <button type="button" className="btn small" onClick={() => setRemoving(m)}>{m.user_id === me.user.id ? 'Leave' : 'Remove'}</button>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {invites.data && invites.data.length > 0 && (
        <section className="section">
          <h2>Open invites</h2>
          <table className="table">
            <tbody>{invites.data.map((i) => <tr key={i.id}><td>{i.email}<span className="under">{i.role}, valid until {day(i.expires_at)}</span></td><td className="right"><button type="button" className="btn small" onClick={() => revoke(i)}>Withdraw</button></td></tr>)}</tbody>
          </table>
        </section>
      )}
      {removing && (
        <Confirm title={removing.user_id === me.user.id ? `Leave ${org.name}` : `Remove ${removing.name}`} action={removing.user_id === me.user.id ? 'Leave' : 'Remove'} busy={remove.busy} error={remove.error} onConfirm={() => remove.go()} onClose={() => { setRemoving(undefined); remove.clear() }}>
          <p>{removing.user_id === me.user.id ? 'You' : 'They'} lose access at once, and tokens {removing.user_id === me.user.id ? 'you' : 'they'} created here stop working.</p>
        </Confirm>
      )}
    </>
  )
}

function Usage() {
  const usage = useLoad('usage', (s) => api.usage(s))
  const datasets = useLoad('datasets', (s) => api.datasets(s))
  const u = usage.data
  if (!u) return <Problem error={usage.error} />
  const cap = u.limits.ingest_bytes_month
  const used = cap ? u.ingested_bytes / cap : 0
  const [y, m] = u.period.split('-').map(Number)
  const now = new Date()
  const days = new Date(y!, m!, 0).getDate()
  const pace = u.ingested_bytes / Math.max(0.5, now.getUTCDate() - 1 + now.getUTCHours() / 24) * days
  return (
    <>
      <p className="lead">{new Intl.DateTimeFormat('en-GB', { month: 'long', year: 'numeric' }).format(new Date(y!, m! - 1, 1))}, counted in UTC and before compression.</p>
      <dl className="facts">
        <div><dt>Sent</dt><dd>{bytes(u.ingested_bytes)} {cap && <small>of {bytes(cap)}</small>}</dd></div>
        <div><dt>Events</dt><dd>{count(u.ingested_events)}</dd></div>
        <div><dt>Stored on disk</dt><dd>{bytes(u.stored_bytes)}</dd></div>
        <div><dt>Longest retention</dt><dd>{u.limits.retention_days === null ? 'no limit' : `${u.limits.retention_days} days`}</dd></div>
        <div><dt>Datasets</dt><dd>{datasets.data?.length ?? ''} {u.limits.datasets !== null && <small>of {u.limits.datasets}</small>}</dd></div>
      </dl>
      {cap ? (
        <div className="quota">
          <div className="meter" role="meter" aria-label="Monthly quota used" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(Math.min(1, used) * 100)}><i className={used >= 1 ? 'full' : ''} style={{ width: `${Math.min(1, used) * 100}%` }} /></div>
          <p>{used >= 1 ? 'The logs of this month are used up. New events are refused until the first of next month. Searching keeps working.' : `${percent(used)} used. At this pace the month ends at ${bytes(pace)}${pace > cap ? ', which is too much for your plan' : ''}.`} {(used >= 1 || pace > cap) && <A href="/app/settings/plan">Get more</A>}</p>
        </div>
      ) : <p className="quota">There is no quota for this organisation.</p>}
    </>
  )
}

function Audit() {
  const { manages } = useSession()
  const [items, setItems] = useState<AuditEntry[]>([])
  const [end, setEnd] = useState(false)
  const first = useLoad(manages ? 'audit' : null, async (s) => {
    const page = await api.audit(undefined, 50, s)
    setItems(page)
    setEnd(page.length < 50)
    return true
  })
  const more = useAction(async () => {
    const page = await api.audit(items.at(-1)!.id)
    setItems([...items, ...page])
    setEnd(page.length < 50)
  })
  if (!manages) return <p className="lead">Only owners and admins can read the audit log.</p>
  return (
    <>
      <p className="lead">Sign-ins, tokens, members and every change to datasets, dashboards and monitors, newest first.</p>
      <Problem error={first.error ?? more.error} />
      <div className="scroll-x">
        <table className="table mono stacks">
          <thead><tr><th scope="col">Time</th><th scope="col">Who</th><th scope="col">What</th><th scope="col">Address</th></tr></thead>
          <tbody>
            {items.map((a) => (
              <tr key={a.id}>
                <td className="nowrap">{stamp(a.time)}</td>
                <td>{a.actor}{a.actor_kind && a.actor_kind !== 'session' && <span className="dim"> {a.actor_kind}</span>}</td>
                <td>{a.action} {a.target}{a.meta && Object.keys(a.meta).length > 0 && <span className="under">{Object.entries(a.meta).map(([k, v]) => `${k}: ${typeof v === 'string' ? v : JSON.stringify(v)}`).join(', ')}</span>}</td>
                <td>{a.ip}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {!end && items.length > 0 && <button type="button" className="btn after-table" disabled={more.busy} onClick={() => more.go()}>Show older</button>}
    </>
  )
}
