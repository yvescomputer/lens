import { expect, lowContrast, nameless, rows, test } from './test'

test('the landing page runs the real thing', async ({ page }) => {
  await page.goto('/')
  await expect(rows(page).first()).toBeVisible()
  await expect(page.getByRole('button', { name: 'Pause' })).toBeVisible()
  await expect(page.getByText('Payments 2.14.0 is the cause.')).toBeVisible()
  await page.locator('.demo .explore-facets').getByRole('button', { name: /^service: payments/ }).click()
  await page.getByRole('button', { name: 'Show only this' }).click()
  await expect(page.locator('.demo .row-service').first()).toHaveText('payments')
  // The demo keeps its state to itself.
  expect(new URL(page.url()).search).toBe('')
  await page.getByRole('button', { name: 'Show this in Lens' }).last().click()
  await expect(page.locator('.demo .side')).toContainText('3 services')
})

test('the landing page holds still when asked to', async ({ page }) => {
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await page.goto('/')
  await expect(rows(page).first()).toBeVisible()
  await expect(page.getByRole('button', { name: 'Pause' })).toHaveCount(0)
})

test('the docs can be read and searched', async ({ page }) => {
  await page.goto('/docs')
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Quickstart')
  await page.getByRole('navigation', { name: 'Docs' }).getByRole('link', { name: 'Security' }).click()
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Security')
  await page.keyboard.press('/')
  await page.keyboard.type('quota_exceeded')
  await page.getByRole('link', { name: /Free quota/ }).click()
  await expect(page).toHaveURL(/\/docs\/limits#free-quota/)
  await expect(page.getByRole('heading', { name: 'Free quota' })).toBeInViewport()
  await page.goto('/docs/nothing')
  await expect(page.getByRole('heading', { name: /There is no page/ })).toBeVisible()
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
    for (const path of ['/', '/docs/query-language', '/login', '/signup', '/oauth/consent?request=a', '/device?code=ABCD-EFGH', `/app/explore?q=${q}`, `/app/explore?q=${q}&tab=patterns`, '/app/explore?range=30m&tab=compare', '/app/explore?tab=chart', '/app/dashboards', '/app/monitors', '/app/monitors/new', '/app/datasets/shop', '/app/connect', '/app/connect/agent', '/app/settings', '/app/settings/security', '/app/settings/tokens', '/app/settings/members', '/app/settings/usage', '/app/settings/audit']) {
      await page.goto(path)
      await page.waitForLoadState('networkidle')
      expect.soft(await lowContrast(page), path).toEqual([])
      expect.soft(await nameless(page), path).toEqual([])
      expect.soft(await page.locator('h1').count(), `${path} has one h1`).toBeLessThanOrEqual(1)
    }
  })
}
