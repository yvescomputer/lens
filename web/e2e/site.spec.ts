import { expect, lowContrast, nameless, rows, test } from './test'

test('the landing page runs the real thing', async ({ page }) => {
  await page.goto('/')
  await expect(rows(page).first()).toBeVisible()
  await expect(page.getByRole('button', { name: 'Pause' })).toBeVisible()
  await page.locator('.demo .explore-facets').getByRole('button', { name: /^service: payments/ }).click()
  await page.getByRole('button', { name: 'Show only this' }).click()
  await expect(page.locator('.demo .row-service').first()).toHaveText('payments')
  // The demo keeps its state to itself.
  expect(new URL(page.url()).search).toBe('')
})

test('the agent answers, and takes more questions', async ({ page }) => {
  await page.goto('/')
  const chat = page.locator('.chat')
  await expect(chat.locator('.chat-box')).toBeAttached()
  await chat.scrollIntoViewIfNeeded()
  await expect(chat.getByText('Payments 2.14.0 is the cause.')).toBeVisible({ timeout: 15_000 })
  await chat.getByRole('button', { name: 'What did it cost us?' }).click()
  await expect(chat.locator('.chat-answer').last()).toContainText(/€[\d,]+ in \d+ orders\./)
  await expect(chat.getByRole('button', { name: 'What did it cost us?' })).toHaveCount(0)
  await chat.getByRole('button', { name: /^get_trace/ }).click()
  await chat.getByRole('button', { name: 'Show this in Lens' }).click()
  await expect(page.locator('.demo .side')).toContainText('3 services')
})

test('scrolling flies into the full stop and comes out with the cause', async ({ page }) => {
  // The page only moves with a graphics card. Test machines have none, so this hides who draws.
  await page.addInitScript(() => {
    const ask = WebGL2RenderingContext.prototype.getExtension as (name: string) => unknown
    WebGL2RenderingContext.prototype.getExtension = function (this: WebGL2RenderingContext, name: string) {
      return name === 'WEBGL_debug_renderer_info' ? null : ask.call(this, name)
    } as typeof WebGL2RenderingContext.prototype.getExtension
  })
  test.slow()
  await page.setViewportSize({ width: 640, height: 480 })
  await page.goto('/')
  await expect(page.locator('.stage.live')).toBeVisible()
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Logs for humans and agents.')
  const at = (screens: number) => page.evaluate((s) => scrollTo(0, s * innerHeight), screens)
  const [count, found] = [page.getByText(/checkouts failed in the last 24 minutes/), page.getByRole('heading', { name: 'A deploy did it.' })]
  await expect(count).toBeHidden()
  await at(2.9)
  await expect(count).toBeVisible()
  await at(4.65)
  await expect(count).toBeHidden()
  await expect(page.locator('.ask li').last()).toBeVisible()
  await at(5.75)
  await expect(found).toBeVisible()
  await expect(page.locator('.ask')).toBeHidden()
  await at(0)
  await expect(found).toBeHidden()
  // A letter typed anywhere on the first screen searches the wall. The sample logs always have refused payments.
  await expect(page.locator('.opening .copy')).toBeVisible()
  await page.keyboard.type('ProviderTimeout')
  await expect(page.locator('#wall')).toHaveValue('ProviderTimeout')
  await expect(page.locator('.wall-search [role=status]')).toContainText('lit up')
  await page.getByRole('button', { name: 'Try it on this page' }).click()
  await expect(page.getByRole('heading', { name: 'Now you look.' })).toBeInViewport()
})

test('the landing page shows everything without a graphics card', async ({ page }) => {
  await page.addInitScript(() => {
    HTMLCanvasElement.prototype.getContext = new Proxy(HTMLCanvasElement.prototype.getContext, { apply: (of, on, args) => (args[0] === 'webgl2' ? null : Reflect.apply(of, on, args)) })
  })
  await page.goto('/')
  await expect(page.locator('.stage')).not.toHaveClass(/live/)
  for (const text of ['Logs for humans and agents.', 'A deploy did it.', 'A stolen disk says nothing.']) await expect(page.getByRole('heading', { name: text })).toBeVisible()
  await expect(page.getByText(/checkouts failed in the last 24 minutes/)).toBeVisible()
})

