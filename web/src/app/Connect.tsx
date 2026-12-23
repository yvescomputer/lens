import { useEffect, useRef, useState } from 'react'
import { api, toEvents, type LogEvent } from '../api'
import { Loupe } from '../brand'
import { exploreLink } from '../explore/state'
import { useAction, useInterval, useLoad, useTitle } from '../lib/hooks'
import { clock } from '../lib/time'
import { sourceText } from '../lql/edit'
import { A, navigate, useSearch } from '../router'
import { Code, CopyButton, Field, Problem, Tabs } from '../ui'
import Setup from './Setup'
import { AGENTS, APPS, NO_TOKEN, type Snippet } from './snippets'
import './connect.css'

const KINDS = ['setup', 'app', 'agent'] as const

export default function Connect({ kind }: { kind: string }) {
  const shown = KINDS.find((k) => k === kind) ?? 'setup'
  useTitle(shown === 'agent' ? 'Connect an agent' : 'Connect an app')
  return (
    <>
      <div className="connect-tabs">
        <Tabs
          label="How do you want to connect?"
          className="tabs big"
          value={shown}
          options={[['setup', 'Let your agent do it'], ['app', 'Do it yourself'], ['agent', 'Only read logs']]}
          onChange={(k) => navigate(k === 'setup' ? '/app/connect' : `/app/connect/${k}`, { replace: true })}
        />
      </div>
      {shown === 'setup' ? <Setup /> : (
        <div className="page connect">
          <h1 className="sr">{shown === 'agent' ? 'Connect an agent' : 'Connect an app'}</h1>
          {shown === 'agent' ? <Agent /> : <App />}
        </div>
      )}
    </>
  )
}

function Steps({ snippet, ...target }: { snippet: Snippet; origin: string; token: string; dataset: string }) {
  return (
    <>
      {snippet.steps(target).map(([label, code]) => (
        <div key={label} className="snippet">
          <p>{label}</p>
          <Code label={label}>{code}</Code>
        </div>
      ))}
      <p className="dim">More in the <A href={`/docs/${snippet.docs}`}>docs</A>.</p>
    </>
  )
}

const NAME = /^[a-z0-9][a-z0-9_-]{0,62}$/

function App() {
  const wanted = new URLSearchParams(useSearch()).get('dataset')
  const datasets = useLoad('datasets', (s) => api.datasets(s))
  const [typed, setTyped] = useState<string>()
  const [lang, setLang] = useState('curl')
  const [token, setToken] = useState<{ value: string; dataset: string }>()
  const dataset = typed ?? wanted ?? datasets.data?.[0]?.name ?? 'web'
  const valid = NAME.test(dataset)
  const create = useAction(async () => {
    const t = await api.createToken({ name: `${dataset} logs`, scopes: ['ingest'] })
    setToken({ value: t.token, dataset })
  })
  const snippet = APPS.find((s) => s.id === lang)!
  if (!datasets.data && !datasets.error) return null
  return (
    <div className="connect-body">
      <ol className="steps">
        <li>
          <h2>Make a token</h2>
          <div className="token-form">
            <Field label="Dataset" value={dataset} onChange={(e) => setTyped(e.target.value.toLowerCase().trim())} list="datasets" autoComplete="off" autoCapitalize="none" spellCheck={false} problem={valid ? undefined : 'Use a-z, 0-9, _ and -'} />
            <datalist id="datasets">{datasets.data?.map((d) => <option key={d.name} value={d.name} />)}</datalist>
            <button type="button" className={token ? 'btn' : 'btn primary'} disabled={!valid || create.busy} onClick={() => create.go()}>{token ? 'Make another' : 'Create token'}</button>
          </div>
          {token
            ? <div className="fresh-token"><code>{token.value}</code><CopyButton text={token.value} /><p className="dim">It is in the code below. Lens shows it only now, and it can send logs but not read them.</p></div>
            : <p className="dim">The dataset is created with the first event. The token goes straight into the code below.</p>}
          <Problem error={create.error} />
        </li>
        <li>
          <h2>Send a log</h2>
          <Tabs label="Language" value={lang} options={APPS.map((s) => [s.id, s.name])} onChange={setLang} />
          <Steps snippet={snippet} origin={location.origin} token={token?.value ?? 'lens_YOUR_TOKEN'} dataset={valid ? dataset : 'web'} />
        </li>
      </ol>
      <Listen dataset={valid ? dataset : ''} known={datasets.data?.find((d) => d.name === dataset)?.stats?.events ?? 0} />
    </div>
  )
}

