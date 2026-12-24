import { useEffect, useState, type ReactNode } from 'react'
import { api, type OAuthRequest, type Scope, type SessionResult } from '../api'
import { Loupe, Wordmark, type Mood } from '../brand'
import { useAction, useLoad, useTitle } from '../lib/hooks'
import { ago } from '../lib/time'
import { HOSTED } from '../lib/hosted'
import { A, navigate, safePath, useSearch } from '../router'
import { Field, onSubmit, Problem } from '../ui'
import './auth.css'

export default function Auth({ page }: { page: string }) {
  const params = new URLSearchParams(useSearch())
  switch (page) {
    case 'signup': return <SignUp params={params} />
    case 'verify': return <Verify params={params} />
    case 'forgot': return <Forgot />
    case 'reset': return <Reset params={params} />
    case 'oauth/consent': return <SignedIn><Consent id={params.get('request') ?? ''} /></SignedIn>
    case 'device': return <SignedIn><Device code={params.get('code') ?? params.get('user_code') ?? ''} /></SignedIn>
    case 'invite': return <SignedIn><Invite token={params.get('token') ?? ''} /></SignedIn>
    default: return <Login params={params} />
  }
}

function Frame({ title, children, foot, mood = 'idle' }: { title: string; children: ReactNode; foot?: ReactNode; mood?: Mood }) {
  useTitle(title)
  return (
    <div className="auth">
      <header><A href="/" aria-label="Lens, start page"><Wordmark height={26} title="" /></A></header>
      <main id="main" tabIndex={-1}>
        <div className="auth-title">
          <h1>{title}</h1>
          <Loupe mood={mood} size={76} />
        </div>
        {children}
        {foot && <div className="auth-foot">{foot}</div>}
      </main>
    </div>
  )
}

const withNext = (path: string, params: URLSearchParams, more: Record<string, string> = {}) => {
  const next = params.get('next')
  const p = new URLSearchParams({ ...more, ...(next ? { next } : {}) }).toString()
  return p ? `${path}?${p}` : path
}

const enter = (params: URLSearchParams, fallback = '/app') => navigate(safePath(params.get('next'), fallback), { replace: true })

function Login({ params }: { params: URLSearchParams }) {
  const [challenge, setChallenge] = useState('')
  const [email, setEmail] = useState(params.get('email') ?? '')
  const done = (r: SessionResult) => (r.status === 'ok' ? enter(params) : setChallenge(r.challenge))
  const { go, busy, error, clear } = useAction(async (d: Record<string, string>) => done(await api.login({ email: d.email!, password: d.password! })))
  if (challenge) return <TwoFactor challenge={challenge} onDone={done} onBack={() => { setChallenge(''); clear() }} />
  return (
    <Frame title="Sign in" foot={<p>No account yet? <A href={withNext('/signup', params)}>Create one</A></p>} mood={error ? 'alert' : 'idle'}>
      {params.get('next') && !error && <p className="auth-lead">Sign in to continue.</p>}
      {params.has('reset') && !error && <p className="notice" role="status">Your password is changed. Sign in with the new one.</p>}
      <form className="form" onSubmit={onSubmit(go)}>
        <Field label="Email" name="email" type="email" autoComplete="username" required autoFocus={!email} value={email} onChange={(e) => setEmail(e.target.value)} />
        <Field label="Password" name="password" type="password" autoComplete="current-password" required autoFocus={!!email} />
        <Problem error={error}>
          {error?.code === 'email_unverified' && <> <A href={withNext('/verify', params, { email })}>Enter the code</A></>}
        </Problem>
        <div className="actions between">
          <button className="btn primary" disabled={busy}>Sign in</button>
          <A href="/forgot">Forgot password</A>
        </div>
      </form>
    </Frame>
  )
}

function TwoFactor({ challenge, onDone, onBack }: { challenge: string; onDone: (r: SessionResult) => void; onBack: () => void }) {
  const [recovery, setRecovery] = useState(false)
  const { go, busy, error, clear } = useAction(async (code: string) => onDone(await api.login2fa({ challenge, code: code.trim() })))
  return (
    <Frame title="Two-factor code" mood={error ? 'alert' : 'idle'} foot={<button type="button" className="link" onClick={onBack}>Use another account</button>}>
      <p className="auth-lead">{recovery ? 'Enter one of the recovery codes you saved. Each works once.' : 'Enter the 6 digits from your authenticator app.'}</p>
      <form className="form" onSubmit={onSubmit((d) => go(d.code!))}>
        {recovery
          ? <Field key="r" label="Recovery code" name="code" required autoFocus autoComplete="off" autoCapitalize="none" spellCheck={false} />
          : <CodeField onFull={go} />}
        <Problem error={error} />
        <div className="actions between">
          <button className="btn primary" disabled={busy}>Continue</button>
          <button type="button" className="link" onClick={() => { setRecovery(!recovery); clear() }}>{recovery ? 'Use the app instead' : 'Use a recovery code'}</button>
        </div>
      </form>
    </Frame>
  )
}

