// Fails when the scripts a signed-in person needs for the first view grow past the budget.
import { readFileSync, readdirSync } from 'node:fs'
import { gzipSync } from 'node:zlib'

const BUDGET = 200 * 1024
const dir = new URL('../dist/assets/', import.meta.url)
const files = readdirSync(dir).filter((f) => f.endsWith('.js'))
const read = (f) => readFileSync(new URL(f, dir), 'utf8')
const named = (name) => files.find((f) => f.startsWith(`${name}-`))
const seen = new Set()
// Static imports only: what is behind import() loads when it is needed.
const visit = (f) => {
  if (!f || seen.has(f)) return
  seen.add(f)
  for (const [, next] of read(f).matchAll(/(?:from|import)\s*["']\.\/([^"']+\.js)["']/g)) visit(next)
}
visit(named('index'))
visit(named('App'))
visit(named('Explore'))
let total = 0
for (const f of seen) {
  const size = gzipSync(read(f)).length
  total += size
  console.log(`${String(size).padStart(8)}  ${f}`)
}
console.log(`${String(total).padStart(8)}  of ${BUDGET} bytes gzip`)
if (!named('index') || !named('App') || total > BUDGET) process.exit(1)
for (const lazy of ['Docs', 'Landing', 'Settings', 'Security', 'Dashboards']) {
  if ([...seen].some((f) => f.startsWith(`${lazy}-`))) {
    console.error(`${lazy} is part of the first load`)
    process.exit(1)
  }
}
