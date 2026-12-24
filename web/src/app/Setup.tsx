import { useEffect, useMemo, useRef, useState } from 'react'
import { api, toEvents, type Dashboard, type Grant, type LogEvent, type Monitor, type Setup as Run, type SetupStep } from '../api'
import { Loupe } from '../brand'
import { exploreLink } from '../explore/state'
import { count, plural } from '../lib/format'
import { HOSTED } from '../lib/hosted'
import { useAction, useInterval, useLoad, useMedia, useTitle } from '../lib/hooks'
import { clock, clockMs } from '../lib/time'
import { sourceText } from '../lql/edit'
import { lineOf } from '../pages/landing/field'
import { A } from '../router'
import { Code, Confirm, CopyButton, Problem, Tabs } from '../ui'
import { hasLogs } from './App'
import { useSession } from './session'
import { headline, LIFE, madeAfter, quiet, stepsOf, working } from './setup-state'
import './setup.css'
import { openWall, wallOf, wrap, type Wall } from './wall'

/** The link that this tab made, and the setups that the person has put away. Only for this tab. */
const memory = {
  get<T>(key: string): T | undefined {
    try {
      return JSON.parse(sessionStorage.getItem(key) ?? 'null') ?? undefined
    } catch {
      return undefined
    }
  },
  set(key: string, value: unknown) {
    try {
      sessionStorage.setItem(key, JSON.stringify(value))
    } catch {
      // Then a reload makes a new link.
    }
  },
}

export default function Setup() {
  const datasets = useLoad('datasets', (s) => api.datasets(s))
  const runs = useLoad('setups', (s) => api.setups(s))
  if (!datasets.data || !runs.data) return <Problem error={datasets.error ?? runs.error} />
  return <Follow first={runs.data} fresh={!hasLogs(datasets.data)} />
}

interface Seen {
  events: LogEvent[]
  total: number
  first: string
}

function Follow({ first, fresh }: { first: Run[]; fresh: boolean }) {
  const { org, manages } = useSession()
  const [runs, setRuns] = useState(first)
  const [link, setLink] = useState(() => memory.get<Run>(`setup.${org.id}`))
  const [past, setPast] = useState(() => memory.get<string[]>('setup.past') ?? [])
  const [manage, setManage] = useState(manages && (link?.manage ?? fresh))
  const [seen, setSeen] = useState<Seen>()
  const now = Date.now()

  const mine = runs.find((r) => r.id === link?.id)
  const run = [mine, ...runs].find((r) => r?.claimed_at && now - Date.parse(r.claimed_at) < LIFE && !past.includes(r.id))
  const open = !run && !!mine && !mine.claimed_at && Date.parse(mine.expires_at) > now
  const expired = !run && !!link && !open
  const at = run && working(run)

  const keep = (next: Run) => {
    memory.set(`setup.${org.id}`, next)
    setLink(next)
    setRuns((all) => [next, ...all])
  }
  const start = useAction(async (may: boolean) => {
    const old = open ? link!.id : ''
    keep(await api.startSetup(may))
    // Nobody has the link with the other rights, unless they copied it a moment ago.
    if (old) await api.endSetup(old).catch(() => {})
  })
  const begun = useRef(false)
  useEffect(() => {
    if (run || open || begun.current) return
    begun.current = true
    void start.go(manage)
  })

  const look = async () => {
    setRuns(await api.setups())
    if (!run) return
    const there = (await api.datasets()).find((d) => d.name === run.app)
    if (!there?.stats?.events) return
    const range = { start: run.claimed_at!, end: 'now' }
    const events = toEvents(await api.query({ query: `${sourceText(run.app)}\n| sort by _time desc`, limit: 80, ...range })) ?? []
    if (!events.length || (seen && events[0]!._id === seen.events[0]?._id)) return
    const sum = await api.query({ query: `${sourceText(run.app)}\n| summarize n = count(), first = min(_time)`, ...range })
    setSeen({ events, total: Number(sum.rows[0]?.[0] ?? events.length), first: String(sum.rows[0]?.[1] ?? events.at(-1)!._time) })
  }
  // A failed look is tried again with the next one.
  useInterval(() => void look().catch(() => {}), run ? (at ? 1500 : 5000) : open ? 1500 : null)

  const again = () => {
    const next = [...past, run!.id].slice(-20)
    memory.set('setup.past', next)
    setPast(next)
    setSeen(undefined)
    void start.go(manage)
  }

  const title = headline(run, seen?.total ?? 0, expired && !start.busy)
  useTitle(title.replace(/\.$/, ''))
  return (
    <>
      <TheWall title={title} busy={!!run && !!at} events={seen?.events} notes={run?.steps} url={open ? link?.url : undefined} />
      <div className="page setup-page">
        {run
          ? <Progress run={run} seen={seen} onAgain={again} onEnd={() => { memory.set(`setup.${org.id}`, null); setSeen(undefined); again() }} />
          : <Hand
              link={open ? link! : undefined} busy={start.busy} manage={manage} may={manages}
              onManage={(may) => { setManage(may); void start.go(may) }} onNew={() => start.go(manage)}
            />}
        <Problem error={start.error} />
      </div>
    </>
  )
}

