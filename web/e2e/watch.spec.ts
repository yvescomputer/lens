import { expect, explore, test } from './test'

test.beforeEach(async ({ ada: _ }) => {})

test('builds and edits a dashboard', async ({ page }) => {
  await page.goto('/app/dashboards')
  await page.getByRole('button', { name: 'New dashboard' }).click()
  await page.getByLabel('Name').fill('Checkout')
  await page.getByRole('button', { name: 'Create' }).click()
  await expect(page.getByRole('heading', { name: 'Checkout' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Events by level' })).toBeVisible()

  await page.getByRole('button', { name: 'Edit', exact: true }).click()
  await page.getByRole('button', { name: 'Remove Errors', exact: true }).click()
  const first = page.getByRole('button', { name: /^Move Events by level/ })
  await first.focus()
  await page.keyboard.press('ArrowRight')
  await page.getByRole('button', { name: 'Save' }).click()
  await page.reload()
  await expect(page.getByRole('heading', { level: 2 }).first()).toHaveText('95th percentile of duration by service')
  await expect(page.getByRole('heading', { name: 'Errors', exact: true })).toHaveCount(0)
})

test('puts a query from Explore on a dashboard', async ({ page }) => {
  await page.goto(explore("['shop']\n| summarize n = count() by service", '&tab=chart'))
  await page.getByRole('button', { name: 'Share' }).click()
  await page.getByRole('button', { name: /dashboard/i }).click()
  await page.getByLabel('Panel title').fill('Events by service')
  await page.getByRole('dialog').getByRole('button', { name: /Add/ }).click()
  await page.goto('/app/dashboards')
  await page.getByRole('link', { name: /Shop health/ }).click()
  await expect(page.getByRole('heading', { name: 'Events by service' })).toBeVisible()
})

test('creates a monitor from a query and shows what it would have done', async ({ page }) => {
  await page.goto('/app/monitors/new?q=' + encodeURIComponent("['shop']\n| where level == \"error\""))
  await page.getByLabel('Name').fill('Any error')
  await expect(page.getByText(/Would have alerted \d+ times?/)).toBeVisible()
  await page.getByLabel('Threshold').fill('100000')
  await expect(page.getByText(/Quiet for the whole time shown/)).toBeVisible()
  await page.getByRole('button', { name: 'Start watching' }).click()
  await expect(page.getByRole('heading', { name: 'Any error' })).toBeVisible()
  await page.goto('/app/monitors')
  await expect(page.getByRole('listitem').filter({ hasText: 'Any error' })).toContainText('above 100,000 in 5m')
})

test('deletes a dataset only after typing its name', async ({ page }) => {
  await page.goto('/app/datasets/staging')
  await page.getByRole('button', { name: 'Delete staging' }).click()
  const confirm = page.getByRole('button', { name: 'Delete for good' })
  await expect(confirm).toBeDisabled()
  await page.getByLabel('Type staging to confirm').fill('staging')
  await confirm.click()
  await expect(page).toHaveURL(/\/app\/datasets$/)
  await expect(page.getByRole('link', { name: 'staging' })).toHaveCount(0)
})

test('goes anywhere from the command palette', async ({ page }) => {
  await page.goto('/app/datasets')
  await expect(page.getByRole('heading', { name: 'Datasets' })).toBeVisible()
  await page.keyboard.press('Control+k')
  await expect(page.getByRole('dialog').getByRole('combobox')).toBeFocused()
  await page.keyboard.type('audit')
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL(/settings\/audit/)
  await page.keyboard.press('?')
  await expect(page.getByRole('dialog', { name: /Keyboard/ })).toBeVisible()
})

test('shows the webhook secret again on the page of the monitor', async ({ page }) => {
  await page.goto('/app/monitors/new?q=' + encodeURIComponent("['shop']\n| where level == \"error\""))
  await page.getByLabel('Name').fill('Hooked')
  await page.getByLabel('Webhook').fill('https://example.com/hook')
  await page.getByRole('button', { name: 'Start watching' }).click()
  const secret = await page.getByRole('dialog').locator('pre').innerText()
  await page.getByRole('button', { name: 'I stored it' }).click()
  await page.getByText('Show the secret that signs its messages').click()
  await expect(page.getByText(secret.trim())).toBeVisible()
})

test('offers a way on when there is nothing to watch yet', async ({ page, as }, info) => {
  await as(`new-${info.testId}@example.com`)
  await page.goto('/app/monitors/new')
  await expect(page.getByRole('heading', { name: 'Nothing to watch yet' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'Send the first log' })).toHaveAttribute('href', '/app/connect')
})

test('leads back from things that do not exist', async ({ page }) => {
  for (const [kind, name] of [['monitors', 'Monitors'], ['dashboards', 'Dashboards'], ['datasets', 'Datasets']] as const) {
    await page.goto(`/app/${kind}/nope`)
    await expect(page.getByRole('alert')).toBeVisible()
    await expect(page.locator('main').getByRole('link', { name })).toBeVisible()
  }
})

test('the start page says what is wrong and what to ask about it', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write']).catch(() => {})
  await page.goto('/app')
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Alarm: Checkout errors.')
  await expect(page.getByText(/events in the last hour, \d+ of them errors\. The hour before had/)).toBeVisible()
  await expect(page.getByRole('button', { name: /failed: payment not confirmed/ })).toBeVisible()
  await expect(page.getByRole('row', { name: /^checkout/ })).toContainText('many more than before')

  await page.getByRole('button', { name: 'Ask your agent why' }).click()
  await expect(page.getByText('Prompt copied. Paste it to your agent')).toBeVisible()
  await page.getByRole('tab', { name: 'Day' }).click()
  await expect(page.getByText(/events in the last day/)).toBeVisible()
  await page.getByRole('button', { name: 'payments', exact: true }).click()
  await expect(page).toHaveURL(/explore.*payments.*range=24h/)
})
