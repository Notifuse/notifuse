import { test, expect } from '../fixtures/auth'
import { mockWorkspaceList } from '../fixtures/workspaces'

test.describe('Workspace sheet', () => {
  // Requirements: PICKER-002, PICKER-004, PICKER-005, PICKER-007, PICKER-010, PICKER-012.
  test('searches a long list without opening the keyboard first', async ({ authenticatedPageWithData: page }) => {
    await mockWorkspaceList(page, 50)
    await page.goto('/console/workspace/ws-1/')
    await expect(page.getByRole('button', { name: 'Switch workspace' })).toBeVisible()
    await page.goto('/console/workspace/test-workspace/')
    await page.getByRole('button', { name: 'Switch workspace' }).click()
    const sheet = page.getByRole('dialog', { name: 'Workspaces' })
    const field = sheet.getByRole('searchbox', { name: 'Search by name or ID' })
    await expect(field).toBeVisible()
    await expect(field).not.toBeFocused()
    // iOS zooms into a field written smaller
    expect(await field.evaluate((element) => parseFloat(getComputedStyle(element).fontSize))).toBeGreaterThanOrEqual(16)
    await expect(sheet.getByRole('button', { name: 'Nordwind Coffee' })).toHaveCount(2)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)

    await sheet.getByRole('button', { name: 'Zephyr Kites' }).scrollIntoViewIfNeeded()
    await expect(field).toBeInViewport({ ratio: 1 })
    // From the bottom of the list, the results start at the top
    await field.fill('brand')
    await expect(sheet.getByRole('status')).toBeInViewport({ ratio: 1 })
    await expect(sheet.getByRole('button', { name: 'Brand A26' })).toBeInViewport({ ratio: 1 })
    await field.fill('zzz')
    await expect(sheet.getByText('No workspace matches “zzz”')).toBeVisible()
    await field.fill('cafe')
    await expect(sheet.getByRole('status')).toHaveText('1 result')
    await sheet.getByRole('button', { name: 'Café Lumen' }).click()
    await expect(page).toHaveURL(/\/console\/workspace\/ws-2/)
    await expect(sheet).toBeHidden()
  })

  // Requirements: PICKER-001, PICKER-003.
  test('shows a short list by name, without a field', async ({ authenticatedPageWithData: page }) => {
    await mockWorkspaceList(page, 4)
    await page.goto('/console/workspace/test-workspace/')
    await page.getByRole('button', { name: 'Switch workspace' }).click()
    const sheet = page.getByRole('dialog', { name: 'Workspaces' })
    await expect(sheet.getByRole('button').locator('.text-subtitle')).toHaveText(['Café Lumen', 'Nordwind Coffee', 'Test Workspace', 'Zephyr Kites'])
    await expect(sheet.getByRole('searchbox')).toHaveCount(0)
  })
})
