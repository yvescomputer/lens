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
            <p>The real app, on the same logs. Click anything.</p>
          </div>
          <div className="demo-frame">
            {story && <Suspense><Explore key={view.turn} source={story.source} memory={start} /></Suspense>}
          </div>
        </section>

        <Chapter title="Your agent reads the same logs." aside={<A href="/docs/agents">Connect an agent</A>}>
          {story ? <Transcript story={story} onShow={show} /> : <p className="dim">Loading the sample logs</p>}
        </Chapter>

        <Setup />

        <Chapter title="Ten SDKs, or just curl." aside={<A href="/docs/sdks">All SDKs</A>}>
          <Send />
        </Chapter>

        <Squeeze />

        <Cipher text={facts.text} live={live} />

        <Pricing />

        <Chapter title="What Lens does not do.">
          <ul className="plain">
            <li>Metrics or profiling.</li>
            <li>High availability. It runs on one machine.</li>
            <li>End-to-end encryption. The server reads logs to search them.</li>
            <li>SOC 2, ISO 27001 or an outside audit. The <a href={REPO}>source</a> is public.</li>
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
      <p className="transcript-note">Real tools, shortened replies.</p>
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
      <p>No schema. No setup.</p>
    </div>
  )
}
