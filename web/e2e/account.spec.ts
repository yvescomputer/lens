import { expect, test } from './test'

test('a new account gets from sign-up to its first visible log', async ({ page }, info) => {
  await page.goto('/')
  await page.getByRole('link', { name: 'Start free' }).first().click()
  await page.getByLabel('Name').fill('New Person')
  await page.getByLabel('Email').fill(`new-${info.testId}@example.com`)
  await page.getByLabel('Password', { exact: true }).fill('four random words here')
  await page.getByRole('button', { name: 'Create account' }).click()
  await page.getByLabel('Code').fill('123456')

  // No menu, no choice: the page after sign-up is the one that gets the first log in.
  await expect(page).toHaveURL(/\/app\/connect/)
  await page.getByRole('tab', { name: 'Do it yourself' }).click()
  await expect(page.getByText('Waiting for the first event')).toBeVisible()
  await page.getByRole('button', { name: 'Create token' }).click()
  await expect(page.locator('.code pre').first()).not.toContainText('YOUR_TOKEN')
  const command = await page.locator('.code pre').first().innerText()
  expect(command).toMatch(/Bearer lens_\w+/)

  // What the copied curl command does.
  const [, url] = /curl (\S+)/.exec(command)!
  const [, token] = /Bearer (\S+)"/.exec(command)!
  const sent = await page.request.post(url!, { headers: { Authorization: `Bearer ${token}` }, data: { level: 'info', service: 'terminal', message: 'hello from curl' } })
  expect(sent.ok()).toBe(true)
  await expect(page.getByRole('heading', { name: 'It works' })).toBeVisible()
  await page.getByRole('link', { name: /in Explore/ }).click()
  await expect(page.getByText('hello from curl')).toBeVisible()
})

test('signs in, comes back to where it was, and signs out', async ({ page }) => {
  await page.goto('/app/settings/usage')
  await expect(page).toHaveURL(/\/login\?next=/)
  await page.getByLabel('Email').fill('ada-login@example.com')
  await page.getByLabel('Password').fill('wrong')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page.getByRole('alert')).toBeVisible()
  await page.getByLabel('Password').fill('four random words here')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).toHaveURL(/\/app\/settings\/usage/)
  await page.getByRole('button', { name: 'Account' }).click()
  await page.getByRole('button', { name: 'Sign out' }).click()
  await expect(page).toHaveURL(/\/login/)
})

test('asks for the second factor', async ({ page }) => {
  await page.goto('/login')
  await page.getByLabel('Email').fill('2fa@example.com')
  await page.getByLabel('Password').fill('four random words here')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await page.getByLabel('Code').fill('123456')
  await expect(page).toHaveURL(/\/app/)
})

test('sets up two-factor sign-in with a QR code drawn in the page', async ({ page, ada: _ }) => {
  const outside: string[] = []
  page.on('request', (r) => !r.url().startsWith('http://127.0.0.1') && !r.url().startsWith('data:') && outside.push(r.url()))
  await page.goto('/app/settings/security')
  await page.getByRole('button', { name: 'Turn on' }).click()
  await page.getByLabel('Your password').fill('four random words here')
  await page.getByRole('button', { name: 'Continue' }).click()
  await expect(page.getByRole('img', { name: /QR code/ })).toBeVisible()
  await page.getByLabel('6 digits from the app').fill('123456')
  await expect(page.locator('.codes li')).toHaveCount(10)
  await page.getByRole('button', { name: 'I saved them' }).click()
  await expect(page.getByRole('button', { name: 'Turn off' })).toBeVisible()
  expect(outside).toEqual([])
})

test('makes a token that is shown once', async ({ page, ada: _ }) => {
  await page.goto('/app/settings/tokens')
  await page.getByRole('button', { name: 'New token' }).click()
  await expect(page.getByLabel('Name')).toBeFocused()
  await page.getByLabel('Name').fill('ci')
  await page.getByLabel(/Read logs/).check()
  await page.getByRole('button', { name: 'Create token' }).click()
  await expect(page.locator('.fresh code')).toHaveText(/^lens_/)
  await page.getByRole('button', { name: 'Done' }).click()
  await expect(page.getByRole('row', { name: /ci/ }).first()).toContainText('ingest, query')
})

test('answers an agent that asks for access', async ({ page, ada: _ }) => {
  await page.goto('/oauth/consent?request=abc')
  await expect(page.getByRole('heading', { name: 'Connect Claude Code' })).toBeVisible()
  await expect(page.getByText('an app on this computer')).toBeVisible()
  await page.getByLabel(/Create, change and delete/).uncheck()
  const answer = page.waitForRequest((r) => r.method() === 'POST' && r.url().includes('/v1/oauth/requests/'))
  await page.getByRole('button', { name: 'Allow' }).click()
  expect((await answer).postDataJSON()).toMatchObject({ approve: true, scopes: ['query'] })
})

test('takes a new code that is pasted over a wrong one', async ({ page }, info) => {
  await page.goto(`/verify?email=new-${info.testId}@example.com`)
  await page.getByLabel('Code').fill('000000')
  await expect(page.getByRole('alert')).toBeVisible()
  await page.getByLabel('Code').fill('123456')
  await expect(page).toHaveURL(/\/app/)
})

test('sends someone who never confirmed the address to the code they already have', async ({ page }) => {
  await page.route('**/v1/auth/login', (r) => r.fulfill({ status: 403, json: { error: { code: 'email_unverified', message: 'This email address is not confirmed yet.' } } }))
  await page.goto('/login')
  await page.getByLabel('Email').fill('new-late@example.com')
  await page.getByLabel('Password').fill('four random words here')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await page.getByRole('link', { name: 'Enter the code' }).click()
  await expect(page).toHaveURL(/\/verify\?email=new-late/)
})

