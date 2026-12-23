import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Loupe } from '../../brand'
import { count } from '../../lib/format'
import { A } from '../../router'
import type { Facts } from './facts'
import { openStage, type Stage } from './stage'

const LONGEST = 24
const TRY = ['502', 'payments', 'eu-west'] as const

/**
 * The first screens of the page. With `live` they are one screen that scrolling moves through, drawn by
 * stage.ts. Without it, or when the browser cannot draw it, they are ordinary sections under each other.
 */
export function Opening({ facts, live, onLost, onTry }: { facts: Facts; live: boolean; onLost: () => void; onTry: (search?: string) => void }) {
  const root = useRef<HTMLElement>(null)
  const stage = useRef<Stage>(undefined)
  useLayoutEffect(() => {
    if (!live) return
    const opened = openStage(root.current!, facts.text, facts.sights, onLost)
    stage.current = opened
    if (!opened) onLost()
    return () => {
      stage.current = undefined
      opened?.close()
    }
  }, [live, facts, onLost])
  return (
    <section className={live ? 'stage live' : 'stage'} ref={root} aria-label="What Lens does">
      <div className="screen">
        {live && <canvas aria-hidden="true" />}
        <div className="opening">
          <h1>Logs for <br />humans <br className="narrow" />and <br />agents<span className="stop">.</span></h1>
          <div className="perch">{!live && <Loupe mood="idle" size={320} />}</div>
          <div className="copy">
            <p>Send JSON from any language. Search it right away. Connect Claude, Codex or Cursor over MCP so your agent reads the same logs and tells you what broke.</p>
            <Search facts={facts} onType={(t) => stage.current?.type(t)} onOpen={onTry} />
            <div className="actions">
              <A className="btn primary" href="/signup">Start free</A>
              <button type="button" className="btn" onClick={() => onTry()}>Try it on this page</button>
            </div>
          </div>
        </div>
        <div className="count">
          <p className="loud">{facts.failed} checkouts failed in the last {facts.minutes} minutes.</p>
        </div>
        <div className="ask">
          <p className="loud">“Find out why.”</p>
          <ol>
            <li><b>overview</b><span>{facts.errors} errors across three services, all from checkouts.</span></li>
            <li><b>compare_periods</b><span>New since {facts.since}: ProviderTimeout and payments 2.14.0.</span></li>
            <li><b>query</b><span>eu-west: {facts.failed} of {facts.charges} charges cut off at 3,000 ms.</span></li>
            <li><b>query</b><span>Deploy at {facts.deployed}: payments 2.14.0 lowered the timeout.</span></li>
            <li><b>get_trace</b><span>Payments gave up, checkout failed, the customer got a 502.</span></li>
          </ol>
        </div>
        <div className="found">
          <div>
            <h2 className="loud">A deploy did it.</h2>
            <p>At {facts.deployed}, payments 2.14.0 cut the card provider timeout from 10 seconds to 3, which is too short for eu-west. Your agent traced it in five MCP calls before anyone opened a dashboard.</p>
          </div>
          <div className="perch" />
        </div>
      </div>
    </section>
  )
}

/** What is typed here becomes the headline, and its lines light up on the wall. */
function Search({ facts, onType, onOpen }: { facts: Facts; onType: (text: string) => void; onOpen: (search: string) => void }) {
  const [text, setText] = useState('')
  const input = useRef<HTMLInputElement>(null)
  const what = text.trim()
  const found = what ? facts.lines.reduce((n, l) => n + (l.includes(what.toLowerCase()) ? 1 : 0), 0) : 0
  const type = (next: string) => {
    setText(next)
    onType(next.trim())
  }
  // On the first screen, any letter starts the search.
  useEffect(() => {
    const on = (e: KeyboardEvent) => {
      const busy = document.activeElement && document.activeElement !== document.body && document.activeElement.id !== 'main'
      if (busy || e.ctrlKey || e.metaKey || e.altKey || !/^[a-z0-9]$/i.test(e.key) || scrollY > innerHeight * 0.3) return
      input.current?.focus({ preventScroll: true })
    }
    addEventListener('keydown', on)
    return () => removeEventListener('keydown', on)
  }, [])
  return (
    <form
      className="wall-search"
      role="search"
      onSubmit={(e) => {
        e.preventDefault()
        if (what) onOpen(what)
      }}
    >
      <label htmlFor="wall">Type to search the wall</label>
      <div className="wall-field">
        <input
          id="wall" ref={input} value={text} maxLength={LONGEST} placeholder={`Try ${TRY[0]}, ${TRY[1]}, or ${TRY[2]}`}
          autoComplete="off" autoCapitalize="none" spellCheck={false} enterKeyHint="search"
          onChange={(e) => type(e.target.value)} onKeyDown={(e) => e.key === 'Escape' && type('')}
        />
        {what
          ? <p role="status">{found === 0 ? `0 lines lit up. Try ${TRY[0]} or ${TRY[1]}.` : `${count(found)} ${found === 1 ? 'line' : 'lines'} lit up.`}{found > 0 && <> <button type="submit" className="link">Open {found === 1 ? 'it' : 'them'}</button></>}</p>
          : <p>{TRY.map((t) => <button key={t} type="button" className="link" onClick={() => type(t)}>{t}</button>)}</p>}
      </div>
    </form>
  )
}
