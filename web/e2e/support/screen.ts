import type { Browser, BrowserContext, Page, Route } from '@playwright/test'

/** The console session of support/owner.ts, as far as opening a page needs it. */
type Owner = { signIn: (context: BrowserContext, origin: string) => Promise<void> }

/**
 * Opens pages, each as a visitor of its own to the rate limiter (as
 * a11y.spec.ts explains), with every other site shut out.
 *
 * `net` is the second number of the address, one per spec file, so two files
 * never share a visitor.
 */
export function visitors(net: number) {
  let seen = 0
  return async function visit(
    browser: Browser,
    baseURL: string,
    size: { width: number; height: number },
    owner?: Owner,
  ): Promise<Page> {
    seen += 1
    const context = await browser.newContext({
      baseURL,
      viewport: size,
      extraHTTPHeaders: { 'X-Forwarded-For': `10.${net}.${Math.floor(seen / 250) % 250}.${(seen % 250) + 1}` },
      locale: 'en-US',
      timezoneId: 'America/New_York',
    })
    if (owner) await owner.signIn(context, baseURL)
    const origin = new URL(baseURL).origin
    await context.route(
      (url) => url.origin !== origin,
      (route) => route.abort(),
    )
    return context.newPage()
  }
}

/** Matches one API address whatever its query, for `page.route`. */
export function at(pathname: string) {
  return (url: URL) => url.pathname === pathname
}

/**
 * Lets the server answer and changes what the page is told, so a state that
 * would take a year of bookings to reach can be looked at. Only the browser
 * sees it; nothing in the database moves.
 */
export async function told(
  page: Page,
  pathname: string,
  change: (body: any) => unknown,
) {
  await page.route(at(pathname), async (route: Route) => {
    if (route.request().method() !== 'GET') return route.fallback()
    const response = await route.fetch()
    await route.fulfill({ response, json: change(await response.json()) })
  })
}