/** Six digits that submit themselves once complete. */
export function CodeField({ onFull, label = 'Code', initial = '' }: { onFull?: (code: string) => void; label?: string; initial?: string }) {
  const [code, setCode] = useState(initial)
  return (
    <Field
      label={label}
      name="code"
      className="code-input"
      inputMode="numeric"
      autoComplete="one-time-code"
      pattern="\d{6}"
      title="6 digits"
      required
      autoFocus
      value={code}
      onChange={(e) => {
        const digits = e.target.value.replace(/\D/g, '')
        setCode(digits.slice(0, 6))
        // Also when a new code is pasted over a wrong one.
        if (digits.length === 6 && digits !== code) onFull?.(digits)
      }}
    />
  )
}

const MIN_PASSWORD = 12

export function NewPassword({ label = 'Password', name = 'password' }: { label?: string; name?: string }) {
  const [show, setShow] = useState(false)
  return (
    <div className="new-password">
      <Field label={label} name={name} type={show ? 'text' : 'password'} autoComplete="new-password" minLength={MIN_PASSWORD} maxLength={256} required help={`At least ${MIN_PASSWORD} characters. A few random words work well.`} />
      <button type="button" className="link" aria-pressed={show} onClick={() => setShow(!show)}>{show ? 'Hide' : 'Show'}</button>
    </div>
  )
}

function SignUp({ params }: { params: URLSearchParams }) {
  const { go, busy, error } = useAction(async (d: Record<string, string>) => {
    await api.signup({ email: d.email!, password: d.password!, name: d.name! })
    navigate(withNext('/verify', params, { email: d.email! }))
  })
  return (
    <Frame title="Create an account" mood={error ? 'alert' : 'idle'} foot={<p>Have an account? <A href={withNext('/login', params)}>Sign in</A></p>}>
      <form className="form" onSubmit={onSubmit(go)}>
        <Field label="Name" name="name" autoComplete="name" required maxLength={80} autoFocus />
        <Field label="Email" name="email" type="email" autoComplete="email" required defaultValue={params.get('email') ?? ''} help="We send a code to it. It is used for sign-in and alerts, nothing else." />
        <NewPassword />
        <Problem error={error} />
        <div className="actions"><button className="btn primary" disabled={busy}>Create account</button></div>
        {HOSTED && <p className="auth-note">With an account you agree to the <A href="/docs/terms">terms</A>. <A href="/docs/privacy">Privacy</A> says what we store.</p>}
      </form>
    </Frame>
  )
}

function Verify({ params }: { params: URLSearchParams }) {
  const email = params.get('email') ?? ''
  const linked = params.get('code') ?? ''
  const [sent, setSent] = useState('')
  const { go, busy, error } = useAction(async (code: string, address: string = email) => {
    const r = await api.verifyEmail({ email: address, code })
    if (r.status === 'ok') enter(params)
    else navigate(withNext('/login', params, { email: address }))
  })
  const resend = useAction(async () => {
    await api.resendCode(email)
    setSent('A new code is on its way. Older codes no longer work.')
  })
  return (
    <Frame title="Check your mail" mood={error ? 'alert' : 'idle'} foot={<p>Wrong address? <A href={withNext('/signup', params)}>Start again</A></p>}>
      <p className="auth-lead">{linked ? <>Confirm <b>{email}</b> to finish.</> : email ? <>We sent a 6-digit code to <b>{email}</b>. It is valid for 15 minutes.</> : 'Enter the address you signed up with and the code from the mail.'}</p>
      <form className="form" onSubmit={onSubmit((d) => go(d.code!, d.email ?? email))}>
        {!email && <Field label="Email" name="email" type="email" required autoComplete="email" />}
        <CodeField onFull={email ? (code) => go(code) : undefined} initial={linked} />
        <Problem error={error ?? resend.error} />
        {sent && !error && <p className="notice" role="status">{sent}</p>}
        <div className="actions between">
          <button className="btn primary" disabled={busy}>Confirm</button>
          {email && <button type="button" className="link" disabled={resend.busy} onClick={() => resend.go()}>Send a new code</button>}
        </div>
      </form>
    </Frame>
  )
}

