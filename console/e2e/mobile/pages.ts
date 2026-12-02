import type { Page } from '@playwright/test'
import { mockUserMeResponse } from '../fixtures/mock-data'

export const WORKSPACE = '/console/workspace/test-workspace'

/** Every page a phone reads, with the heading it opens on: [name, url, heading]. */
export const MOBILE_PAGES = [
  ['the dashboard', `${WORKSPACE}/`, 'Dashboard'],
  ['the broadcasts', `${WORKSPACE}/broadcasts`, 'Broadcasts'],
  ['a broadcast', `${WORKSPACE}/broadcasts?broadcast=bc-2`, 'Product Launch'],
  ['the contacts', `${WORKSPACE}/contacts`, 'Contacts'],
  ['a contact', `${WORKSPACE}/contacts?contact=john%40example.com`, 'John Doe'],
  ['the logs', `${WORKSPACE}/logs`, 'Logs'],
  ['the transactional notifications', `${WORKSPACE}/transactional-notifications`, 'Transactional'],
  ['a transactional notification', `${WORKSPACE}/transactional-notifications?notification=transactional-1`, 'Password Reset'],
  ['the automations', `${WORKSPACE}/automations`, 'Automations'],
  ['an automation', `${WORKSPACE}/automations?automation=auto-welcome`, 'Welcome series'],
  ['web analytics', `${WORKSPACE}/web-analytics/dashboard`, 'Web Analytics'],
  ['the live visitors', `${WORKSPACE}/web-analytics/live`, 'Live']
] as const

/**
 * The mocked workspace has no web analytics settings, so its pages show the install notice. Registered
 * after the fixture's routes, this answer comes first and turns the feature on.
 */
export async function enableWebAnalytics(page: Page) {
  const body = {
    ...mockUserMeResponse,
    workspaces: mockUserMeResponse.workspaces.map((workspace) => ({
      ...workspace,
      settings: { ...workspace.settings, web_analytics: { enabled: true } }
    }))
  }
  await page.route('**/api/user.me*', (route) =>
    route.fulfill({ contentType: 'application/json', body: JSON.stringify(body) })
  )
}
