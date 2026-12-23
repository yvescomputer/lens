// Screenshots of any pages in both themes and sizes, for looking at them:
//   node dev/shots.mjs /tmp/shots /login /app/explore ...   (needs `pnpm preview` or BASE=url)
import { mkdirSync } from 'node:fs'
import { chromium } from '@playwright/test'

const [out = 'shots', ...paths] = process.argv.slice(2)
const base = process.env.BASE ?? 'http://127.0.0.1:4173'
const sizes = (process.env.SIZES ?? '1440x900,390x844').split(',').map((s) => s.split('x').map(Number))
const themes = (process.env.THEMES ?? 'light,dark').split(',')
mkdirSync(out, { recursive: true })
const browser = await chromium.launch()
for (const [width, height] of sizes) {
  for (const colorScheme of themes) {
    const context = await browser.newContext({ viewport: { width, height }, colorScheme, hasTouch: width < 700, isMobile: width < 700, reducedMotion: 'reduce', deviceScaleFactor: 1 })
    await context.addCookies([{ name: 'lens-mock', value: encodeURIComponent(process.env.AS ?? 'ada@example.com'), url: base }])
    await Promise.all(paths.map(async (path) => {
      const page = await context.newPage()
      page.on('console', (m) => ['error', 'warning'].includes(m.type()) && console.log(path, m.text()))
      page.on('pageerror', (e) => console.log(path, e.message))
      await page.goto(base + path, { waitUntil: 'load' })
      await page.waitForTimeout(Number(process.env.WAIT ?? 900))
      if (process.env.DO) await page.evaluate(process.env.DO)
      if (process.env.DO) await page.waitForTimeout(500)
      const name = (path.replace(/\?.*/, '').replace(/\W+/g, '-').replace(/^-|-$/g, '') || 'home') + (process.env.TAG ?? '')
      await page.screenshot({ path: `${out}/${name}-${width}-${colorScheme}.png`, fullPage: process.env.FULL === '1' })
      const wide = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)
      if (wide > 0) console.log(`${path} is ${wide} px too wide at ${width}`)
      await page.close()
    }))
    await context.close()
  }
}
await browser.close()
