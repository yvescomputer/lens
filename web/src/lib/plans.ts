// What the hosted Lens costs. The server has the same numbers in internal/billing, and docs/site/limits.md
// describes them. plans.test.ts compares all three.
export interface PlanInfo {
  id: 'free' | 'pro' | 'ultra'
  name: string
  /** Dollars per month. */
  price: number
  /** Included logs per month. */
  gb: number
  days: number
  /** Dollars per GB above that, 0 = not possible. */
  extra: number
}

export const PLANS: readonly PlanInfo[] = [
  { id: 'free', name: 'Free', price: 0, gb: 5, days: 30, extra: 0 },
  { id: 'pro', name: 'Pro', price: 14.99, gb: 100, days: 90, extra: 0.15 },
  { id: 'ultra', name: 'Ultra', price: 99.99, gb: 1000, days: 90, extra: 0.1 },
]

export const planOf = (id: string) => PLANS.find((p) => p.id === id)

export const priceOf = (p: PlanInfo, gb: number) => p.price + Math.max(0, gb - p.gb) * p.extra

const cents = new Intl.NumberFormat('en', { style: 'currency', currency: 'USD' })

/** $0, $14.99, $1,200 */
export const dollars = (n: number) => cents.format(n).replace(/\.00$/, '')
