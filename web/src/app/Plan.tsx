import { useEffect, useRef, useState } from 'react'
import { api, type Billing, type PlanId } from '../api'
import { bytes, count, percent } from '../lib/format'
import { useAction, useLoad } from '../lib/hooks'
import { dollars } from '../lib/plans'
import { day } from '../lib/time'
import { A, navigate, useSearch } from '../router'
import { Confirm, Field, onSubmit, Problem, toast } from '../ui'
import { useSession } from './session'
import './plan.css'

type Offer = Billing['plans'][number]
const money = (cents: number) => dollars(cents / 100)

export function Plan() {
  const { org } = useSession()
  const owner = org.role === 'owner'
  const search = new URLSearchParams(useSearch())
  const paid = search.get('paid')
  const billing = useLoad('billing', (s) => api.billing(paid !== null || search.has('back'), s))
  const usage = useLoad(`usage ${billing.data?.plan}`, (s) => api.usage(s))
  const [wanted, setWanted] = useState<Offer>()
  const [ask, setAsk] = useState(() => search.get('choose'))

  // Stripe sends people back a moment before it tells the server about the payment.
  const tries = useRef(0)
  const waiting = !!paid && !!billing.data && billing.data.plan !== paid
  const [late, setLate] = useState(false)
  useEffect(() => {
    if (!billing.data || !paid) return
    if (!waiting) {
      toast(`You are on ${billing.data.plans.find((p) => p.id === paid)?.name ?? paid} now`)
      navigate('/app/settings/plan', { replace: true })
      return
    }
    if (tries.current++ >= 12) return setLate(true)
    const t = setTimeout(billing.reload, 2500)
    return () => clearTimeout(t)
  }, [billing.data])

  const pay = useAction(async (plan: PlanId) => location.assign((await api.checkout(plan)).url))
  const portal = useAction(async () => location.assign((await api.billingPortal()).url))
  const change = useAction(async (plan: PlanId) => {
    const next = await api.changePlan(plan)
    billing.set(() => next)
    setWanted(undefined)
    toast(`You are on ${next.plans.find((p) => p.id === plan)!.name} now`)
  })
  const b = billing.data
  if (!b) return <Problem error={billing.error} />
  if (!b.for_sale) return <p className="lead">This server does not sell plans. Whoever runs it sets the limits, and you can see yours under <A href="/app/settings/usage">Usage</A>.</p>

  const mine = b.plans.find((p) => p.id === b.plan)!
  const chosen = b.plans.find((p) => p.id === ask && p.price_cents > mine.price_cents)
  const choose = (p: Offer) => (b.plan === 'free' ? void pay.go(p.id) : setWanted(p))
  return (
    <>
      {waiting && !late && <div className="notice" role="status">Thank you. The payment went through at Stripe, and your plan starts in a few seconds.</div>}
      {late && <div className="notice bad" role="alert">Stripe has not confirmed the payment yet. Reload this page in a few minutes to check again. You will not be charged twice.</div>}
      {b.status === 'past_due' && (
        <div className="notice bad" role="alert">
          The last payment failed. {mine.name} stays active while Stripe retries, without extra usage. {owner ? <button type="button" className="link" disabled={portal.busy} onClick={() => portal.go()}>Update your card</button> : 'Ask an owner to update the card.'}
        </div>
      )}
      {chosen && owner && (
        <div className="chosen">
          <p><b>You picked {chosen.name}, {money(chosen.price_cents)} a month.</b> You pay at Stripe and come back here.</p>
          <div className="actions">
            <button type="button" className="btn primary" disabled={pay.busy} onClick={() => choose(chosen)}>Continue with {chosen.name}</button>
            <button type="button" className="btn" onClick={() => { setAsk(null); navigate('/app/connect') }}>Start free first</button>
          </div>
        </div>
      )}
      <Problem error={pay.error ?? portal.error} />

      <Now billing={b} mine={mine} used={usage.data?.ingested_bytes ?? 0} />

      <div className="offers">
        {b.plans.map((p) => (
          <article key={p.id} className={p.id === b.plan ? 'offer mine' : 'offer'} aria-label={p.name}>
            <h2>{p.name}</h2>
            <p className="price"><b>{money(p.price_cents)}</b> a month</p>
            <ul>
              <li>{bytes(p.ingest_bytes_month)} of logs a month</li>
              <li>Kept for up to {p.retention_days} days</li>
              <li>{count(p.datasets)} datasets</li>
              <li>{p.extra_cents_per_gb ? `Extra usage: ${money(p.extra_cents_per_gb)} per GB, off until you set a limit` : 'Stops there, never a bill'}</li>
              {p.id === 'ultra' && <li>Includes the company licence to self-host Lens</li>}
            </ul>
            {p.id === b.plan ? <p className="this">{b.ends ? `Ends on ${day(b.period_end!)}` : 'Your plan'}</p>
              : !owner ? null
                : p.price_cents === 0 ? (b.ends ? <p className="this">From {day(b.period_end!)}</p> : <button type="button" className="btn" disabled={portal.busy} onClick={() => portal.go()}>Cancel the plan</button>)
                  : <button type="button" className={p.price_cents > mine.price_cents ? 'btn primary' : 'btn'} disabled={pay.busy || b.status === 'past_due'} onClick={() => choose(p)}>{b.plan === 'free' ? `Get ${p.name}` : `Change to ${p.name}`}</button>}
          </article>
        ))}
      </div>
      <p className="dim">Every plan has every feature. Prices are in US dollars, without tax. {!owner && 'Only owners can change the plan. '}<A href="/docs/limits">All limits</A></p>

      {mine.extra_cents_per_gb > 0 && <Extra billing={b} mine={mine} owner={owner} onSet={(next) => billing.set(() => next)} />}

      {b.has_invoices && owner && (
        <section className="section">
          <h2>Card and invoices</h2>
          <p>Stripe keeps your card, your address and every invoice. You can also cancel your plan there.</p>
          <button type="button" className="btn" disabled={portal.busy} onClick={() => portal.go()}>Manage billing at Stripe</button>
        </section>
      )}

      {wanted && (
        <Confirm
          title={`Change to ${wanted.name}`} action={`Change to ${wanted.name}`} danger={false} busy={change.busy} error={change.error}
          onConfirm={() => change.go(wanted.id)} onClose={() => { setWanted(undefined); change.clear() }}
        >
          {wanted.price_cents > mine.price_cents
            ? <p>{wanted.name} starts right away. Your card is charged the difference for the rest of this billing period today, then {money(wanted.price_cents)} a month from {day(b.period_end!)}.</p>
            : <p>{wanted.name} starts right away, and the unused part of this period is credited to your next invoices. Your larger log allowance stays until the end of the month.</p>}
        </Confirm>
      )}
    </>
  )
}

