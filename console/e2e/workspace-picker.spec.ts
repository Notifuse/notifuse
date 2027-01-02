import type { Page } from '@playwright/test'
import { test, expect } from './fixtures/auth'
import { manyWorkspaces, mockWorkspaceList } from './fixtures/workspaces'

const MANY = 50
const field = (page: Page) => page.getByRole('combobox', { name: 'Search workspaces' })
const marked = (page: Page) => page.getByRole('option', { selected: true })
const switcher = (page: Page) => page.locator('aside').getByRole('button', { name: /Test Workspace|Lumen Optics/ }).first()

test.describe('Workspace list of the home page', () => {
  // Requirements: PICKER-001, PICKER-003, PICKER-008.
  test('shows a short list by name, without a field', async ({ authenticatedPage: page }) => {
    await mockWorkspaceList(page, 7)
    await page.goto('/console/')
    const links = page.locator('a[href*="/console/workspace/"]').filter({ has: page.locator('[data-workspace-id]') })
    await expect(links.locator('.font-medium')).toHaveText([
      'Alder & Finch', 'blue harbor', 'Café Lumen', 'Lumen Optics', 'Nordwind Coffee', 'Test Workspace', 'Zephyr Kites'
    ])
    await expect(page.getByText('test-workspace')).toBeVisible()
    await expect(field(page)).toHaveCount(0)
    await expect(page.getByText('Recent', { exact: true })).toHaveCount(0)
    await links.last().click()
    await expect(page).toHaveURL(/\/console\/workspace\/ws-0/)
  })

  // Requirements: PICKER-002, PICKER-005, PICKER-006.
  test('puts the workspaces opened last first, and Enter goes back to the latest', async ({ authenticatedPage: page }) => {
    await mockWorkspaceList(page, MANY)
    // Opened by a link, and not from the list
    for (const id of ['ws-0', 'ws-1', 'ws-2', 'ws-3']) {
      await page.goto(`/console/workspace/${id}/contacts`)
      await expect(page.locator('aside')).toBeVisible()
    }
    await page.goto('/console/workspace/not-mine/contacts')
    await page.goto('/console/')
    const recent = page.getByRole('group', { name: 'Recent' }).getByRole('option')
    await expect(recent.locator('.font-medium')).toHaveText(['Lumen Optics', 'Café Lumen', 'Nordwind Coffee'])
    await expect(page.getByRole('group', { name: 'All workspaces' }).getByRole('option')).toHaveCount(MANY)
    await expect(page.getByText(String(MANY), { exact: true })).toBeVisible()
    await expect(field(page)).toBeFocused()
    await page.keyboard.press('Enter')
    await expect(page).toHaveURL(/\/console\/workspace\/ws-3/)
  })

  // Requirements: PICKER-004, PICKER-006.
  test('finds a workspace by name or ID from the keyboard', async ({ authenticatedPage: page }) => {
    await mockWorkspaceList(page, MANY)
    await page.goto('/console/')
    await expect(field(page)).toBeFocused()
    await page.keyboard.type('CAFE')
    await expect(page.getByRole('option')).toHaveCount(1)
    await expect(marked(page).locator('mark')).toHaveText('Café')
    await page.keyboard.press('Escape')
    await expect(page.getByRole('option')).toHaveCount(MANY)
    await page.keyboard.type('lumen')
    await expect(page.getByRole('option').locator('.font-medium')).toHaveText(['Lumen Optics', 'Café Lumen'])
    await page.keyboard.press('ArrowDown')
    await expect(marked(page)).toHaveAccessibleName('Café Lumen')
    await field(page).fill('ws-10')
    await expect(page.getByRole('option').locator('mark')).toHaveText('ws-10')
    await page.keyboard.press('Enter')
    await expect(page).toHaveURL(/\/console\/workspace\/ws-10/)
  })

  // Requirements: PICKER-007.
  test('says when nothing matches', async ({ authenticatedPage: page }) => {
    await mockWorkspaceList(page, MANY)
    await page.goto('/console/')
    await field(page).fill('nordstar')
    await expect(page.getByText('No workspace matches “nordstar”')).toBeVisible()
    await page.keyboard.press('Enter')
    await expect(page).toHaveURL(/\/console\/?$/)
    await page.getByRole('button', { name: 'Clear search' }).click()
    await expect(page.getByRole('option')).toHaveCount(MANY)
  })

  // Requirements: PICKER-012.
  test('keeps the field in view down the list, and a long name inside its row', async ({ authenticatedPage: page }) => {
    await mockWorkspaceList(page, MANY)
    await page.goto('/console/')
    await expect(field(page)).toBeFocused()
    const before = await field(page).boundingBox()
    for (let i = 0; i < MANY; i++) await page.keyboard.press('ArrowDown')
    await expect(marked(page)).toHaveAccessibleName('Zephyr Kites')
    await expect(marked(page)).toBeInViewport({ ratio: 1 })
    expect(await field(page).boundingBox()).toEqual(before)
    const name = manyWorkspaces(MANY)[11].name
    const row = page.getByRole('option', { name })
    await row.scrollIntoViewIfNeeded()
    expect((await row.boundingBox())!.height).toBe(44)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  })

  // Requirements: PICKER-011.
  test('lists the workspaces when the browser gives no storage for the recent ones', async ({ authenticatedPage: page }) => {
    await page.addInitScript(() => {
      const { getItem, setItem } = Storage.prototype
      const deny = (key: string) => {
        if (key === 'notifuse.workspaces.recent') throw new Error('blocked')
      }
      Storage.prototype.getItem = function (key) {
        deny(key)
        return getItem.call(this, key)
      }
      Storage.prototype.setItem = function (key, value) {
        deny(key)
        setItem.call(this, key, value)
      }
    })
    await mockWorkspaceList(page, MANY)
    await page.goto('/console/workspace/ws-1/contacts')
    await expect(page.locator('aside')).toBeVisible()
    await page.goto('/console/')
    await expect(page.getByRole('option')).toHaveCount(MANY)
    await expect(page.getByRole('group', { name: 'Recent' })).toHaveCount(0)
  })
})