/** The headline on a wall of small letters: first the page that the agent reads, then the logs that come in. */
function TheWall({ title, busy, events, notes, url }: { title: string; busy: boolean; events?: LogEvent[]; notes?: Run['steps']; url?: string }) {
  const root = useRef<HTMLElement>(null)
  const wall = useRef<Wall>(undefined)
  const still = useMedia('(prefers-reduced-motion: reduce)')
  const [lost, setLost] = useState(false)
  const [guide, setGuide] = useState<string>()
  const live = !still && !lost
  // Reading the page changes nothing, only claiming its code does.
  useEffect(() => {
    if (!url) return
    const abort = new AbortController()
    fetch(new URL(url).pathname, { signal: abort.signal }).then((r) => (r.ok ? r.text() : '')).then(setGuide, () => {})
    return () => abort.abort()
  }, [url])
  const text = useMemo(() => {
    if (events?.length) return wallOf(events)
    return wrap(guide || (notes?.length ? notes.map((n) => `${n.step}: ${n.note}`).join(' ') : 'Set up Lens in this project.'))
  }, [events, guide, notes?.length])

  const latest = useRef({ title, text })
  latest.current = { title, text }
  useEffect(() => {
    if (!live) return
    const opened = openWall(root.current!, latest.current.title, latest.current.text, () => setLost(true))
    wall.current = opened
    if (!opened) setLost(true)
    return () => {
      wall.current = undefined
      opened?.close()
    }
  }, [live])
  useEffect(() => wall.current?.say(title), [title])
  useEffect(() => wall.current?.busy(busy), [busy, live])
  useEffect(() => wall.current?.write(text), [text])
  const newest = events?.[0]
  useEffect(() => {
    if (!newest) return
    wall.current?.wave()
    wall.current?.light(clockMs(newest._time))
    const t = setTimeout(() => wall.current?.light(''), 1800)
    return () => clearTimeout(t)
  }, [newest?._id])
  return (
    <section className={live ? 'wall live' : 'wall'} ref={root}>
      {live && <canvas aria-hidden="true" />}
      <h1 aria-live="polite">{title.replace(/\.$/, '')}<span className="stop">.</span></h1>
      <div className="perch">{!live && <Loupe mood={newest ? 'happy' : busy ? 'searching' : 'idle'} size={220} />}</div>
    </section>
  )
}

const WAYS: [string, string, (prompt: string) => string][] = [
  ['any', 'Any agent', (p) => p],
  ['claude', 'Claude Code', (p) => `claude "${p}"`],
  ['codex', 'Codex', (p) => `codex "${p}"`],
]

