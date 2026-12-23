import { lazy, Suspense, useEffect, useRef, useState } from 'react'
import { APPS } from '../app/snippets'
import { Loupe } from '../brand'
import type { Step, Story } from '../demo/story'
import { write, type ExploreState } from '../explore/state'
import { useMedia, useTitle } from '../lib/hooks'
import { A } from '../router'
import { Code, Tabs } from '../ui'
import { SiteFoot, SiteHead } from './Site'
import './landing.css'

const loadExplore = () => import('../explore/Explore')
const Explore = lazy(() => loadExplore().then((m) => ({ default: m.Explore })))

export default function Landing() {
  useTitle('Lens')
  const [story, setStory] = useState<Story>()
  const still = useMedia('(prefers-reduced-motion: reduce)')
  const demo = useRef<HTMLElement>(null)
  const [view, setView] = useState({ turn: 0, search: '' })
  useEffect(() => {
    let gone = false
    void Promise.all([import('../demo/story'), loadExplore()]).then(([m]) => m.openStory()).then((s) => !gone && setStory(s))
    return () => {
      gone = true
    }
  }, [])
  const show = (s: Partial<ExploreState>) => {
    setView((v) => ({ turn: v.turn + 1, search: write(s) }))
    demo.current?.scrollIntoView({ block: 'start' })
    demo.current?.focus({ preventScroll: true })
  }
  const start = view.turn ? view.search : write({ q: "['shop']", live: !still })
  return (
    <>
      <SiteHead />
      <main id="main" tabIndex={-1} className="landing">
        <div className="opening">
          <div>
            <h1>Logs for you and your agents.</h1>
            <p>Send JSON from any language. Read it in the browser as it arrives. Let Claude, Codex or Cursor search the same logs over MCP and tell you what broke.</p>
            <div className="actions">
              <A className="btn primary" href="/signup">Create an account</A>
              <A className="btn" href="/docs/self-hosting">Run it yourself</A>
            </div>
          </div>
          <Loupe mood="idle" size={148} />
        </div>

        <section className="demo" aria-label="Lens with sample logs" ref={demo} tabIndex={-1}>
          <div className="demo-frame">
            {story && <Suspense><Explore key={view.turn} source={story.source} memory={start} /></Suspense>}
          </div>
          <p className="demo-note">This is Lens itself, running on the sample logs of a small shop inside your browser. Checkouts started to fail 24 minutes ago. Click a value to filter by it, drag over the bars to zoom, or open a red line.</p>
        </section>

        <Chapter title="Your agent sees the same logs" aside={<>Lens is an MCP server. <A href="/docs/agents">Connect an agent</A></>}>
          {story ? <Transcript story={story} onShow={show} /> : <p className="dim">Loading the sample logs</p>}
        </Chapter>

        <Chapter title="Sending logs" aside={<>Also Rust, Swift, Ruby, Java, PHP, .NET, Elixir and Vector. <A href="/docs/sdks">All SDKs</A></>}>
          <Send />
        </Chapter>

        <Chapter title="What it costs">
          <table className="ledger">
            <tbody>
              <tr><th scope="row">On lens.yves.computer</th><td>Free. 5 GB of logs per month before compression, kept for up to 30 days, in up to 20 datasets.</td></tr>
              <tr><th scope="row">Past 5 GB</th><td>New events are refused until the first of the next month. Searching keeps working. You cannot get a bill, because there is no paid plan.</td></tr>
              <tr><th scope="row">On your own server</th><td>Whatever the server costs. Lens is one process that writes to one directory. 2 cores and 4 GB of memory are enough to start. There is no database, queue or bucket to run next to it, and you set the limits.</td></tr>
            </tbody>
          </table>
        </Chapter>

        <Chapter title="How your logs are encrypted" aside={<A href="/docs/security">All of it, with the limits</A>}>
          <table className="ledger">
            <tbody>
              <tr><th scope="row">On the way</th><td>TLS 1.3. The key exchange combines X25519 with ML-KEM-768 when your client supports it, so traffic recorded today stays closed to a future quantum computer.</td></tr>
              <tr><th scope="row">On disk</th><td>AES-256-GCM with a separate key for every organisation. Those keys are wrapped with X25519 and ML-KEM-768. The root key lies outside of the data directory, so a stolen disk or backup shows no logs.</td></tr>
              <tr><th scope="row">When you delete</th><td>Deleting an organisation destroys its key.</td></tr>
              <tr><th scope="row">What it is not</th><td>End-to-end encryption. The server has to read your logs to search them, so whoever runs it could read them too. If that is a problem, run your own.</td></tr>
            </tbody>
          </table>
        </Chapter>

        <Chapter title="What Lens does not do">
          <ul className="plain">
            <li>Metrics and profiling. OpenTelemetry spans are stored as events and shown as a trace, and that is all.</li>
            <li>High availability. Lens runs on one machine. Backups are up to whoever runs it.</li>
            <li>Certificates for your auditor. There is no SOC 2 report and nobody outside has audited the code yet. It is <A href="/docs/security">described</A> and open.</li>
          </ul>
        </Chapter>

        <div className="closing">
          <h2>The first log takes about a minute.</h2>
          <div className="actions">
            <A className="btn primary" href="/signup">Create an account</A>
            <A className="btn" href="/docs/quickstart">Read the quickstart</A>
          </div>
        </div>
      </main>
      <SiteFoot />
    </>
  )
}

