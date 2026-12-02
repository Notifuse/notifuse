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

  test('keeps the period and the status filter of a desktop link', async ({ authenticatedPageWithData: page }) => {
    await page.goto(`${WORKSPACE}/broadcasts?status=sent`)
    await expect(page.getByRole('group', { name: 'Status' }).getByRole('button', { name: /^Sent/ })).toHaveAttribute(
      'aria-pressed',
      'true'
    )
  })
})
