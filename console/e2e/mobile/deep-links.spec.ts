import { test, expect } from '../fixtures/auth'
import { WORKSPACE, enableWebAnalytics } from './pages'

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

  test('follows the redirect of /settings to its notice', async ({ authenticatedPageWithData: page }) => {
    await page.goto(`${WORKSPACE}/settings`)
    await expect(page).not.toHaveURL(/\/settings$/)
    await expect(page.getByRole('heading', { level: 1, name: 'Settings' })).toBeVisible()
    await expect(page.getByRole('heading', { name: 'This page is available on a computer' })).toBeVisible()
  })

  test('follows the redirect of /web-analytics to the install notice of a workspace without it', async ({
    authenticatedPageWithData: page
  }) => {
    await page.goto(`${WORKSPACE}/web-analytics`)
    await expect(page).toHaveURL(/\/web-analytics\/dashboard/)
    await expect(page.getByRole('heading', { level: 1, name: 'Web Analytics' })).toBeVisible()
    await expect(page.getByRole('heading', { name: "Web analytics isn't installed" })).toBeVisible()
  })

  test('opens the web analytics dashboard with the period of a desktop link, and its live page', async ({
    authenticatedPageWithData: page
  }) => {
    await enableWebAnalytics(page)
    await page.goto(`${WORKSPACE}/web-analytics/dashboard?period=previous_28_days`)
    await expect(page.getByRole('combobox', { name: 'Period' })).toHaveValue('previous_28_days')
    await expect(page.getByRole('region', { name: 'Key figures' })).toBeVisible()
    await page.getByRole('link', { name: /live/ }).click()
    await expect(page.getByRole('heading', { level: 1, name: 'Live' })).toBeVisible()
    await expect(page.getByText(/live now/)).toBeVisible()
    await page.getByRole('button', { name: 'Web Analytics' }).click()
    await expect(page).toHaveURL(/\/web-analytics\/dashboard/)
  })

  test('shows the desktop-only notice on a web analytics section for a computer', async ({
    authenticatedPageWithData: page
  }) => {
    await page.goto(`${WORKSPACE}/web-analytics/explore`)
    await expect(page.getByRole('heading', { name: 'This page is available on a computer' })).toBeVisible()
  })

  for (const [path, heading, back] of [
    ['/contacts?contact=john%40example.com', 'John Doe', 'Contacts'],
    ['/transactional-notifications?notification=transactional-1', 'Password Reset', 'Transactional'],
    ['/automations?automation=auto-welcome', 'Welcome series', 'Automations']
  ] as const) {
    test(`opens ${path} from its desktop link, and goes back to its list`, async ({ authenticatedPageWithData: page }) => {
      await page.goto(`${WORKSPACE}${path}`)
      await expect(page.getByRole('heading', { level: 1, name: heading })).toBeVisible()
      await page.getByRole('button', { name: back }).click()
      await expect(page.getByRole('heading', { level: 1, name: back })).toBeVisible()
    })
  }

  for (const path of ['/automations?automation=new', '/transactional-notifications?new=true']) {
    test(`shows the desktop-only notice to create from ${path}`, async ({ authenticatedPageWithData: page }) => {
      await page.goto(`${WORKSPACE}${path}`)
      await expect(page.getByRole('heading', { name: 'This page is available on a computer' })).toBeVisible()
    })
  }
})
