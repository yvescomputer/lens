import { useEffect, useRef, useState } from 'react'
import { REPO } from '../Site'
import { EVENT, EVENT_BYTES, STORED_BYTES } from './facts'
import { openCipher } from './stage'

function useSeen<T extends Element>(): [React.RefObject<T | null>, boolean] {
  const ref = useRef<T>(null)
  const [seen, setSeen] = useState(false)
  useEffect(() => {
    const o = new IntersectionObserver(([e]) => e!.isIntersecting && setSeen(true), { threshold: 0.55 })
    o.observe(ref.current!)
    return () => o.disconnect()
  }, [])
  return [ref, seen]
}

/** The size of an event before and after, in letters. */
export function Squeeze() {
  const [ref, seen] = useSeen<HTMLDivElement>()
  return (
    <section className="squeeze">
      <h2 className="loud">{EVENT_BYTES} bytes in. <br />{STORED_BYTES} on disk.</h2>
      <div className={seen ? 'event seen' : 'event'} ref={ref} aria-hidden="true">
        <p className="before">{EVENT}</p>
        <p className="after">{EVENT}</p>
        <p className="kept"><mark>{EVENT.slice(0, STORED_BYTES)}</mark></p>
      </div>
      <div className="measured">
        <p>The marked slice shows how much room an average benchmark event takes after Lens sorts it into columns, compresses it and encrypts it. Across two million events, encrypted Parquet files took 6.6 times less space than raw JSON and beat gzip too.</p>
        <dl>
          <div><dt>327,000</dt><dd>events a second accepted, encrypted and synced to disk</dd></div>
          <div><dt>1.8 ms</dt><dd>until a single event is safe on disk and can be searched</dd></div>
          <div><dt>11 to 91 ms</dt><dd>for most queries over a day with 2 million events</dd></div>
        </dl>
        <p className="fine">Measured on one desktop PC with generated logs, in the storage engine without the network. <a href={`${REPO}/blob/main/docs/BENCHMARKS.md`}>How we measured, and what was slower</a></p>
      </div>
    </section>
  )
}

const REPORTS = [
  ['look', 'Next.js shop with 14 routes, logs with console.log'],
  ['install', 'One event per request, in lib/log.ts and proxy.ts'],
  ['event', 'POST /api/checkout arrived with 11 fields'],
  ['watch', 'Mails you above 5 errors in 5 minutes, and a dashboard'],
  ['done', 'Three questions are waiting for you'],
] as const

/** What the person sees while their agent works, see app/Setup.tsx for the real one. */
export function Setup() {
  const [ref, seen] = useSeen<HTMLDivElement>()
  return (
    <section className="by-agent" aria-labelledby="by-agent">
      <h2 className="loud" id="by-agent">“Set up Lens in this project.”</h2>
      <div className={seen ? 'reports seen' : 'reports'} ref={ref}>
        <p>Paste one line into your coding agent. It reads your code, adds logging where it helps, proves it with a real event, and tells you what it did while you watch.</p>
        <ol>{REPORTS.map(([step, note], i) => <li key={step} style={{ '--i': i } as React.CSSProperties}><b>{step}</b><span>{note}</span></li>)}</ol>
      </div>
    </section>
  )
}

/** Unreadable letters that turn into logs under the glass. */
export function Cipher({ text, live }: { text: Uint8Array<ArrayBuffer>; live: boolean }) {
  const root = useRef<HTMLDivElement>(null)
  const [on, setOn] = useState(true)
  const draws = live && on
  useEffect(() => {
    if (!draws) return
    const close = openCipher(root.current!, text)
    if (!close) setOn(false)
    return close
  }, [draws, text])
  return (
    <div className={draws ? 'cipher live' : 'cipher'} ref={root}>
      {draws && <canvas aria-hidden="true" />}
      <div data-clear>
        <h2 className="loud">A stolen disk <br />says nothing.</h2>
        <p>Every organisation gets its own AES-256-GCM key, wrapped with X25519 and ML-KEM-768 and locked to a root key kept outside the data directory.</p>
      </div>
    </div>
  )
}
