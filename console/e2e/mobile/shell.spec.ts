import { test, expect } from '../fixtures/auth'
import type { Page } from '@playwright/test'

const WORKSPACE = '/console/workspace/test-workspace'

const bar = (page: Page) => page.getByRole('navigation', { name: 'Main navigation' })
// The desktop sidebar's menu has the same name: the shell's account button tells them apart.
const shell = (page: Page) => page.getByRole('button', { name: 'Account menu' })
const meta = (page: Page, name: string) =>
  page.evaluate((n) => document.querySelector<HTMLMetaElement>(`meta[name="${n}"]`)?.content ?? null, name)

test.describe('Mobile shell', () => {
  test('shows the bottom bar and the More sheet', async ({ authenticatedPageWithData: page }) => {
    await page.goto(`${WORKSPACE}/`)
    await expect(bar(page).getByRole('link')).toHaveText(['Dashboard', 'Broadcasts', 'Contacts', 'Analytics'])
    await bar(page).getByRole('button', { name: 'More' }).click()
    const sheet = page.getByRole('dialog', { name: 'More' })
    await expect(sheet.getByRole('link')).toHaveText(['Automations', 'Transactional', 'Logs'])
    await expect(page.locator('aside')).toHaveCount(0)
  })

  test('opens every entry of the bar and of the More sheet on its mobile view', async ({
    authenticatedPageWithData: page
  }) => {
    await page.goto(`${WORKSPACE}/`)
    for (const [entry, heading] of [
      ['Contacts', 'Contacts'],
      ['Analytics', 'Web Analytics']
    ] as const) {
      await bar(page).getByRole('link', { name: entry }).click()
      await expect(page.getByRole('heading', { level: 1, name: heading })).toBeVisible()
    }
    for (const entry of ['Automations', 'Transactional', 'Logs']) {
      await bar(page).getByRole('button', { name: 'More' }).click()
      await page.getByRole('dialog', { name: 'More' }).getByRole('link', { name: entry }).click()
      await expect(page.getByRole('heading', { level: 1, name: entry })).toBeVisible()
      await expect(page.getByRole('heading', { name: 'This page is available on a computer' })).toHaveCount(0)
    }
  })

  test('carries the home screen metas, Notifuse by default', async ({ authenticatedPageWithData: page }) => {
    await page.goto(`${WORKSPACE}/`)
    expect(await meta(page, 'viewport')).toContain('viewport-fit=cover')
    expect(await meta(page, 'mobile-web-app-capable')).toBe('yes')
    expect(await meta(page, 'apple-mobile-web-app-capable')).toBe('yes')
    expect(await meta(page, 'apple-mobile-web-app-status-bar-style')).toBe('default')
    expect(await meta(page, 'color-scheme')).toBe('light')
    expect(await meta(page, 'apple-mobile-web-app-title')).toBe('Notifuse')
    await expect(page.locator('link[rel="apple-touch-icon"]')).toHaveCount(1)
    await expect(page.locator('link[rel="manifest"]')).toHaveAttribute('href', '/console/instance.webmanifest')
  })

  test('names the home screen icon after a branded instance', async ({ authenticatedPageWithData: page }) => {
    // Registered after the fixture's route, so it answers first.
    await page.route('**/config.js*', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'application/javascript',
        body: [
          'window.API_URL = "https://localapi.notifuse.com:4000";',
          'window.ROOT_EMAIL = "test@example.com";',
          'window.IS_INSTALLED = true;',
          `window.INSTANCE_BRANDING = ${JSON.stringify({
            custom: true,
            name: 'Acme',
            icon_url: '/console/neutral-icon.png',
            favicon_src: '/console/neutral-icon.png',
            revision: 'r1'
          })};`
        ].join('\n')
      })
    )
    await page.goto(`${WORKSPACE}/`)
    await expect.poll(() => meta(page, 'apple-mobile-web-app-title')).toBe('Acme')
  })

  test('switches to the full console, keeps it after a reload, and comes back', async ({
    authenticatedPageWithData: page
  }) => {
    await page.goto(`${WORKSPACE}/`)
    await page.getByRole('button', { name: 'Account menu' }).click()
    await page.getByRole('dialog', { name: 'Your account' }).getByRole('button', { name: /Full console/ }).click()
    await expect(page.locator('aside')).toHaveCount(1)
    await expect(shell(page)).toHaveCount(0)

    await page.reload()
    await expect(page.locator('aside')).toHaveCount(1)

    await page.locator('aside').getByRole('button', { name: /test@example.com/ }).click()
    await page.getByText('Mobile view').click()
    await expect(shell(page)).toBeVisible()
    await expect(page.locator('aside')).toHaveCount(0)
  })

  test('stays in the mobile view in landscape', async ({ authenticatedPageWithData: page }) => {
    await page.goto(`${WORKSPACE}/`)
    await expect(bar(page)).toBeVisible()
    await page.setViewportSize({ width: 844, height: 390 })
    await expect(shell(page)).toBeVisible()
    await expect(page.locator('aside')).toHaveCount(0)
  })
})
