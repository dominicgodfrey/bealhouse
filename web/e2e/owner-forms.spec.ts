import { expect, test, type Browser, type Page } from '@playwright/test'

import { openConsole } from './support/owner'

/**
 * The console's forms when something happens in the middle: an answer that is
 * late or never comes, an edit made while a save is on its way, a session or a
 * day that ends under an open screen.
 *
 * Most answers here are given by a route, so nothing is saved and the moment in
 * between lasts as long as the test needs.
 */

let owner: Awaited<ReturnType<typeof openConsole>>

test.beforeAll(async () => {
  owner = await openConsole()
})

test.afterAll(async () => {
  await owner?.close()
})

let visitor = 0

async function consolePage(browser: Browser, baseURL: string): Promise<Page> {
  visitor += 1
  const context = await browser.newContext({
    baseURL,
    // Its own address to the rate limiter, as a11y.spec.ts does.
    extraHTTPHeaders: { 'X-Forwarded-For': `10.95.0.${(visitor % 250) + 1}` },
    locale: 'en-US',
    timezoneId: 'America/New_York',
  })
  await owner.signIn(context, baseURL)
  return context.newPage()
}

/** Holds a route's answer until told to let it go. */
function held() {
  let release!: () => void
  const released = new Promise<void>((resolve) => (release = resolve))
  return { released, release }
}

/**
 * An editor that saves its list whole must not be able to save a list it never
 * had. While the nearby places are on their way, or after they failed to
 * arrive, one press of "Save the list" would leave the public page with none.
 */
test('the nearby list cannot be saved before it has loaded', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const answer = held()
  let working = false
  const saved: { name: string }[][] = []
  const places = ['Franconia Notch', 'Chutters'].map((name) => ({
    name,
    distance: '15 minutes away',
    description: '',
    url: '',
  }))
  await page.route('**/api/admin/attractions', async (route) => {
    if (route.request().method() === 'PUT') {
      saved.push(route.request().postDataJSON())
      return route.fulfill({ status: 204, body: '' })
    }
    if (working) return route.fulfill({ json: places })
    await answer.released
    return route.fulfill({ status: 500, json: { error: 'something went wrong' } })
  })

  await page.goto('/admin/pages')
  const save = page.getByRole('button', { name: 'Save the list' })
  const add = page.getByRole('button', { name: 'Add a place' })

  await expect(page.getByText('Loading the list')).toBeVisible()
  await expect(save).toHaveCount(0)
  await expect(add).toHaveCount(0)

  answer.release()
  await expect(page.getByRole('alert')).toBeVisible()
  await expect(save).toHaveCount(0)
  await expect(add).toHaveCount(0)

  // With the list there, it is edited and saved as ever.
  working = true
  await page.reload()
  await add.click()
  await page.getByLabel('Name', { exact: true }).last().fill('The new bakery')
  await save.click()
  await expect(page.getByText('Saved. The local area page shows it now.')).toBeVisible()
  expect(saved.map((list) => list.map((p) => p.name))).toEqual([
    ['Franconia Notch', 'Chutters', 'The new bakery'],
  ])
  await page.context().close()
})
