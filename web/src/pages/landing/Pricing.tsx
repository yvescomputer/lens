import { useState } from 'react'
import { count } from '../../lib/format'
import { dollars, PLANS, priceOf } from '../../lib/plans'
import { A } from '../../router'
import { EVENT_BYTES } from './facts'

const POINTS: Record<string, { who: string; points: string[] }> = {
  free: { who: 'For personal projects and trying Lens.', points: ['5 GB of logs a month', 'Kept for 30 days', 'Stops at 5 GB, never a bill', 'Self-hosting is also free for personal projects'] },
  pro: { who: 'For live apps that outgrew 5 GB a month.', points: ['100 GB of logs a month', 'Kept for 90 days', 'Extra usage: $0.15 per GB, off until the owner sets a monthly dollar cap'] },
  ultra: { who: 'For heavy log volume, or companies running Lens on their own servers.', points: ['1,000 GB of logs a month', 'Kept for 90 days', 'Extra usage: $0.10 per GB, off until the owner sets a monthly dollar cap', 'Includes the company licence to self-host Lens on your own servers'] },
}

/** Amounts that people think in, from 1 GB to 5 TB. */
const STOPS = [1, 2, 3, 5, 8, 12, 20, 30, 50, 75, 100, 150, 200, 300, 400, 500, 650, 800, 1000, 1500, 2000, 3000, 5000]

const events = (gb: number) => {
  const n = (gb * 1e9) / EVENT_BYTES
  return n >= 1e9 ? `${(n / 1e9).toFixed(1)} billion` : `${Math.round(n / 1e6)} million`
}

export function Pricing() {
  const [at, setAt] = useState(STOPS.indexOf(3))
  const gb = STOPS[at]!
  const best = PLANS.filter((p) => p.extra || gb <= p.gb).reduce((a, b) => (priceOf(b, gb) < priceOf(a, gb) ? b : a))
  const cost = priceOf(best, gb)
  return (
    <section className="pricing" id="pricing" aria-labelledby="pricing-title">
      <h2 className="loud" id="pricing-title">No surprise bills.</h2>
      <p className="pricing-intro">Every plan includes agents over MCP, monitors, dashboards, 2FA and all ten SDKs, and extra usage stays off until the owner turns it on with a monthly dollar cap.</p>
      <div className="meter">
        <label htmlFor="gb">How much do you log in a month?</label>
        <input id="gb" type="range" min={0} max={STOPS.length - 1} value={at} aria-valuetext={`${count(gb)} GB, ${best.name}, ${dollars(cost)} a month`} onChange={(e) => setAt(Number(e.target.value))} />
        <output htmlFor="gb">
          <span className="meter-gb">{count(gb)} GB</span>
          <span className="meter-price">{dollars(cost)}</span>
          <span className="meter-why">
            {cost > best.price ? `${best.name} with ${count(gb - best.gb)} GB extra.` : `${best.name}.`} About {events(gb)} events of average size.
          </span>
        </output>
      </div>
      <div className="plans">
        {PLANS.map((p) => (
          <article key={p.id} className={p === best ? 'plan best' : 'plan'}>
            <h3>{p.name}</h3>
            <p className="plan-price"><b>{dollars(p.price)}</b> a month</p>
            <p>{POINTS[p.id]!.who}</p>
            <ul>{POINTS[p.id]!.points.map((t) => <li key={t}>{t}</li>)}<li>Every feature included</li></ul>
            <A className={p === best ? 'btn primary' : 'btn'} href={p.id === 'free' ? '/signup' : `/signup?next=${encodeURIComponent(`/app/settings/plan?choose=${p.id}`)}`}>{p.price ? `Get ${p.name}` : 'Start free'}</A>
          </article>
        ))}
      </div>
      <p className="fine">Prices are in US dollars, without tax. Logs are counted uncompressed, per calendar month. <A href="/docs/limits">All limits</A></p>
    </section>
  )
}
