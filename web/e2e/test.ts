import { expect, test as base, type Page } from '@playwright/test'

/** Fails a test when the page logs an error, which includes every violation of the security policy. */
export const test = base.extend<{ quiet: void; as: (email: string) => Promise<void>; ada: void }>({
  quiet: [
    async ({ page }, use) => {
      const problems: string[] = []
      page.on('pageerror', (e) => problems.push(e.message))
      page.on('console', (m) => {
        // The browser reports refused requests by itself. The tests look at what the page says about them.
        if (m.type() === 'error' && !m.text().startsWith('Failed to load resource')) problems.push(m.text())
      })
      await use()
      expect(problems).toEqual([])
    },
    { auto: true },
  ],
  /** Signs in as someone. Every address has its own data in the mock. */
  as: async ({ context, baseURL }, use) => {
    await use((email) => context.addCookies([{ name: 'lens-mock', value: encodeURIComponent(email), url: baseURL! }]))
  },
  ada: async ({ as }, use, info) => {
    await as(`ada-${info.project.name}-${info.testId}@example.com`)
    await use()
  },
})

export { expect }

export const explore = (q: string, more = '') => `/app/explore?q=${encodeURIComponent(q)}${more}`
export const rows = (page: Page) => page.locator('.row-line')
/** The query in the address bar, on one line. */
export const query = (page: Page) => (new URL(page.url()).searchParams.get('q') ?? '').replace(/\s*\n\s*/g, ' ')

export const tooWide = (page: Page) => page.evaluate(() => document.documentElement.scrollWidth - innerWidth)

/** Text whose contrast is below WCAG AA. Skips what is hidden or disabled, and the see-through input on top of the coloured query. */
export const lowContrast = (page: Page) =>
  page.evaluate(() => {
    const canvas = document.createElement('canvas').getContext('2d', { willReadFrequently: true })!
    const rgba = (c: string) => {
      canvas.clearRect(0, 0, 1, 1)
      canvas.fillStyle = c
      canvas.fillRect(0, 0, 1, 1)
      return [...canvas.getImageData(0, 0, 1, 1).data] as [number, number, number, number]
    }
    const light = ([r, g, b]: number[]) => {
      const f = (v: number) => ((v /= 255) <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4)
      return 0.2126 * f(r!) + 0.7152 * f(g!) + 0.0722 * f(b!)
    }
    const bad = new Set<string>()
    for (const el of document.querySelectorAll<HTMLElement>('body *')) {
      const text = [...el.childNodes].filter((n) => n.nodeType === 3).map((n) => n.textContent!.trim()).join('')
      if (!text || el.closest('svg, .sr, :disabled, .skip, .qbar textarea') || !el.checkVisibility({ opacityProperty: true })) continue
      let under: HTMLElement | null = el
      while (under && rgba(getComputedStyle(under).backgroundColor)[3] < 255) under = under.parentElement
      const [a, b] = [light(rgba(getComputedStyle(el).color)), light(rgba(getComputedStyle(under ?? document.body).backgroundColor))]
      const ratio = (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05)
      const style = getComputedStyle(el)
      const large = parseFloat(style.fontSize) >= 24 || (parseFloat(style.fontSize) >= 18.66 && Number(style.fontWeight) >= 700)
      if (ratio < (large ? 3 : 4.5)) bad.add(`${ratio.toFixed(2)} ${el.className || el.tagName}: ${text.slice(0, 40)}`)
    }
    return [...bad]
  })

/** Controls a screen reader cannot name. */
export const nameless = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>('button, a[href], input:not([type=hidden]), select, textarea, [role=application]')]
      .filter((el) => el.checkVisibility())
      .filter((el) => !(el.textContent!.trim() || el.getAttribute('aria-label') || el.getAttribute('aria-labelledby') || (el as HTMLInputElement).labels?.length || el.querySelector('[aria-label]')))
      .map((el) => el.outerHTML.slice(0, 120)),
  )