function Forgot() {
  const [sent, setSent] = useState('')
  const { go, busy, error } = useAction(async (email: string) => {
    await api.forgot(email)
    setSent(email)
  })
  if (sent) {
    return (
      <Frame title="Check your mail" foot={<A href="/login">Back to sign in</A>}>
        <p className="auth-lead">If <b>{sent}</b> has an account, a link to set a new password is on its way.</p>
      </Frame>
    )
  }
  return (
    <Frame title="Forgot password" foot={<A href="/login">Back to sign in</A>}>
      <p className="auth-lead">We mail you a link to set a new one.</p>
      <form className="form" onSubmit={onSubmit((d) => go(d.email!))}>
        <Field label="Email" name="email" type="email" autoComplete="username" required autoFocus />
        <Problem error={error} />
        <div className="actions"><button className="btn primary" disabled={busy}>Send link</button></div>
      </form>
    </Frame>
  )
}

function Reset({ params }: { params: URLSearchParams }) {
  const token = params.get('token') ?? ''
  const { go, busy, error } = useAction(async (password: string) => {
    await api.reset({ token, password })
    navigate('/login?reset', { replace: true })
  })
  if (!token) {
    return (
      <Frame title="This link is not complete" mood="alert" foot={<A href="/login">Back to sign in</A>}>
        <p className="auth-lead">Open it again from the mail, or <A href="/forgot">get a new link</A>.</p>
      </Frame>
    )
  }
  return (
    <Frame title="Set a new password" mood={error ? 'alert' : 'idle'} foot={<A href="/forgot">Get a new link</A>}>
      <p className="auth-lead">This signs you out everywhere. Two-factor stays on.</p>
      <form className="form" onSubmit={onSubmit((d) => go(d.password!))}>
        <NewPassword label="New password" />
        <Problem error={error} />
        <div className="actions"><button className="btn primary" disabled={busy}>Set password</button></div>
      </form>
    </Frame>
  )
}

/** Consent pages act on the signed-in account, so they name it and send others to sign in first. */
function SignedIn({ children }: { children: ReactNode }) {
  const { data, error } = useLoad('me', (s) => api.me(s))
  const away = error?.status === 401
  useEffect(() => {
    if (away) navigate(`/login?next=${encodeURIComponent(location.pathname + location.search)}`, { replace: true })
  }, [away])
  if (away) return null
  if (error) return <Frame title="Something went wrong" mood="alert"><Problem error={error} /></Frame>
  return data ? <Who value={data.user.email}>{children}</Who> : null
}

function Who({ value, children }: { value: string; children: ReactNode }) {
  return (
    <>
      {children}
      <p className="auth-who">Signed in as {value}. <button type="button" className="link" onClick={() => void api.logout().catch(() => {}).then(() => navigate(`/login?next=${encodeURIComponent(location.pathname + location.search)}`))}>Use another account</button></p>
    </>
  )
}

const SCOPES: Record<Scope, string> = {
  query: 'Read your logs, dashboards and monitors',
  ingest: 'Send logs',
  manage: 'Create, change and delete datasets, dashboards and monitors',
}

const hostName = (host: string) => (/^(127\.0\.0\.1|\[::1\]|localhost)(:\d+)?$/.test(host) ? 'an app on this computer' : host)

function Consent({ id }: { id: string }) {
  const request = useLoad(id || null, (s) => api.oauthRequest(id, s))
  if (!id || request.error) {
    return (
      <Frame title="This request is over" mood="alert">
        <p className="auth-lead">Go back to the app and start connecting again.</p>
        <Problem error={request.error} />
      </Frame>
    )
  }
  return request.data ? <ConsentForm id={id} request={request.data} /> : null
}

