import { expect, explore, query, rows, test } from './test'

const ERRORS = "['shop']\n| where level == \"error\""

test.beforeEach(async ({ ada: _ }) => {})

test('filters by clicking, and the address holds the query', async ({ page }) => {
  await page.goto('/app/explore')
  await expect(rows(page).first()).toBeVisible()
  await page.locator('.explore-facets').getByRole('button', { name: /^level: error/ }).click()
  await page.getByRole('button', { name: 'Show only this' }).click()
  await expect.poll(() => query(page)).toBe("['shop'] | where level == \"error\"")
  await expect(rows(page).first().locator('.lvl')).toHaveText('error')

  await rows(page).first().click()
  await page.getByRole('button', { name: /^region:/ }).click()
  await page.getByRole('button', { name: 'Hide this' }).click()
  await expect.poll(() => query(page)).toContain('region != "eu-west"')
  await expect(page.getByText('No event matches')).toBeVisible()

  await page.goBack()
  await expect(rows(page).first()).toBeVisible()
  await page.getByRole('button', { name: /Remove.*level/ }).click()
  await expect.poll(() => query(page)).toBe("['shop']")
})

test('completes a query while typing', async ({ page }) => {
  await page.goto('/app/explore')
  await expect(rows(page).first()).toBeVisible()
  await page.keyboard.press('/')
  const bar = page.getByRole('combobox', { name: 'Query' })
  await expect(bar).toBeFocused()
  await bar.pressSequentially('serv')
  await expect(page.getByRole('option', { name: /service/ }).first()).toBeVisible()
  await page.keyboard.press('Tab')
  await bar.pressSequentially('== "payments"')
  await page.keyboard.press('Escape')
  await page.keyboard.press('Enter')
  await expect.poll(() => query(page)).toBe("['shop'] | where service == \"payments\"")
  await expect(rows(page).first().locator('.row-service')).toHaveText('payments')
})

test('plain words search the text', async ({ page }) => {
  await page.goto('/app/explore')
  await expect(rows(page).first()).toBeVisible()
  await page.keyboard.press('/')
  await page.keyboard.type('timed out')
  await page.keyboard.press('Enter')
  await expect(rows(page).first()).toContainText('timed out')
})

test('shows where a query is wrong', async ({ page }) => {
  await page.goto(explore("['shop']\n| wher level"))
  await expect(page.getByRole('alert')).toContainText('Did you mean where?')
})

test('zooms by dragging over the histogram', async ({ page }) => {
  await page.goto('/app/explore')
  await expect(rows(page).first()).toBeVisible()
  const box = (await page.locator('.histogram svg').boundingBox())!
  await page.mouse.move(box.x + box.width * 0.5, box.y + 30)
  await page.mouse.down()
  await page.mouse.move(box.x + box.width * 0.6, box.y + 30, { steps: 5 })
  await page.mouse.up()
  await expect(page).toHaveURL(/start=.*end=/)
  const p = new URL(page.url()).searchParams
  const minutes = (Date.parse(p.get('end')!) - Date.parse(p.get('start')!)) / 6e4
  expect(minutes).toBeGreaterThan(4)
  expect(minutes).toBeLessThan(9)
})

test('takes a typed time range', async ({ page }) => {
  await page.goto('/app/explore')
  await page.getByRole('button', { name: /Last hour/ }).click()
  await page.getByLabel('Any range').fill('45m')
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL(/range=45m/)
  await expect(page.getByRole('button', { name: /45m|45 min/ })).toBeVisible()
})

test('opens an event, its trace and its surroundings with the keyboard and the mouse', async ({ page }) => {
  await page.goto(explore(ERRORS))
  await expect(rows(page).first()).toBeVisible()
  await page.keyboard.press('j')
  await page.keyboard.press('j')
  await page.keyboard.press('Enter')
  await expect(page.locator('.detail')).toBeVisible()
  await expect(page).toHaveURL(/event=/)
  await page.getByRole('button', { name: 'Trace', exact: true }).click()
  await expect(page.getByRole('complementary', { name: 'Trace' })).toContainText('3 services')
  await page.getByRole('button', { name: 'Before and after' }).click()
  await expect(page.getByRole('complementary', { name: 'Before and after' })).toContainText('GET')
  await page.keyboard.press('Escape')
  await page.keyboard.press('Escape')
  await expect(page.locator('.detail')).toHaveCount(0)
})

test('copies an event as JSON, LQL and a prompt', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  await page.goto(explore(ERRORS))
  await rows(page).first().click()
  const copied = async (name: RegExp) => {
    await page.locator('.detail').getByRole('button', { name: 'Copy', exact: true }).click()
    await page.getByRole('button', { name }).click()
    return page.evaluate(() => navigator.clipboard.readText())
  }
  expect(JSON.parse(await copied(/JSON/))).toMatchObject({ level: 'error' })
  expect(await copied(/LQL/)).toContain("['shop']")
  expect(await copied(/agent|prompt/i)).toContain('get_trace')
})

