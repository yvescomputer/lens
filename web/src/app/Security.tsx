import { useMemo, useState } from 'react'
import { encode } from 'uqr'
import { api, type SessionInfo } from '../api'
import { useAction, useLoad } from '../lib/hooks'
import { ago, day } from '../lib/time'
import { CodeField, NewPassword } from '../pages/Auth'
import { copy, CopyButton, Dialog, Field, onSubmit, Problem, toast } from '../ui'
import { useSession } from './session'

export default function Security() {
  const { me, reload } = useSession()
  const sessions = useLoad('sessions', (s) => api.sessions(s))
  const [dialog, setDialog] = useState<'on' | 'off' | 'codes' | ''>('')
  const password = useAction(async (d: Record<string, string>) => {
    await api.changePassword({ current: d.current!, new: d.new! })
    toast('Password changed. Other sessions are signed out')
    sessions.reload()
  })
  const end = useAction(async (s: SessionInfo) => {
    await api.endSession(s.id)
    sessions.reload()
  })
  const done = () => {
    setDialog('')
    reload()
  }
  return (
    <>
      <section>
        <h2 className="first">Two-factor sign-in</h2>
        <p className="lead">{me.user.two_factor ? 'On. Signing in needs a code from your authenticator app.' : 'Off. With it on, a stolen password is not enough to get in.'}</p>
        <div className="actions">
          {me.user.two_factor
            ? <><button type="button" className="btn" onClick={() => setDialog('codes')}>New recovery codes</button><button type="button" className="btn danger" onClick={() => setDialog('off')}>Turn off</button></>
            : <button type="button" className="btn primary" onClick={() => setDialog('on')}>Turn on</button>}
        </div>
      </section>
      <section className="section">
        <h2>Password</h2>
        <form className="form" onSubmit={(e) => { const f = e.currentTarget; onSubmit(async (d) => { if (await password.go(d)) f.reset() })(e) }}>
          <input type="hidden" name="username" autoComplete="username" value={me.user.email} readOnly />
          <Field label="Current password" name="current" type="password" autoComplete="current-password" required />
          <NewPassword label="New password" name="new" />
          <Problem error={password.error} />
          <div className="actions"><button className="btn" disabled={password.busy}>Change password</button></div>
        </form>
      </section>
      <section className="section">
        <h2>Where you are signed in</h2>
        <Problem error={sessions.error ?? end.error} />
        <ul className="sessions">
          {sessions.data?.map((s) => (
            <li key={s.id}>
              <div><b>{describe(s)}</b> {s.current && <span>This one</span>}<span className="under">{s.ip}, last used {ago(s.last_seen_at)}, signed in {day(s.created_at)}</span></div>
              {!s.current && <button type="button" className="btn small" disabled={end.busy} onClick={() => end.go(s)}>Sign out</button>}
            </li>
          ))}
        </ul>
      </section>
      {dialog === 'on' && <TurnOn onClose={() => setDialog('')} onDone={done} />}
      {(dialog === 'off' || dialog === 'codes') && <Reauth what={dialog} onClose={() => setDialog('')} onDone={done} />}
    </>
  )
}

export function describe(s: Pick<SessionInfo, 'client' | 'user_agent'>): string {
  if (s.client === 'cli') return 'Lens command line'
  if (s.client === 'ios') return 'Lens for iPhone'
  const ua = s.user_agent
  const browser = /Edg\//.test(ua) ? 'Edge' : /OPR\//.test(ua) ? 'Opera' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : 'Browser'
  const system = /iPhone|iPad/.test(ua) ? 'iOS' : /Android/.test(ua) ? 'Android' : /Mac OS X/.test(ua) ? 'macOS' : /Windows/.test(ua) ? 'Windows' : /Linux/.test(ua) ? 'Linux' : ''
  return system ? `${browser} on ${system}` : browser
}

