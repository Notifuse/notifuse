import { test, expect } from '../fixtures/auth'
import type { Page } from '@playwright/test'

const WORKSPACE = '/console/workspace/test-workspace'

const overflow = (page: Page) => page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)

test.describe('Mobile pages fit the phone', () => {
  const pages = [
    ['the dashboard', `${WORKSPACE}/`, 'Dashboard'],
    ['the broadcasts', `${WORKSPACE}/broadcasts`, 'Broadcasts'],
    ['a broadcast', `${WORKSPACE}/broadcasts?broadcast=bc-2`, 'Product Launch'],
    ['a page for a computer', `${WORKSPACE}/templates`, 'Templates']
  ] as const
  for (const [name, url, heading] of pages) {
    test(`${name} has no horizontal scroll`, async ({ authenticatedPageWithData: page }) => {
      await page.goto(url)
      await expect(page.getByRole('heading', { level: 1, name: heading })).toBeVisible()
      await page.waitForLoadState('networkidle')
      expect(await overflow(page)).toBeLessThanOrEqual(0)
    })
  }

  test('the workspace picker has no horizontal scroll', async ({ authenticatedPageWithData: page }) => {
    await page.goto('/console/')
    await page.waitForLoadState('networkidle')
    expect(await overflow(page)).toBeLessThanOrEqual(0)
  })

  test('the sign-in page has no horizontal scroll', async ({ page }) => {
    await page.route('**/config.js*', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'application/javascript',
        body: 'window.API_URL = "https://localapi.notifuse.com:4000"; window.IS_INSTALLED = true;'
      })
    )
    await page.goto('/console/signin')
    await page.waitForLoadState('networkidle')
    expect(await overflow(page)).toBeLessThanOrEqual(0)
  })
})
