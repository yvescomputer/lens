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
        <p>This is an event of average size in our benchmark, and the marked part is how much room it takes in Lens. Lens sorts events into columns, compresses them and encrypts the result. That takes 6.6 times less space than the JSON.</p>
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
      <h2 className="loud" data-clear>A stolen disk <br />says nothing.</h2>
    </div>
  )
}