/** Waits for the first event and shows it, so there is no doubt that it worked. */
function Listen({ dataset, known }: { dataset: string; known: number }) {
  const [events, setEvents] = useState<LogEvent[]>([])
  const seen = useRef(known)
  useEffect(() => {
    seen.current = known
    setEvents([])
  }, [dataset, known])
  const look = async () => {
    if (!dataset) return
    const now = (await api.datasets()).find((d) => d.name === dataset)?.stats?.events ?? 0
    if (now <= seen.current) return
    const r = await api.query({ query: `${sourceText(dataset)}\n| sort by _time desc`, start: 'now-1h', end: 'now', limit: 6 })
    seen.current = now
    setEvents(toEvents(r) ?? [])
  }
  // A failed look is tried again with the next one.
  useInterval(() => void look().catch(() => {}), 2000)
  const test = useAction(async () => {
    await api.ingest(dataset, [{ level: 'info', service: 'browser', message: 'Hello from the Lens web app', page: location.pathname }])
    await look()
  })
  const arrived = events.length > 0
  return (
    <aside className="listen" aria-live="polite">
      <Loupe mood={arrived ? 'happy' : 'asleep'} size={132} />
      {arrived ? (
        <>
          <h2>It works</h2>
          <ul className="arrived">
            {events.map((e) => <li key={e._id}><span className="dim">{clock(e._time)}</span> <b>{e.service}</b> {e.message}</li>)}
          </ul>
          <A className="btn primary" href={exploreLink({ q: sourceText(dataset) })}>Open {dataset} in Explore</A>
          <A className="btn" href="/app/connect/agent">Connect an agent</A>
        </>
      ) : (
        <>
          <h2>Waiting for the first event{known ? ' from you' : ''}</h2>
          <p>This page notices by itself. No terminal at hand?</p>
          <button type="button" className="btn" disabled={!dataset || test.busy} onClick={() => test.go()}>Send a test log from here</button>
          <Problem error={test.error} />
        </>
      )}
    </aside>
  )
}

const QUESTION = 'What went wrong in the last 24 hours? Use Lens.'

function Agent() {
  const [which, setWhich] = useState('claude-code')
  const [token, setToken] = useState<{ id: string; value: string }>()
  const [arrived, setArrived] = useState('')
  const before = useRef<Set<string>>(undefined)
  const snippet = AGENTS.find((s) => s.id === which)!
  const create = useAction(async () => {
    const t = await api.createToken({ name: `${snippet.name} agent`, scopes: ['query'] })
    setToken({ id: t.id, value: t.token })
  })
  const look = async () => {
    const grants = await api.grants()
    before.current ??= new Set(grants.map((g) => g.id))
    const fresh = grants.find((g) => !before.current!.has(g.id))
    if (fresh) setArrived(fresh.client_name)
    else if (token && (await api.tokens()).find((t) => t.id === token.id)?.last_used_at) setArrived(snippet.name)
  }
  useEffect(() => void look().catch(() => {}), [])
  useInterval(() => void look().catch(() => {}), arrived ? null : 3000)
  const plain = NO_TOKEN.has(which)
  return (
    <div className="connect-body">
      <ol className="steps">
        <li>
          <h2>Add Lens to your agent</h2>
          <Tabs label="Agent" value={which} options={AGENTS.map((s) => [s.id, s.name])} onChange={setWhich} />
          <Steps snippet={snippet} origin={location.origin} token={plain ? '' : (token?.value ?? '')} dataset="" />
          {!plain && !token && <p className="dim">No browser where the agent runs? <button type="button" className="link" disabled={create.busy} onClick={() => create.go()}>Use a read-only token instead</button></p>}
          {!plain && token && <p className="dim">The token can read logs and change nothing. Lens shows it only now. <button type="button" className="link" onClick={() => setToken(undefined)}>Use the browser sign-in instead</button></p>}
          <Problem error={create.error} />
        </li>
        <li>
          <h2>Ask it something</h2>
          <Code label="First question">{QUESTION}</Code>
          <p className="dim">For an agent that should also know how to add logging to your code, there is a <a href="/skill.md">skill file</a>.</p>
        </li>
      </ol>
      <aside className="listen" aria-live="polite">
        <Loupe mood={arrived ? 'happy' : 'asleep'} size={132} />
        {arrived ? (
          <>
            <h2>{arrived} is connected</h2>
            <p>You can disconnect it at any time in <A href="/app/settings/tokens">Settings</A>.</p>
          </>
        ) : (
          <>
            <h2>Waiting for your agent</h2>
            <p>It sees what you may see. When you sign in, you choose if it may only read or also create monitors and dashboards.</p>
          </>
        )}
      </aside>
    </div>
  )
}