function ConsentForm({ id, request }: { id: string; request: OAuthRequest }) {
  const [scopes, setScopes] = useState<Scope[]>(request.scopes)
  const { go, busy, error } = useAction(async (approve: boolean) => {
    const r = await api.answerOauth(id, { approve, scopes: approve ? scopes : [] })
    location.assign(r.redirect_to)
  })
  return (
    <Frame title={`Connect ${request.client_name}`}>
      <p className="auth-lead">
        An app that calls itself <b>{request.client_name}</b> asks for access to your logs. The answer goes to <b className="mono">{hostName(request.redirect_host)}</b>.
      </p>
      <form className="form" onSubmit={(e) => { e.preventDefault(); void go(true) }}>
        <fieldset className="scopes">
          <legend className="label">It may</legend>
          {request.scopes.map((s) => (
            <label key={s} className="check">
              <input type="checkbox" checked={scopes.includes(s)} onChange={(e) => setScopes(e.target.checked ? [...scopes, s] : scopes.filter((x) => x !== s))} />
              <span>{SCOPES[s]}</span>
            </label>
          ))}
        </fieldset>
        <p className="auth-note">Only allow this if you started it yourself. You can disconnect it at any time in Settings.</p>
        <Problem error={error} />
        <div className="actions">
          <button className="btn primary" disabled={busy || !scopes.length}>Allow</button>
          <button type="button" className="btn" disabled={busy} onClick={() => go(false)}>Deny</button>
        </div>
      </form>
    </Frame>
  )
}

function Device({ code: given }: { code: string }) {
  const [code, setCode] = useState(given)
  const [answer, setAnswer] = useState<'yes' | 'no'>()
  const device = useLoad(code || null, (s) => api.device(code, s))
  const { go, busy, error } = useAction(async (approve: boolean) => {
    await api.answerDevice(code, approve)
    setAnswer(approve ? 'yes' : 'no')
  })
  if (answer) {
    return (
      <Frame title={answer === 'yes' ? 'Connected' : 'Denied'} mood={answer === 'yes' ? 'happy' : 'idle'}>
        <p className="auth-lead">{answer === 'yes' ? 'Go back to the terminal. You can close this page.' : 'Nothing was connected. You can close this page.'}</p>
      </Frame>
    )
  }
  if (!code || device.error) {
    return (
      <Frame title="Connect a device" mood={device.error ? 'alert' : 'idle'}>
        <p className="auth-lead">Enter the code that your terminal or app shows.</p>
        <form className="form" onSubmit={onSubmit((d) => setCode(d.device!.trim().toUpperCase()))}>
          <Field label="Code" name="device" className="code-input" required autoFocus defaultValue={code} placeholder="ABCD-EFGH" autoCapitalize="characters" autoComplete="off" spellCheck={false} />
          <Problem error={device.error} />
          <div className="actions"><button className="btn primary">Continue</button></div>
        </form>
      </Frame>
    )
  }
  if (!device.data) return null
  return (
    <Frame title={`Connect ${device.data.client_name ?? 'this device'}`}>
      <p className="auth-lead">Your terminal must show this code. It gets the same access to your logs as you have.</p>
      <p className="big-code">{device.data.user_code || code}</p>
      <p className="auth-lead">Asked by {device.data.device || 'an unknown program'} at <span className="mono">{device.data.ip}</span>, {ago(device.data.created_at)}.</p>
      {!device.data.same_network && <p className="notice bad">This came from another network than yours. If nobody sat at that machine for you, deny it.</p>}
      <Problem error={error} />
      <div className="actions">
        <button type="button" className="btn primary" disabled={busy} onClick={() => go(true)}>The code matches, connect</button>
        <button type="button" className="btn" disabled={busy} onClick={() => go(false)}>Deny</button>
      </div>
    </Frame>
  )
}

function Invite({ token }: { token: string }) {
  const { go, busy, error } = useAction(async () => {
    const { org } = await api.acceptInvite(token)
    navigate(`/app?org=${org.id}`, { replace: true })
  })
  if (!token) {
    return (
      <Frame title="This link is not complete" mood="alert" foot={<A href="/app">Open Lens</A>}>
        <p className="auth-lead">Open it again from the invite mail, or ask for a new invite.</p>
      </Frame>
    )
  }
  return (
    <Frame title="Join an organisation" mood={error ? 'alert' : 'idle'}>
      <p className="auth-lead">You were invited to share someone’s logs on Lens. Accept to see their datasets, dashboards and monitors next to your own.</p>
      <Problem error={error} />
      <div className="actions">
        <button type="button" className="btn primary" disabled={busy} onClick={() => go()}>Accept invite</button>
        <A className="btn" href="/app">Not now</A>
      </div>
    </Frame>
  )
}
