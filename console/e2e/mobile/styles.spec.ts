import { test, expect } from '../fixtures/auth'
import type { Locator } from '@playwright/test'

const WORKSPACE = '/console/workspace/test-workspace'

// antd's reset is unlayered and beats Tailwind's utilities on headings and form controls: these are the
// styles the mobile screens' classes ask for, as the browser computes them.
const style = (locator: Locator) =>
  locator.evaluate((element) => {
    const computed = getComputedStyle(element)
    return {
      fontSize: computed.fontSize,
      fontWeight: computed.fontWeight,
      margin: computed.margin,
      color: computed.color
    }
  })

test.describe('Mobile screens keep their own styles', () => {
  test('fields are 16px, so iOS does not zoom in on focus', async ({ authenticatedPageWithData: page }) => {
    await page.goto(`${WORKSPACE}/broadcasts`)
    expect((await style(page.getByRole('searchbox'))).fontSize).toBe('16px')
    await page.getByRole('button', { name: 'Account menu' }).click()
    expect((await style(page.getByRole('dialog').locator('select'))).fontSize).toBe('16px')
  })

  test('page titles have no margin and their own weight', async ({ authenticatedPageWithData: page }) => {
    await page.goto(`${WORKSPACE}/broadcasts`)
    const title = await style(page.getByRole('heading', { level: 1, name: 'Broadcasts' }))
    expect(title.margin).toBe('0px')
    expect(title.fontWeight).toBe('600')
  })

  test('buttons take the colour and size of their classes', async ({ authenticatedPageWithData: page }) => {
    await page.goto(`${WORKSPACE}/templates`)
    expect((await style(page.getByRole('button', { name: 'Open the full console' }))).color).toBe('rgb(255, 255, 255)')
    // text-2xs, the bar's label size, not the 13px the reset hands down.
    expect((await style(page.getByRole('button', { name: 'More' }))).fontSize).not.toBe('13px')
    await page.getByRole('button', { name: 'Account menu' }).click()
    // text-danger-fg
    expect((await style(page.getByRole('button', { name: 'Sign out' }))).color).toBe('rgb(185, 28, 28)')
  })
})