test.describe('Workspace menu of the sidebar', () => {
  const panel = (page: Page) => page.getByRole('dialog', { name: 'Select workspace' })

  // Requirements: PICKER-002, PICKER-004, PICKER-005, PICKER-006, PICKER-009.
  test('searches a long list and goes to the workspace found', async ({ authenticatedPage: page }) => {
    await mockWorkspaceList(page, MANY)
    await page.goto('/console/workspace/ws-1/contacts')
    await expect(page.locator('aside')).toBeVisible()
    await page.goto('/console/workspace/test-workspace/templates')
    await switcher(page).click()
    await expect(field(page)).toBeFocused()
    // The current workspace is left out: the first row is the one before it
    await expect(marked(page)).toContainText('Nordwind Coffee')
    await expect(panel(page).getByRole('button', { name: 'New workspace' })).toBeInViewport({ ratio: 1 })
    await page.keyboard.press('Tab')
    await expect(panel(page).getByRole('button', { name: 'New workspace' })).toBeFocused()
    await page.keyboard.press('Shift+Tab')
    await expect(field(page)).toBeFocused()
    await page.keyboard.press('Shift+Tab')
    await expect(panel(page)).toBeHidden()
    await expect(switcher(page)).toBeFocused()
    await page.keyboard.press('Enter')
    await expect(field(page)).toBeFocused()
    await page.keyboard.type('lumen o')
    await page.keyboard.press('Enter')
    await expect(page).toHaveURL(/\/console\/workspace\/ws-3/)
    await expect(panel(page)).toBeHidden()
    // The search starts empty at the next opening
    await switcher(page).click()
    await expect(field(page)).toHaveValue('')
    await page.keyboard.type('zzz')
    await page.keyboard.press('Escape')
    await expect(field(page)).toHaveValue('')
    await page.keyboard.press('Escape')
    await expect(panel(page)).toBeHidden()
  })

  // Requirements: PICKER-009.
  test('offers New workspace to the root user only', async ({ authenticatedPage: page }) => {
    await page.route('**/config.js*', (route) =>
      route.fulfill({
        contentType: 'application/javascript',
        body: 'window.API_URL="https://localapi.notifuse.com:4000";window.ROOT_EMAIL="other@example.com";window.IS_INSTALLED=true;'
      })
    )
    await mockWorkspaceList(page, MANY)
    await page.goto('/console/workspace/test-workspace/templates')
    await switcher(page).click()
    await expect(field(page)).toBeFocused()
    await expect(panel(page).getByRole('button', { name: 'New workspace' })).toHaveCount(0)
  })

  // Requirements: PICKER-013.
  test('lets the folded sidebar close after the menu', async ({ authenticatedPage: page }) => {
    await mockWorkspaceList(page, MANY)
    await page.goto('/console/workspace/test-workspace/contacts')
    const sidebar = page.locator('aside[data-sidebar]')
    await expect(sidebar).toHaveAttribute('data-pinned', 'false')
    await sidebar.hover()
    await expect(sidebar).toHaveAttribute('data-expanded', 'true')
    await switcher(page).click()
    await expect(field(page)).toBeFocused()
    await switcher(page).click()
    await expect(panel(page)).toBeHidden()
    await page.mouse.move(900, 500)
    await expect(sidebar).toHaveAttribute('data-expanded', 'false')
  })

  // Requirements: PICKER-001, PICKER-003.
  test('keeps the plain menu for a short list, by name', async ({ authenticatedPage: page }) => {
    await mockWorkspaceList(page, 4)
    await page.goto('/console/workspace/test-workspace/templates')
    await switcher(page).click()
    await expect(page.getByRole('menuitem').filter({ hasNotText: 'New workspace' }).locator('.truncate')).toHaveText([
      'Café Lumen', 'Nordwind Coffee', 'Test Workspace', 'Zephyr Kites'
    ])
    await expect(field(page)).toHaveCount(0)
  })
})
