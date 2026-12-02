import { test, expect } from '../fixtures/auth'
import type { Page } from '@playwright/test'
import { MOBILE_ENDPOINTS, SHELL_ENDPOINTS } from '../../src/mobile/endpoints'

const WORKSPACE = '/console/workspace/test-workspace'

const PAGES = [
  ['the dashboard', `${WORKSPACE}/`, 'Dashboard'],
  ['the broadcasts', `${WORKSPACE}/broadcasts`, 'Broadcasts'],
  ['a broadcast', `${WORKSPACE}/broadcasts?broadcast=bc-2`, 'Product Launch']
] as const

// The names the desktop gives its write actions.
const WRITE_ACTION = /^(New|Create|Edit|Delete|Send|Schedule|Pause|Resume|Cancel|Import|Upload|Save)\b/i

function apiPaths(page: Page): string[] {
  const paths: string[] = []
  page.on('request', (request) => {
    const url = new URL(request.url())
    if (url.pathname.startsWith('/api/')) paths.push(url.pathname)
  })
  return paths
}

test.describe('Mobile pages are read only', () => {
  for (const [name, url, heading] of PAGES) {
    test(`${name} calls only the listed reads and offers no write`, async ({ authenticatedPageWithData: page }) => {
      const paths = apiPaths(page)
      await page.goto(url)
      await expect(page.getByRole('heading', { level: 1, name: heading })).toBeVisible()
      await page.waitForLoadState('networkidle')

      const allowed = new Set<string>([...MOBILE_ENDPOINTS, ...SHELL_ENDPOINTS.reads])
      expect(paths.length).toBeGreaterThan(0)
      expect([...new Set(paths)].filter((path) => !allowed.has(path))).toEqual([])
      // The shell's two writes happen only behind their own controls.
      expect(paths.filter((path) => (SHELL_ENDPOINTS.writes as readonly string[]).includes(path))).toEqual([])

      const names = await page.getByRole('button').evaluateAll((buttons) =>
        buttons.map((button) => button.getAttribute('aria-label') || button.textContent?.trim() || '')
      )
      expect(names.filter((label) => WRITE_ACTION.test(label))).toEqual([])
    })
  }
})
