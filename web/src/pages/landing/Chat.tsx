import { useEffect, useRef, useState } from 'react'
import type { Step, Story, Turn } from '../../demo/story'
import type { ExploreState } from '../../explore/state'

type Show = (s: Partial<ExploreState>) => void

const LETTER = 26
const CALL = 1000
const WORD = 45
const words = (t: Turn) => t.answer.join(' ').split(' ').length

/** The chat of a coding agent. The first question types itself, the next ones are up to the reader. */
export function Chat({ story, live, onShow }: { story: Story; live: boolean; onShow: Show }) {
  const root = useRef<HTMLDivElement>(null)
  const thread = useRef<HTMLDivElement>(null)
  const [begun, setBegun] = useState(false)
  const [typed, setTyped] = useState(0)
  const [asked, setAsked] = useState<Turn[]>([])
  // How far the last turn is: one for each call, one for the answer, one when it is over.
  const [at, setAt] = useState(0)

  const turns = [story, ...asked]
  const last = turns.at(-1)!
  const sent = !live || typed > story.ask.length
  const end = last.steps.length + 2
  const over = !live || (sent && at >= end)

  useEffect(() => {
    const o = new IntersectionObserver(([e]) => e!.isIntersecting && setBegun(true), { threshold: 0.4 })
    o.observe(root.current!)
    return () => o.disconnect()
  }, [])
  useEffect(() => {
    if (!live || !begun || sent) return
    // A short rest before it is sent, like a person who reads it once more.
    const t = setTimeout(() => setTyped(typed + 1), typed === story.ask.length ? 420 : LETTER)
    return () => clearTimeout(t)
  }, [live, begun, sent, typed, story])
  useEffect(() => {
    if (!live || !sent || at >= end) return
    const t = setTimeout(() => setAt(at + 1), at === 0 ? 450 : at <= last.steps.length ? CALL : words(last) * WORD + 200)
    return () => clearTimeout(t)
  }, [live, sent, at, end, last])
  useEffect(() => {
    const box = thread.current!
    if (at || asked.length) box.scrollTo({ top: box.scrollHeight, behavior: live ? 'smooth' : 'auto' })
  }, [at, asked, live])

  const ask = (t: Turn) => {
    setAsked([...asked, t])
    setAt(0)
    thread.current!.focus({ preventScroll: true }) // the button that had it goes away
  }
  const left = story.more.filter((t) => !asked.includes(t))
  return (
    <div className="chat" ref={root}>
      <div className="chat-side" aria-hidden="true">
        <p>shop</p>
        <ul>
          <li className="on">Checkout is failing{!over && sent && <i />}</li>
          <li>Rate limit the search</li>
          <li>Flaky cart test</li>
          <li>Upgrade to Node 26</li>
        </ul>
      </div>
      <div className="chat-main">
        <div className="chat-thread" ref={thread} role="group" aria-label="Chat with an agent" tabIndex={0}>
          <div className="chat-column" aria-live={asked.length ? 'polite' : 'off'}>
            {sent && turns.map((t, i) => <Exchange key={t.ask} turn={t} at={t === last && live ? at : Infinity} fresh={live && (i > 0 || begun)} onShow={onShow} />)}
          </div>
        </div>
        <div className="chat-foot">
          {over && left.length > 0 && <div className="chat-next">{left.map((t) => <button key={t.ask} type="button" onClick={() => ask(t)}>{t.ask}</button>)}</div>}
          <div className="chat-box" aria-hidden="true">
            <p>{sent ? <span className="hint">{!over ? 'Working' : left.length ? 'Pick a question' : 'Now with your own logs'}</span> : <>{story.ask.slice(0, typed)}<i /></>}</p>
            <div>
              <span>Your agent</span>
              <span>Lens over MCP</span>
              <b className={over || !sent ? '' : 'stop'}>{over || !sent ? <svg viewBox="0 0 16 16"><path d="M8 13V3.5M3.8 7.7 8 3.5l4.2 4.2" /></svg> : <svg viewBox="0 0 16 16"><path d="M5 5h6v6H5z" /></svg>}</b>
            </div>
          </div>
        </div>
      </div>
    </div>
  )
}

function Exchange({ turn, at, fresh, onShow }: { turn: Turn; at: number; fresh: boolean; onShow: Show }) {
  const n = turn.steps.length
  let word = 0
  return (
    <div className={fresh ? 'chat-turn fresh' : 'chat-turn'}>
      <p className="chat-ask">{turn.ask}</p>
      <div className="chat-work">{turn.steps.slice(0, at).map((s, i) => <Call key={i} step={s} running={i === at - 1} onShow={() => onShow(s.show)} />)}</div>
      {at > n && (
        <div className="chat-answer">
          {turn.answer.map((p) => <p key={p}>{p.split(' ').map((w, i) => <span key={i} style={{ animationDelay: `${word++ * WORD}ms` }}>{w} </span>)}</p>)}
        </div>
      )}
    </div>
  )
}

function Call({ step, running, onShow }: { step: Step; running: boolean; onShow: () => void }) {
  const [open, setOpen] = useState(false)
  const { query, ...args } = step.args
  return (
    <div className={running ? 'call running' : 'call'}>
      <button type="button" className="call-row" aria-expanded={open} onClick={() => setOpen(!open)}>
        <svg viewBox="0 0 16 16" aria-hidden="true"><path d="M2.5 4 6 7.5 2.5 11M8 12h5.5" /></svg>
        <b>{step.tool}</b>
        <span>{running ? Object.values(args).join(' ') : step.found}</span>
        <svg className="caret" viewBox="0 0 16 16" aria-hidden="true"><path d="m4 6 4 4 4-4" /></svg>
      </button>
      {open && (
        <div className="call-body">
          <pre tabIndex={0}>{[...Object.entries(args).map(([k, v]) => `${k}: ${v}`), ...(query ? [query] : [])].join('\n') || 'No arguments'}</pre>
          <div className="scroll-x" tabIndex={0} role="group" aria-label={`Reply of ${step.tool}`}>
            <table>
              <thead><tr>{step.head.map((h) => <th key={h} scope="col">{h}</th>)}</tr></thead>
              <tbody>{step.rows.map((r, y) => <tr key={y}>{r.map((c, x) => <td key={x}>{c}</td>)}</tr>)}</tbody>
            </table>
          </div>
          <button type="button" className="link" onClick={onShow}>Show this in Lens</button>
        </div>
      )}
    </div>
  )
}
