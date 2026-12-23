// Pictures of the moving opening of the landing page, in screen heights scrolled:
//   node dev/film.mjs /tmp/film 0 0.8 1.6 3 4.4      (needs `pnpm preview` or BASE=url; TYPE=text searches the wall)
import { mkdirSync } from 'node:fs'
import { chromium } from '@playwright/test'

const [out = 'film', ...stops] = process.argv.slice(2)
const base = process.env.BASE ?? 'http://127.0.0.1:4173'
const [width, height] = (process.env.SIZE ?? '1440x900').split('x').map(Number)
const colorScheme = process.env.THEME ?? 'light'
const phone = width < 700
mkdirSync(out, { recursive: true })
const browser = await chromium.launch({ args: ['--use-angle=gl-egl', '--ignore-gpu-blocklist', '--enable-gpu'] })
const page = await browser.newPage({ viewport: { width, height }, colorScheme, hasTouch: phone, isMobile: phone, deviceScaleFactor: Number(process.env.DPR ?? 1) })
page.on('console', (m) => ['error', 'warning'].includes(m.type()) && console.log(m.text().slice(0, 600)))
page.on('pageerror', (e) => console.log(e.message))
await page.goto(base)
await page.waitForTimeout(2200)
if (process.env.TYPE) await page.locator('#wall').fill(process.env.TYPE)
const mouse = process.env.MOUSE?.split(',').map(Number)
for (const stop of stops) {
  await page.evaluate((y) => scrollTo(0, y * innerHeight), Number(stop))
  if (mouse) await page.mouse.move(mouse[0], mouse[1], { steps: 6 })
  await page.waitForTimeout(1300)
  await page.screenshot({ path: `${out}/${width}-${colorScheme}${process.env.TAG ?? ''}-${stop}.png` })
}
console.log(await page.evaluate(() => ({
  live: !!document.querySelector('.stage.live'),
  wide: document.documentElement.scrollWidth - innerWidth,
  card: (() => { const g = document.createElement('canvas').getContext('webgl2'); const e = g?.getExtension('WEBGL_debug_renderer_info'); return e && g.getParameter(e.UNMASKED_RENDERER_WEBGL) })(),
})))
await browser.close()
