import { expect, test } from '@playwright/test'

import { answered, Complaints, lostBefore, strike, together, wrong } from './support/faults'
import { told, visitors } from './support/screen'

/**
 * The site on a bad connection.
 *
 * One request at a time has something go wrong with it once (support/faults.ts):
 * ten seconds late, lost before it reached the inn, lost on the way back after
 * the inn had acted on it, refused with a 500, with a proxy's page of HTML,
 * with "slow down", or with nothing at all. After each, the page must
 *
 * - still be a page: never blank, and never a sentence written for a machine;
 * - say nothing untrue: that nothing is free, that nothing was cancelled, that
 *   a payment did not go through, when all that failed was the asking;
 * - offer a way on where the person is in the middle of something;
 * - have done the thing at most once, however many times it is pressed.
 *
 * What is wrong is collected and reported together, grouped by complaint, so
 * one run says all of it.
 */

// The list is complete the first time, and each entry is made fresh.
test.describe.configure({ retries: 0 })

const PHONE = { width: 390, height: 844 }
const visit = visitors(95)

/**
 * The policies page falls back to the wording the site came with for a section
 * the owner has not written. A section the owner *has* written and the page
 * could not fetch is not that: showing the shipped terms in its place tells a
 * guest, on the page they are asked to agree to, terms the inn does not have.
 */
test('the policies never show the shipped terms in place of the inn’s own', async ({ browser, baseURL }) => {
  const heard = new Complaints()
  const own = 'Cancelling\nCancel more than 21 days before you arrive and you are refunded in full.'
  await together([lostBefore, ...answered], async (fault) => {
    const page = await visit(browser, baseURL!, PHONE)
    await told(page, '/api/copy/policies-cancelling', (c) => ({ ...c, written: true, body: own }))
    await page.goto('/policies')
    await expect(page.getByText(/more than 21 days/)).toBeVisible()

    await strike(page, 'GET', '/api/copy/policies-cancelling', fault)
    await page.reload()
    await expect(page.getByText(/^Loading/)).toHaveCount(0)
    await page.waitForTimeout(300)
    if (/Cancel more than \d+ days? before you arrive/.test(await page.locator('main').innerText())) {
      const said = (await page.locator('main').innerText()).match(/Cancel more than \d+ days?/)![0]
      if (!said.includes('21')) heard.add(`untrue: “${said}”`, `policies, ${fault.name}`)
    }
    for (const w of await wrong(page)) heard.add(w, `policies, ${fault.name}`)

    // Only that one request failed, so asking again is all it takes.
    await page.getByRole('button', { name: 'Try again' }).click()
    await expect(page.getByText(/more than 21 days/)).toBeVisible()
    await page.context().close()
  })
  expect(heard.list()).toEqual([])
})