function TurnOn({ onClose, onDone }: { onClose: () => void; onDone: () => void }) {
  const [setup, setSetup] = useState<{ secret: string; otpauth_uri: string }>()
  const [codes, setCodes] = useState<string[]>()
  const start = useAction(async (password: string) => setSetup(await api.setup2fa(password)))
  const enable = useAction(async (code: string) => setCodes((await api.enable2fa(code)).recovery_codes))
  if (codes) return <Codes codes={codes} onDone={onDone} />
  if (!setup) {
    return (
      <Dialog title="Turn on two-factor sign-in" onClose={onClose}>
        <form className="dialog-form" onSubmit={onSubmit((d) => start.go(d.password!))}>
          <Field label="Your password" name="password" type="password" autoComplete="current-password" required autoFocus />
          <Problem error={start.error} />
          <div className="actions end"><button className="btn primary" disabled={start.busy}>Continue</button></div>
        </form>
      </Dialog>
    )
  }
  return (
    <Dialog title="Turn on two-factor sign-in" onClose={onClose}>
      <form className="dialog-form two-factor" onSubmit={onSubmit((d) => enable.go(d.code!))}>
        <Qr text={setup.otpauth_uri} />
        <div>
          <p>Scan this with an authenticator app, such as 1Password, Google Authenticator or Apple Passwords.</p>
          <p className="dim">Cannot scan it? <a href={setup.otpauth_uri}>Open it on this device</a>, or type this key:</p>
          <p className="secret"><code>{setup.secret.replace(/(.{4})/g, '$1 ').trim()}</code> <CopyButton text={setup.secret} /></p>
        </div>
        <CodeField label="6 digits from the app" onFull={(c) => enable.go(c)} />
        <Problem error={enable.error} />
        <div className="actions end"><button className="btn primary" disabled={enable.busy}>Turn on</button></div>
      </form>
    </Dialog>
  )
}

/** Drawn in the browser: the secret never leaves the page. */
function Qr({ text }: { text: string }) {
  const { path, size } = useMemo(() => {
    const { data, size } = encode(text, { ecc: 'M', border: 2 })
    return { size, path: data.flatMap((row, y) => row.map((on, x) => (on ? `M${x} ${y}h1v1h-1z` : ''))).join('') }
  }, [text])
  return (
    <svg className="qr" viewBox={`0 0 ${size} ${size}`} role="img" aria-label="QR code for your authenticator app" shapeRendering="crispEdges">
      <path className="qr-paper" d={`M0 0h${size}v${size}H0z`} />
      <path className="qr-ink" d={path} />
    </svg>
  )
}

function Codes({ codes, onDone }: { codes: string[]; onDone: () => void }) {
  const text = codes.join('\n')
  const download = () => {
    const a = document.createElement('a')
    a.href = URL.createObjectURL(new Blob([`Lens recovery codes. Each works once.\n\n${text}\n`], { type: 'text/plain' }))
    a.download = 'lens-recovery-codes.txt'
    a.click()
    setTimeout(() => URL.revokeObjectURL(a.href), 1000)
  }
  return (
    <Dialog title="Save your recovery codes" onClose={onDone}>
      <p>If you lose your phone, one of these gets you in. Each works once. Lens shows them only now.</p>
      <ul className="codes">{codes.map((c) => <li key={c}>{c}</li>)}</ul>
      <div className="actions">
        <button type="button" className="btn" onClick={() => copy(text)}>Copy all</button>
        <button type="button" className="btn" onClick={download}>Download</button>
        <button type="button" className="btn primary" onClick={onDone}>I saved them</button>
      </div>
    </Dialog>
  )
}

function Reauth({ what, onClose, onDone }: { what: 'off' | 'codes'; onClose: () => void; onDone: () => void }) {
  const [codes, setCodes] = useState<string[]>()
  const { go, busy, error } = useAction(async (d: Record<string, string>) => {
    const b = { password: d.password!, code: d.code! }
    if (what === 'codes') setCodes((await api.recoveryCodes(b)).recovery_codes)
    else {
      await api.disable2fa(b)
      toast('Two-factor sign-in is off')
      onDone()
    }
  })
  if (codes) return <Codes codes={codes} onDone={onDone} />
  return (
    <Dialog title={what === 'off' ? 'Turn off two-factor sign-in' : 'New recovery codes'} onClose={onClose}>
      <form className="dialog-form" onSubmit={onSubmit(go)}>
        {what === 'codes' && <p>The old codes stop working.</p>}
        <Field label="Your password" name="password" type="password" autoComplete="current-password" required autoFocus />
        <Field label="Code from the app, or a recovery code" name="code" autoComplete="one-time-code" required />
        <Problem error={error} />
        <div className="actions end"><button className={what === 'off' ? 'btn danger' : 'btn primary'} disabled={busy}>{what === 'off' ? 'Turn off' : 'Make new codes'}</button></div>
      </form>
    </Dialog>
  )
}
