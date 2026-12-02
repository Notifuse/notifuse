import { test, expect } from '../fixtures/auth'

const WORKSPACE = '/console/workspace/test-workspace'

test.describe('Mobile deep links', () => {
  test('opens a broadcast from its desktop link', async ({ authenticatedPageWithData: page }) => {
    await page.goto(`${WORKSPACE}/broadcasts?broadcast=bc-2`)
    await expect(page.getByRole('heading', { level: 1, name: 'Product Launch' })).toBeVisible()
    await page.getByRole('button', { name: 'Broadcasts' }).click()
    await expect(page.getByRole('heading', { level: 1, name: 'Broadcasts' })).toBeVisible()
    await expect(page).toHaveURL(/\/broadcasts$/)
  })

  for (const compose of ['new', 'bc-1']) {
    test(`shows the desktop-only notice for the composer (${compose})`, async ({ authenticatedPageWithData: page }) => {
      await page.goto(`${WORKSPACE}/broadcasts?compose=${compose}`)
      await expect(page.getByRole('heading', { name: 'This page is available on a computer' })).toBeVisible()
    })
  }

  test('shows the desktop-only notice on a page without a mobile view', async ({ authenticatedPageWithData: page }) => {
    await page.goto(`${WORKSPACE}/templates`)
    await expect(page.getByRole('heading', { level: 1, name: 'Templates' })).toBeVisible()
    await expect(page.getByRole('heading', { name: 'This page is available on a computer' })).toBeVisible()
    await page.getByRole('link', { name: 'Back to the dashboard' }).click()
    await expect(page.getByRole('heading', { level: 1, name: 'Dashboard' })).toBeVisible()
  })

  test('keeps the status filter of a desktop link', async ({ authenticatedPageWithData: page }) => {
    await page.goto(`${WORKSPACE}/broadcasts?status=sent`)
    await expect(page.getByRole('group', { name: 'Status' }).getByRole('button', { name: /^Sent/ })).toHaveAttribute(
      'aria-pressed',
      'true'
    )
  })

  test('keeps the period of a desktop link', async ({ authenticatedPageWithData: page }) => {
    // The mocks hold no message, and the dashboard offers no period before the first send: one message
    // sent three days ago keeps the Period control on screen. Registered after the fixture's routes, so it
    // answers first.
    const sentAt = new Date(Date.now() - 3 * 24 * 3600 * 1000).toISOString()
    await page.route('**/api/messages.list*', (route) =>
      route.fulfill({
        contentType: 'application/json',
        body: JSON.stringify({ messages: [{ id: 'm-1', created_at: sentAt }], has_more: false })
      })
    )
    await page.goto(`${WORKSPACE}/?period=7d`)
    await expect(page.getByRole('group', { name: 'Period' }).getByRole('button', { name: '7 days' })).toHaveAttribute(
      'aria-pressed',
      'true'
    )
  })

  // The redirect routes keep redirecting, to a page that has no mobile view yet.
  for (const [path, title] of [
    ['/settings', 'Settings'],
    ['/web-analytics', 'Web Analytics']
  ] as const) {
    test(`follows the redirect of ${path} to its notice`, async ({ authenticatedPageWithData: page }) => {
      await page.goto(`${WORKSPACE}${path}`)
      await expect(page).not.toHaveURL(new RegExp(`${path}$`))
      await expect(page.getByRole('heading', { level: 1, name: title })).toBeVisible()
      await expect(page.getByRole('heading', { name: 'This page is available on a computer' })).toBeVisible()
    })
  }
})
