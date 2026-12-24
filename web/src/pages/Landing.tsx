import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { APPS } from '../app/snippets'
import { Loupe } from '../brand'
import type { Step, Story } from '../demo/story'
import { write, type ExploreState } from '../explore/state'
import { useMedia, useTitle } from '../lib/hooks'
import { A, toPart } from '../router'
import { Code, Tabs } from '../ui'
import { openFacts } from './landing/facts'
import { Opening } from './landing/Opening'
import { Pricing } from './landing/Pricing'
import { Cipher, Setup, Squeeze } from './landing/Proof'
import { REPO, SiteFoot, SiteHead } from './Site'
import './landing.css'

const loadExplore = () => import('../explore/Explore')
const Explore = lazy(() => loadExplore().then((m) => ({ default: m.Explore })))

export default function Landing() {
  useTitle('Lens')
  useEffect(() => toPart(), [])
  const [story, setStory] = useState<Story>()
  const now = useMemo(() => Date.now(), [])
  const facts = useMemo(() => openFacts(now), [now])
  const still = useMedia('(prefers-reduced-motion: reduce)')
  const [plain, setPlain] = useState(false)
  const lost = useCallback(() => setPlain(true), [])
  const live = !still && !plain
  const demo = useRef<HTMLElement>(null)
  // Until someone uses the demo, the wheel moves the page and not the logs.
  const [held, setHeld] = useState(false)
  const [view, setView] = useState({ turn: 0, search: '' })
  useEffect(() => {
    let gone = false
    void Promise.all([import('../demo/story'), loadExplore()]).then(([m]) => m.openStory(now)).then((s) => !gone && setStory(s))
    return () => {
      gone = true
    }
  }, [now])
  useEffect(() => {
    const away = (e: PointerEvent) => !demo.current?.contains(e.target as Node) && setHeld(false)
    addEventListener('pointerdown', away)
    return () => removeEventListener('pointerdown', away)
  }, [])
  const reach = () => {
    demo.current?.scrollIntoView({ block: 'start' })
    demo.current?.focus({ preventScroll: true })
  }
  const show = (s: Partial<ExploreState>) => {
    setView((v) => ({ turn: v.turn + 1, search: write(s) }))
    reach()
  }
  const start = view.turn ? view.search : write({ q: "['shop']", live: !still })
  return (
    <>
      <SiteHead />
      <main id="main" tabIndex={-1} className="landing">
        <Opening facts={facts} live={live} onLost={lost} onTry={(search) => (search ? show({ q: `['shop']\n| search ${JSON.stringify(search)}`, live: false }) : reach())} />

        <section className={held ? 'demo held' : 'demo'} aria-labelledby="demo-title" ref={demo} tabIndex={-1} onPointerDown={() => setHeld(true)} onKeyDown={() => setHeld(true)}>
          <div className="demo-head">
            <h2 className="loud" id="demo-title">Now you look.</h2>
            <p>The real Lens app runs right here on the same sample logs: click a value to filter, drag the bars to zoom, or open a red line.</p>
          </div>
          <div className="demo-frame">
            {story && <Suspense><Explore key={view.turn} source={story.source} memory={start} /></Suspense>}
          </div>
        </section>

        <Chapter title="Your agent reads the same logs." aside={<>Connect Claude, Codex, Cursor or VS Code over MCP to run the exact five-call investigation shown here. <A href="/docs/agents">Connect an agent</A></>}>
          {story ? <Transcript story={story} onShow={show} /> : <p className="dim">Loading the sample logs</p>}
        </Chapter>

        <Setup />

        <Chapter title="Ten SDKs, or just curl." aside={<>Send logs from ten SDKs, OpenTelemetry or plain curl, and Lens creates the dataset on the first event with no schema. <A href="/docs/sdks">All SDKs</A></>}>
          <Send />
        </Chapter>

        <Squeeze />

        <Cipher text={facts.text} live={live} />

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

        <Pricing />

        <Chapter title="What Lens does not do.">
          <ul className="plain">
            <li>Metrics and profiling. OpenTelemetry spans are stored as events and shown as a trace, and that is all.</li>
            <li>High availability. Lens runs on one machine, with no replication. Backups are up to whoever runs it.</li>
            <li>Certificates for your auditor. There is no SOC 2 or ISO 27001 report, and nobody outside has audited the code yet. The <A href="/docs/security">security design</A> is documented and the <a href={REPO}>source code</a> is public.</li>
          </ul>
        </Chapter>

        <div className="closing">
          <h2 className="loud">First log in about a minute.</h2>
          <Loupe mood="happy" size={220} />
          <div className="actions">
            <A className="btn primary" href="/signup">Start free</A>
            <A className="btn" href="/docs/self-hosting">Run it yourself</A>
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