test('says what is wrong with a link that lost its token', async ({ page, ada: _ }) => {
  for (const path of ['/reset', '/invite']) {
    await page.goto(path)
    await expect(page.getByRole('heading', { name: 'This link is not complete' })).toBeVisible()
  }
})

test('opens the organisation that an invite or a link is about', async ({ page, ada: _ }) => {
  const orgs = [{ id: 'org_own', name: 'My own', role: 'owner' }, { id: 'org_team', name: 'The team', role: 'member' }]
  await page.route('**/v1/me', (r) => r.fulfill({ json: { user: { id: 'usr_1', email: 'grace@example.com', name: 'Grace', two_factor: false }, orgs } }))
  await page.route('**/v1/invites/accept', (r) => r.fulfill({ json: { org: orgs[1] } }))
  const asked = page.waitForRequest((r) => r.url().endsWith('/v1/datasets') && r.headers()['x-lens-org'] === 'org_team')
  await page.goto('/invite?token=lensi_abc')
  await page.getByRole('button', { name: 'Accept invite' }).click()
  await asked
  await expect(page).toHaveURL(/\/app\?org=org_team/)

  // A mail about a monitor, opened while the other organisation is the current one.
  await page.evaluate(() => localStorage.setItem('lens.org', 'org_own'))
  const monitor = page.waitForRequest((r) => r.url().includes('/v1/monitors/mon_1'))
  await page.goto('/app/monitors/mon_1?org=org_team')
  expect((await monitor).headers()['x-lens-org']).toBe('org_team')
  await page.getByRole('button', { name: 'Account' }).click()
  await page.getByRole('button', { name: /My own/ }).click()
  await expect.poll(() => page.evaluate(() => localStorage.getItem('lens.org'))).toBe('org_own')
})

test('an agent sets up an app while the person watches', async ({ page, as }, info) => {
  await as(`new-agent-${info.testId}@example.com`)
  const post = async (path: string, data: unknown) => expect((await page.request.post(path, { data })).ok()).toBe(true)
  await page.goto('/app')
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Hand it to your agent.')
  const prompt = page.locator('.prompt-line')
  await expect(prompt).toHaveText(/^Set up Lens in this project\. Read https:\S+\/setup\/lenst_\w+ and follow it\.$/)
  await page.getByRole('tab', { name: 'Codex' }).click()
  await expect(prompt).toHaveText(/^codex "Set up/)

  // A reload keeps the link that was copied.
  const link = await prompt.innerText()
  await page.reload()
  await page.getByRole('tab', { name: 'Codex' }).click()
  await expect(prompt).toHaveText(link)

  await post('/v1/setups/claim', { agent: 'Codex', app: 'web-shop' })
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Codex is in.')
  await post('/v1/setups/steps', { step: 'look', note: 'A shop with 14 routes <b>and</b> no logs' })
  await expect(page.getByText('A shop with 14 routes <b>and</b> no logs')).toBeVisible()
  await post('/v1/setups/steps', { step: 'install', note: 'One event per request' })
  await post('/v1/ingest/web-shop', [{ level: 'info', service: 'web', message: 'request finished', status: 200 }])
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('First log arrived.')
  await expect(page.getByText('One event has arrived')).toBeVisible()
  await post('/v1/setups/steps', { step: 'event', note: 'GET / arrived' })
  await post('/v1/monitors', { name: 'web-shop errors', query: "['web-shop'] | where level == 'error' | count", window: '5m', interval: '1m', op: '>', threshold: 5, notify: { emails: [] }, enabled: true })
  await post('/v1/setups/steps', { step: 'watch', note: 'Mails you above 5 errors' })
  await expect(page.getByRole('link', { name: 'web-shop errors' })).toBeVisible()
  await post('/v1/setups/steps', { step: 'done', note: 'Done', questions: [{ ask: 'What came in?', query: "['web-shop'] | summarize n = count() by message" }] })
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('web-shop is talking.')

  await page.getByRole('button', { name: 'Create production token' }).click()
  await expect(page.locator('.ready .code pre')).toContainText(/LENS_TOKEN=lens_\w+\nLENS_DATASET=web-shop/)
  await page.getByRole('link', { name: /What came in/ }).click()
  await expect(page).toHaveURL(/\/app\/explore/)
  await expect(page.getByText('request finished').first()).toBeVisible()

  await page.goBack()
  await page.getByRole('button', { name: 'End this setup' }).click()
  await page.getByRole('button', { name: 'End setup' }).click()
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Hand it to your agent.')
})

test('buys a plan and limits what more logs may cost', async ({ page, ada: _ }) => {
  await page.goto('/app/settings/plan?choose=pro')
  await page.getByRole('button', { name: 'Continue with Pro' }).click()
  await expect(page.getByText('Pro renews on')).toBeVisible()
  await expect(page).toHaveURL(/\/app\/settings\/plan$/)
  await page.getByLabel(/Monthly limit/).fill('0.5')
  await expect(page.getByRole('button', { name: 'Allow extra usage' })).toBeDisabled()
  await page.getByLabel(/Monthly limit/).fill('30')
  await expect(page.getByText('That is up to 200 GB more.')).toBeVisible()
  await page.getByRole('button', { name: 'Allow extra usage' }).click()
  await expect(page.getByText(/and stop at \$30 a month/)).toBeVisible()
  await page.getByRole('button', { name: 'Change to Ultra' }).click()
  await page.getByRole('dialog').getByRole('button', { name: 'Change to Ultra' }).click()
  await expect(page.getByText('Ultra renews on')).toBeVisible()
  await page.getByRole('button', { name: 'Turn off extra usage' }).click()
  await expect(page.getByRole('button', { name: 'Allow extra usage' })).toBeVisible()
})