test('follows live events and pauses', async ({ page }) => {
  await page.goto('/app/explore')
  await expect(rows(page).first()).toBeVisible()
  await page.keyboard.press('t')
  await expect(page).toHaveURL(/live=1/)
  const top = () => rows(page).first().innerText()
  const before = await top()
  await expect.poll(top, { timeout: 15_000 }).not.toBe(before)
  await page.getByRole('button', { name: 'Pause' }).click()
  const paused = await top()
  await expect(page.locator('.explore-status')).toContainText(/Paused, [1-9]\d* events? waiting/, { timeout: 15_000 })
  expect(await top()).toBe(paused)
  await page.getByRole('button', { name: 'Resume' }).click()
  await expect.poll(top).not.toBe(paused)
})

test('groups, draws and compares', async ({ page }) => {
  await page.goto('/app/explore')
  await page.getByRole('tab', { name: 'Patterns' }).click()
  await page.getByRole('button', { name: /charge failed for/ }).click()
  await expect(page.getByRole('tab', { name: 'Logs' })).toHaveAttribute('aria-selected', 'true')
  await expect(rows(page).first()).toContainText('charge failed')

  await page.goto('/app/explore?range=30m')
  await page.getByRole('tab', { name: 'Compare' }).click()
  await expect(page.getByRole('row', { name: /ProviderTimeout/ })).toContainText('new')

  await page.getByRole('tab', { name: 'Chart' }).click()
  await page.getByLabel('Split by').selectOption('service')
  await expect.poll(() => query(page)).toContain('summarize')
  await expect(page.locator('.pane .chart').first()).toBeVisible()
})

test('scrolls 50,000 rows smoothly', async ({ page, as }, info) => {
  test.setTimeout(90_000)
  await as(`big-${info.testId}@example.com`)
  await page.goto('/app/explore?range=6h')
  await expect(rows(page).first()).toBeVisible()
  // Each trip to the end loads the next page of older events.
  await expect
    .poll(
      () =>
        page.locator('.log-scroll').evaluate((el) => {
          el.scrollTop = el.scrollHeight
          return Math.round(el.querySelector<HTMLElement>('.log-rows')!.offsetHeight / 24)
        }),
      { timeout: 60_000, intervals: [50] },
    )
    .toBeGreaterThan(49_000)
  expect(await rows(page).count()).toBeLessThan(150)
  const frames = await page.locator('.log-scroll').evaluate(async (el) => {
    const times: number[] = []
    let last = performance.now()
    for (let i = 0; i < 180; i++) {
      el.scrollTop = i < 90 ? el.scrollHeight - i * 3000 : i * 9000
      await new Promise(requestAnimationFrame)
      const now = performance.now()
      times.push(now - last)
      last = now
    }
    return times.sort((a, b) => a - b)
  })
  const [median, p95] = [frames[90]!, frames[171]!]
  info.annotations.push({ type: 'frames', description: `median ${median.toFixed(1)} ms, p95 ${p95.toFixed(1)} ms` })
  console.log(`50,000 rows: median frame ${median.toFixed(1)} ms, p95 ${p95.toFixed(1)} ms`)
  expect(median).toBeLessThan(20)
  expect(p95).toBeLessThan(50)
})

test('says when a query names a field that no event has', async ({ page }) => {
  const warning = 'No event in this dataset has the field `servce`, so it is null everywhere. Did you mean `service`?'
  await page.route('**/v1/query', async (r) => {
    const answer = await r.fetch()
    await r.fulfill({ response: answer, json: { ...(await answer.json()), warnings: [warning] } })
  })
  for (const [q, more] of [['| where servce == "web"', ''], ['| summarize n = count() by servce', '&tab=chart']] as const) {
    await page.goto(explore(`['shop']\n${q}`, more))
    await expect(page.getByText('Did you mean service?')).toBeVisible()
  }
})

test('shows every level of a pattern and the colour of the usual one', async ({ page }) => {
  await page.route('**/v1/patterns', (r) => r.fulfill({ json: { matched: 10, sampled: false, patterns: [{ template: 'POST /api/checkout <*>', count: 10, share: 1, levels: ['info', 'error'], services: ['web'], histogram: [5, 5], first_seen: new Date().toISOString(), last_seen: new Date().toISOString() }] } }))
  await page.goto(explore("['shop']", '&tab=patterns'))
  await expect(page.locator('.pattern')).toContainText('info, error')
  await expect(page.locator('.pattern')).toHaveClass(/lv-info/)
})

test('keeps the counts of a long value inside the column', async ({ page }) => {
  await page.route('**/v1/query', async (r) => {
    const answer = await r.fetch()
    await r.fulfill({ response: answer, body: (await answer.text()).replaceAll('"checkout"', '"a-service-with-a-really-long-name-that-goes-on-and-on"') })
  })
  await page.goto(explore("['shop']"))
  await expect(page.locator('.explore-facets').getByText('a-service-with-a-really-long-name')).toBeVisible()
  expect(await page.locator('.explore-facets').evaluate((el) => Math.max(...[...el.querySelectorAll('*')].map((x) => x.getBoundingClientRect().right)) - el.getBoundingClientRect().right)).toBeLessThanOrEqual(0)
})