function Chapter({ title, aside, children }: { title: string; aside?: React.ReactNode; children: React.ReactNode }) {
  return (
    <section className="chapter">
      <div className="chapter-head">
        <h2>{title}</h2>
        {aside && <p>{aside}</p>}
      </div>
      <div className="chapter-body">{children}</div>
    </section>
  )
}

function Transcript({ story, onShow }: { story: Story; onShow: (s: Partial<ExploreState>) => void }) {
  return (
    <div className="transcript">
      <p className="said"><b>You</b><span>Some customers cannot check out. Find out why.</span></p>
      <ol>
        {story.steps.map((s, i) => <Call key={i} step={s} onShow={() => onShow(s.show)} />)}
      </ol>
      <div className="said">
        <b>Agent</b>
        <div>{story.answer.map((p) => <p key={p}>{p}</p>)}</div>
      </div>
      <p className="transcript-note">The tools are the ones Lens gives an agent. Their replies are shortened, and computed in your browser from the logs above.</p>
    </div>
  )
}

function Call({ step, onShow }: { step: Step; onShow: () => void }) {
  return (
    <li>
      <div className="call-head">
        <code><b>{step.tool}</b>{Object.entries(step.args).filter(([k]) => k !== 'query').map(([k, v]) => ` ${k}=${v}`)}</code>
        <button type="button" className="link" onClick={onShow}>Show this in Lens</button>
      </div>
      {step.args.query && <pre tabIndex={0}>{step.args.query}</pre>}
      {step.note && <p className="mono">{step.note}</p>}
      <div className="scroll-x" tabIndex={0} role="group" aria-label={`Reply of ${step.tool}`}>
        <table>
          <thead><tr>{step.head.map((h) => <th key={h} scope="col">{h}</th>)}</tr></thead>
          <tbody>{step.rows.map((r, y) => <tr key={y}>{r.map((c, x) => <td key={x}>{c}</td>)}</tr>)}</tbody>
        </table>
      </div>
    </li>
  )
}

const SHOWN = ['curl', 'javascript', 'python', 'go', 'otel', 'pipe']

function Send() {
  const [id, setId] = useState('curl')
  const app = APPS.find((a) => a.id === id)!
  const steps = app.steps({ origin: 'https://lens.yves.computer', token: '$LENS_TOKEN', dataset: 'web' })
  return (
    <div className="send">
      <Tabs label="Language" value={id} onChange={setId} options={APPS.filter((a) => SHOWN.includes(a.id)).map((a) => [a.id, a.name])} />
      {steps.map(([label, code]) => <div key={label}><p className="label">{label}</p><Code label={label}>{code}</Code></div>)}
      <p>The dataset <code>web</code> is created by the first event. Fields can be nested and need no schema. When the server answers, the event is on disk and can be searched.</p>
    </div>
  )
}
