// Pictures of the parts of a page below each other:
//   node dev/page.mjs out.png /path '.selector' '.another'     (BASE, SIZE, THEME)
import { chromium } from '@playwright/test'

const [out, path, ...parts] = process.argv.slice(2)
const [width, height] = (process.env.SIZE ?? '1440x900').split('x').map(Number)
const browser = await chromium.launch({ args: ['--use-angle=gl-egl', '--ignore-gpu-blocklist', '--enable-gpu'] })
const page = await browser.newPage({ viewport: { width, height }, colorScheme: process.env.THEME ?? 'light' })
page.on('pageerror', (e) => console.log(e.message))
page.on('console', (m) => m.type() === 'error' && console.log(m.text().slice(0, 400)))
await page.goto((process.env.BASE ?? 'http://127.0.0.1:4173') + path)
await page.waitForTimeout(1500)
for (const [i, part] of parts.entries()) {
  const el = page.locator(part).first()
  await el.scrollIntoViewIfNeeded()
  await page.waitForTimeout(400)
  await el.evaluate((e) => e.scrollIntoView({ block: 'center' }))
  await page.waitForTimeout(3600)
  await el.screenshot({ path: out.replace('.png', `-${i}.png`) })
}
await browser.close()