function Hand({ link, busy, manage, may, onManage, onNew }: { link?: Run; busy: boolean; manage: boolean; may: boolean; onManage: (may: boolean) => void; onNew: () => void }) {
  const [way, setWay] = useState('any')
  const minutes = link ? Math.max(1, Math.round((Date.parse(link.expires_at) - Date.now()) / 6e4)) : 0
  const line = link ? WAYS.find(([id]) => id === way)![2](link.prompt!) : ''
  if (!link && !busy) {
    return (
      <div className="hand">
        <div>
          <p className="lead">A link works for 30 minutes, so an old one left in a chat cannot be used.</p>
          <button type="button" className="btn primary large" onClick={onNew}>Make a new link</button>
        </div>
      </div>
    )
  }
  return (
    <div className="hand">
      <section aria-label="What to give to your agent">
        <Tabs label="How do you start your agent?" value={way} options={WAYS.map(([id, name]) => [id, name])} onChange={setWay} />
        <p className="prompt-line" aria-busy={!link}>{line || ' '}</p>
        <div className="actions">
          <CopyButton key={line} className="btn primary large" label={way === 'any' ? 'Copy the prompt' : 'Copy the command'} text={line} />
          <p className="dim">{way === 'any' ? 'Paste it into your coding agent in your project folder.' : 'Run it in your project folder.'} This link works once, for the next {plural(minutes, 'minute')}.</p>
        </div>
        {may && (
          <label className="check">
            <input type="checkbox" checked={manage} disabled={busy} onChange={(e) => onManage(e.target.checked)} />
            <span>Allow it to create a monitor and a dashboard</span>
          </label>
        )}
      </section>
      <aside>
        <h2>What it will do</h2>
        <ol>
          <li>Read your code and add logging where it helps.</li>
          <li>Start the app, trigger one real event, and read it back from Lens.</li>
          {manage && <li>Create a dashboard and a monitor that emails you.</li>}
          <li>Leave you three questions about your app, ready to run.</li>
        </ol>
        <p className="dim">It is told not to commit, push or deploy. It gets a token that can only send logs, and a temporary token for itself that expires after two hours. {link && <a href={new URL(link.url!).pathname} target="_blank" rel="noreferrer">Read the agent instructions</a>}</p>
      </aside>
    </div>
  )
}

const NAMES: Record<SetupStep, string> = {
  look: 'Read the code',
  install: 'Add logging',
  event: 'Prove it with a real event',
  watch: 'Set up a monitor and a dashboard',
  done: 'Leave you some questions',
}

function Progress({ run, seen, onAgain, onEnd }: { run: Run; seen?: Seen; onAgain: () => void; onEnd: () => void }) {
  const [ending, setEnding] = useState(false)
  const end = useAction(async () => {
    await api.endSetup(run.id)
    setEnding(false)
    onEnd()
  })
  const at = working(run)
  const all = stepsOf(run)
  const silent = quiet(run, Date.now())
  const last = at ? all.indexOf(at) : all.length
  // Made since the setup began and about this app, whoever made them.
  const made = useLoad(run.manage ? `made ${run.steps.length}` : null, async (s) => {
    const [monitors, dashboards] = await Promise.all([api.monitors(s), api.dashboards(s)])
    const about = (query: string) => query.includes(`['${run.app}']`)
    return {
      monitors: monitors.filter((m) => madeAfter(m.id, run.id) && about(m.query)),
      dashboards: dashboards.filter((d) => madeAfter(d.id, run.id) && d.panels.some((p) => about(p.query))),
    }
  })
  return (
    <>
      {!at && <Ready run={run} seen={seen} />}
      {!run.same_network && (
        <div className="notice bad" role="alert">
          {run.agent} is on a different network from you. That is normal for a cloud agent. If you did not start it, end this setup.
        </div>
      )}
      <div className="follow">
        <ol className="trail" aria-label="What the agent has done">
          {all.map((step, i) => {
            const notes = run.steps.filter((s) => s.step === step)
            const state = i < last ? 'past' : i === last ? 'now' : 'next'
            return (
              <li key={step} data-state={state} aria-current={state === 'now' ? 'step' : undefined}>
                <h2>{NAMES[step]}</h2>
                {notes.map((n) => <p key={n.time} className="note"><time dateTime={n.time}>{clock(n.time)}</time> <q>{n.note}</q></p>)}
                {step === 'event' && seen && <Arrived run={run} seen={seen} />}
                {step === 'watch' && made.data && <Made {...made.data} />}
                {state === 'now' && silent > 0 && <p className="note"><b>No updates for {plural(silent, 'minute')}.</b> It may be waiting for your reply. Check your agent.</p>}
              </li>
            )
          })}
        </ol>
        <aside className="who">
          <h2>{run.agent}</h2>
          <dl>
            <div><dt>App and dataset</dt><dd>{run.app}</dd></div>
            <div><dt>Connected at</dt><dd>{clock(run.claimed_at!)}</dd></div>
            <div><dt>Agent token expires at</dt><dd>{clock(Date.parse(run.claimed_at!) + LIFE)}</dd></div>
          </dl>
          <p className="dim">Quoted lines come from the agent. Lens checked everything else itself.</p>
          <div className="actions">
            {!at && <button type="button" className="btn" onClick={onAgain}>Set up another app</button>}
            <button type="button" className="btn" onClick={() => setEnding(true)}>End this setup</button>
          </div>
        </aside>
      </div>
      {ending && (
        <Confirm title="End this setup" action="End setup" busy={end.busy} error={end.error} onConfirm={() => end.go()} onClose={() => setEnding(false)}>
          <p>Both tokens given to {run.agent} will stop working right away, including the one {run.app} uses to send logs. Logs already stored stay.</p>
        </Confirm>
      )}
    </>
  )
}

