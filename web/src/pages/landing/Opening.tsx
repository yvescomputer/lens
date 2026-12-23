import { useLayoutEffect, useRef } from 'react'
import { Loupe } from '../../brand'
import { A } from '../../router'
import type { Facts } from './facts'
import { openStage } from './stage'

/**
 * The first screens of the page. With `live` they are one screen that scrolling moves through, drawn by
 * stage.ts. Without it, or when the browser cannot draw it, they are ordinary sections under each other.
 */
export function Opening({ facts, live, onLost, onTry }: { facts: Facts; live: boolean; onLost: () => void; onTry: () => void }) {
  const root = useRef<HTMLElement>(null)
  useLayoutEffect(() => {
    if (!live) return
    const close = openStage(root.current!, facts.text, onLost)
    if (!close) onLost()
    return close
  }, [live, facts, onLost])
  return (
    <section className={live ? 'stage live' : 'stage'} ref={root} aria-label="What Lens does">
      <div className="screen">
        {live && <canvas aria-hidden="true" />}
        <div className="opening">
          <h1>Logs <br className="narrow" />for you <br />and your <br />agents<span className="stop">.</span></h1>
          <div className="perch">{!live && <Loupe mood="idle" size={320} />}</div>
          <div className="copy">
            <p>Send JSON from any language. Read it as it arrives. Let Claude, Codex or Cursor search the same logs over MCP and tell you what broke.</p>
            <div className="actions">
              <A className="btn primary" href="/docs/self-hosting">Run it yourself</A>
              <button type="button" className="btn" onClick={onTry}>Try it on this page</button>
            </div>
          </div>
        </div>
        <div className="count">
          <p className="loud">{facts.failed} checkouts failed in the last {facts.minutes} minutes.</p>
        </div>
        <div className="ask">
          <p className="loud">“Find out why.”</p>
          <ol>
            <li><b>overview</b><span>{facts.errors} errors in three services. All of them are checkouts.</span></li>
            <li><b>compare_periods</b><span>New since {facts.since}: ProviderTimeout, and payments 2.14.0.</span></li>
            <li><b>query</b><span>In eu-west, {facts.failed} of {facts.charges} charges were cut off after 3,000 ms.</span></li>
            <li><b>query</b><span>{facts.deployed} deployed payments 2.14.0: lower provider timeout.</span></li>
            <li><b>get_trace</b><span>Payments gave up, checkout failed, the customer got a 502.</span></li>
          </ol>
        </div>
        <div className="found">
          <div>
            <h2 className="loud">A deploy did it.</h2>
            <p>At {facts.deployed}, payments 2.14.0 cut the timeout for the card provider from 10 seconds to 3. In eu-west the provider often needs longer.</p>
            <p>Your agent finds this with five calls over MCP. Nobody had to open a dashboard.</p>
          </div>
          <div className="perch" />
        </div>
      </div>
    </section>
  )
}
