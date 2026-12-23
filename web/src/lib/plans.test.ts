import { readFileSync } from 'node:fs'
import { expect, test } from 'vitest'
import { dollars, PLANS, priceOf } from './plans'

const read = (p: string) => readFileSync(new URL(`../../../${p}`, import.meta.url), 'utf8')

test('the page, the server and the docs agree about the plans', () => {
  const server = read('internal/billing/billing.go')
  const docs = read('docs/site/limits.md')
  const row = (name: string) => docs.split('\n').find((l) => l.startsWith(`| ${name} `))!.split('|').slice(2, 5).map((c) => c.trim())
  PLANS.forEach((p, i) => {
    if (p.price) {
      expect(server).toContain(`{ID: "${p.id}", Name: "${p.name}", PriceCents: ${Math.round(p.price * 100)}, IngestBytes: ${p.gb}e9, RetentionDays: ${p.days},`)
      expect(server).toMatch(new RegExp(`ID: "${p.id}".*ExtraCents: ${Math.round(p.extra * 100)}}`))
    }
    expect(row('Price per month')[i]).toBe(dollars(p.price))
    expect(row('Logs per calendar month')[i]).toBe(`${p.gb.toLocaleString('en')} GB`)
    expect(row('Kept for up to')[i]).toBe(`${p.days} days`)
    expect(row('Extra usage')[i]).toBe(p.extra ? `$${p.extra.toFixed(2)} per GB` : 'no')
  })
})

test('extra usage is added to the price', () => {
  expect(priceOf(PLANS[1]!, 80)).toBe(14.99)
  expect(priceOf(PLANS[1]!, 200)).toBeCloseTo(29.99)
  expect(dollars(1234.5)).toBe('$1,234.50')
})