function Now({ billing: b, mine, used }: { billing: Billing; mine: Offer; used: number }) {
  const part = used / mine.ingest_bytes_month
  return (
    <div className="plan-now">
      <div className="meter" role="meter" aria-label="Logs of this month" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(Math.min(1, part) * 100)}><i className={part >= 1 && !b.extra.limit_cents ? 'full' : ''} style={{ width: `${Math.min(1, part) * 100}%` }} /></div>
      <p>
        <b>{bytes(used)}</b> of {bytes(mine.ingest_bytes_month)} this month, {percent(part)}.
        {b.extra.used_cents > 0 && <> Extra usage so far: <b>{money(b.extra.used_cents)}</b>.</>}
        {b.period_end && !b.ends && b.status !== 'past_due' && <> {mine.name} renews on {day(b.period_end)}.</>}
        {b.period_end && b.ends && <> {mine.name} ends on {day(b.period_end)}. Then this organisation is on Free.</>}
      </p>
    </div>
  )
}

/** The most that logs above the plan may cost. Off until somebody sets it. */
function Extra({ billing: b, mine, owner, onSet }: { billing: Billing; mine: Offer; owner: boolean; onSet: (b: Billing) => void }) {
  const on = b.extra.limit_cents > 0
  const [typed, setTyped] = useState(on ? String(b.extra.limit_cents / 100) : '20')
  const amount = Math.round(Number(typed.replace(',', '.')) * 100)
  const valid = amount >= 100 && amount <= 500_000
  const save = useAction(async (cents: number) => {
    onSet(await api.setExtra(cents))
    toast(cents ? `Extra usage stops at ${money(cents)} a month` : 'Extra usage is off')
  })
  return (
    <section className="section">
      <h2>Extra usage</h2>
      <p>
        {on
          ? <>On. After {bytes(mine.ingest_bytes_month)}, logs continue at {money(mine.extra_cents_per_gb)} per GB and stop at <b>{money(b.extra.limit_cents)}</b> a month.</>
          : <>Off. After {bytes(mine.ingest_bytes_month)}, new logs are rejected until the first of next month. Set a monthly limit to continue at {money(mine.extra_cents_per_gb)} per GB instead.</>} You never pay more than your limit, and it is billed once after the month ends.
      </p>
      {owner && (
        <form className="extra-form" onSubmit={onSubmit(() => valid && save.go(amount))}>
          <Field label="Monthly limit (US dollars)" name="limit" inputMode="decimal" value={typed} onChange={(e) => setTyped(e.target.value)} problem={valid ? undefined : 'Enter a number from 1 to 5000'} autoComplete="off" />
          <button className="btn primary" disabled={!valid || save.busy || (on && amount === b.extra.limit_cents)}>{on ? 'Update limit' : 'Allow extra usage'}</button>
          {on && <button type="button" className="btn" disabled={save.busy} onClick={() => save.go(0)}>Turn off extra usage</button>}
          {valid && <p className="dim">That is up to {count(Math.floor(amount / mine.extra_cents_per_gb))} GB more.</p>}
        </form>
      )}
      <Problem error={save.error} />
    </section>
  )
}