function Arrived({ run, seen }: { run: Run; seen: Seen }) {
  return (
    <div className="arrived-now">
      <p><b>{seen.total === 1 ? 'One event has' : `${count(seen.total)} events have`} arrived</b>, the first at {clock(seen.first)}. <A href={exploreLink({ q: sourceText(run.app), live: true })}>Watch live</A></p>
      <ul>{seen.events.slice(0, 4).map((e) => <li key={e._id}>{lineOf(e)}</li>)}</ul>
    </div>
  )
}

function Made({ monitors, dashboards }: { monitors: Monitor[]; dashboards: Dashboard[] }) {
  if (!monitors.length && !dashboards.length) return null
  return (
    <ul className="made">
      {monitors.map((m) => <li key={m.id}><A href={`/app/monitors/${m.id}`}>{m.name}</A> <span className="dim">monitor, {m.state === 'pending' ? 'not checked yet' : m.state}</span></li>)}
      {dashboards.map((d) => <li key={d.id}><A href={`/app/dashboards/${d.id}`}>{d.name}</A> <span className="dim">dashboard, {plural(d.panels.length, 'panel')}</span></li>)}
    </ul>
  )
}

const asks = (app: string) => [
  `What is slow in ${app} right now? Use Lens.`,
  `Something broke in ${app}. Find the first failure and what changed before it. Use Lens.`,
  `Compare ${app} since the last deploy with the hour before. Is it safe to stay? Use Lens.`,
]

/** What to do with it, once the agent is done. */
function Ready({ run, seen }: { run: Run; seen?: Seen }) {
  const { manages } = useSession()
  const grants = useLoad('grants', (s) => api.grants(s))
  useInterval(grants.reload, grants.data?.length ? null : 5000)
  const [token, setToken] = useState('')
  const make = useAction(async () => setToken((await api.createToken({ name: `${run.app} production`, scopes: ['ingest'], datasets: [run.app] })).token))
  const connected = grants.data?.filter((g: Grant) => g.scopes.includes('query')) ?? []
  const env = [`LENS_TOKEN=${token}`, `LENS_DATASET=${run.app}`, ...(HOSTED ? [] : [`LENS_URL=${location.origin}`])].join('\n')
  return (
    <div className="ready">
      {!seen && (
        <div className="notice" role="status">
          Your agent says it is done, but no logs have arrived in {run.app} yet. Start the app and use it once. This page updates on its own. If it stays empty, ask your agent: <q>Lens has received no logs from {run.app}. Find out why.</q>
        </div>
      )}
      {run.questions.length > 0 && (
        <section aria-labelledby="asked">
          <h2 id="asked">Questions about {run.app}</h2>
          <ul className="questions">
            {run.questions.map((q) => <li key={q.ask + q.query}><A href={exploreLink({ q: q.query })}><b>{q.ask}</b><code>{q.query.replace(/\s+/g, ' ')}</code></A></li>)}
          </ul>
        </section>
      )}
      <div className="next">
        <section>
          <h2>Ask your agent instead</h2>
          {connected.length > 0
            ? <p>{connected.map((g) => g.client_name).join(' and ')} can read these logs from any session. Try one of these.</p>
            : <p>If your agent added Lens to its tools, sign in once to finish connecting: in Claude Code, type <code>/mcp</code> and pick lens. <A href="/app/connect/agent">Other agents</A></p>}
          <ul className="asks">{asks(run.app).map((a) => <li key={a}><q>{a}</q><CopyButton text={a} /></li>)}</ul>
        </section>
        <section>
          <h2>Take it to production</h2>
          <p>The app on your computer has its own token. Give production a separate one so you can revoke either one on its own.</p>
          {token
            ? <><Code label="Variables for production">{env}</Code><p className="dim">It can only send logs to {run.app}. Lens shows this token only once.</p></>
            : <button type="button" className="btn" disabled={make.busy} onClick={() => make.go()}>Create production token</button>}
          <Problem error={make.error} />
          {manages && <p className="dim">People who should see this too? <A href="/app/settings/members">Invite them</A></p>}
        </section>
      </div>
    </div>
  )
}