test('the wheel moves the page until someone uses the demo', async ({ page }) => {
  await page.goto('/')
  await expect(rows(page).first()).toBeVisible()
  const list = page.locator('.demo .log-scroll')
  await expect(list).toHaveCSS('overflow-y', 'hidden')
  await rows(page).first().click()
  await expect(list).toHaveCSS('overflow-y', 'auto')
})

test('the landing page holds still when asked to', async ({ page }) => {
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await page.goto('/')
  await expect(rows(page).first()).toBeVisible()
  await expect(page.getByRole('button', { name: 'Pause' })).toHaveCount(0)
  await expect(page.locator('.chat-answer')).toHaveCount(1) // the whole chat at once
})

test('the docs can be read and searched', async ({ page }) => {
  await page.goto('/docs')
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Quickstart')
  await page.getByRole('navigation', { name: 'Docs' }).getByRole('link', { name: 'Security' }).click()
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Security')
  await page.keyboard.press('/')
  await page.keyboard.type('quota_exceeded')
  await page.getByRole('link', { name: /When the logs of a month are used up/ }).click()
  await expect(page).toHaveURL(/\/docs\/limits#when-the-logs-of-a-month-are-used-up/)
  await expect(page.getByRole('heading', { name: 'When the logs of a month are used up' })).toBeInViewport()
  await page.goto('/docs/nothing')
  await expect(page.getByRole('heading', { name: /There is no page/ })).toBeVisible()
})

test('prices follow the logs, and the way to pay leads through sign-up', async ({ page }) => {
  await page.goto('/docs/security')
  await page.getByRole('link', { name: 'Pricing' }).click()
  const pricing = page.locator('#pricing')
  await expect(pricing).toBeInViewport()
  const slider = pricing.getByRole('slider')
  await slider.fill('0')
  await expect(pricing.locator('.meter-price')).toHaveText('$0')
  await slider.press('End')
  await expect(pricing.locator('.meter-price')).toHaveText('$499.99')
  await pricing.getByRole('link', { name: 'Get Ultra' }).click()
  await expect(page).toHaveURL(/\/signup\?next=/)
  await page.goto('/terms')
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Terms')
})

test('short links from mails and agents reach the app', async ({ page, ada: _ }) => {
  await page.goto('/settings/security')
  await expect(page).toHaveURL(/\/app\/settings\/security/)
  await page.goto('/nothing/here')
  await expect(page.getByRole('heading', { name: 'There is nothing at this address' })).toBeVisible()
})

for (const theme of ['light', 'dark'] as const) {
  test(`text is readable and controls have names, ${theme}`, async ({ page, ada: _ }) => {
    test.setTimeout(90_000)
    await page.emulateMedia({ colorScheme: theme, reducedMotion: 'reduce' })
    const q = encodeURIComponent("['shop']\n| where level == \"error\"")
    for (const path of ['/', '/docs/query-language', '/login', '/signup', '/oauth/consent?request=a', '/device?code=ABCD-EFGH', `/app/explore?q=${q}`, `/app/explore?q=${q}&tab=patterns`, '/app/explore?range=30m&tab=compare', '/app/explore?tab=chart', '/app/now', '/app/dashboards', '/app/dashboards/dash_1', '/app/monitors', '/app/monitors/mon_1', '/app/monitors/new', '/app/datasets/shop', '/app/connect', '/app/connect/app', '/app/connect/agent', '/docs/terms', '/app/settings', '/app/settings/security', '/app/settings/tokens', '/app/settings/members', '/app/settings/plan?choose=pro', '/app/settings/usage', '/app/settings/audit']) {
      await page.goto(path)
      await page.waitForLoadState('networkidle')
      expect.soft(await lowContrast(page), path).toEqual([])
      expect.soft(await nameless(page), path).toEqual([])
      expect.soft(await page.locator('h1').count(), `${path} has one h1`).toBeLessThanOrEqual(1)
    }
  })
}
