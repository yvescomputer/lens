import { expect, explore, rows, test, tooWide } from './test'

test('nothing is wider than the screen', async ({ page, ada: _ }) => {
  test.setTimeout(90_000)
  for (const path of ['/', '/docs', '/docs/query-language', '/docs/api', '/login', '/signup', '/device?code=ABCD-EFGH', '/oauth/consent?request=a', '/app/explore', '/app/explore?tab=patterns', '/app/explore?tab=chart', '/app/explore?range=30m&tab=compare', '/app/now', '/app/dashboards', '/app/dashboards/dash_1', '/app/monitors', '/app/monitors/mon_1', '/app/monitors/new', '/app/datasets', '/app/datasets/shop', '/app/connect', '/app/connect/app', '/app/connect/agent', '/docs/terms', '/app/settings', '/app/settings/security', '/app/settings/tokens', '/app/settings/members', '/app/settings/plan', '/app/settings/usage', '/app/settings/audit']) {
    await page.goto(path)
    await page.waitForLoadState('networkidle')
    expect.soft(await tooWide(page), path).toBeLessThanOrEqual(0)
  }
})

test('explores with a thumb', async ({ page, ada: _ }) => {
  await page.goto(explore("['shop']\n| where level == \"error\""))
  await rows(page).first().tap()
  await expect(page.locator('.detail')).toBeVisible()
  await page.getByRole('button', { name: 'Trace', exact: true }).tap()
  await expect(page.getByRole('complementary', { name: 'Trace' })).toContainText('3 services')
  await page.getByRole('button', { name: 'Close' }).tap()
  await page.getByRole('button', { name: 'Fields' }).tap()
  await page.getByRole('dialog').getByRole('button', { name: /^level: warn/ }).tap()
  await page.getByRole('button', { name: 'Show only this' }).tap()
  await expect(page).toHaveURL(/warn/)
  await page.keyboard.press('Escape')
  await page.getByRole('navigation', { name: 'Main' }).last().getByRole('link', { name: 'Monitors' }).tap()
  await expect(page.getByRole('heading', { name: 'Monitors' })).toBeVisible()
})
