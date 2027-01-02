import type { Page } from '@playwright/test'
import { mockUserMeResponse, mockWorkspace } from './mock-data'

const NAMES = [
  'Zephyr Kites', 'Nordwind Coffee', 'Café Lumen', 'Lumen Optics', 'Alder & Finch', 'blue harbor', 'Éclair House', 'Juniper Lane', 'Maple Row', 'Shop 10', 'Shop 2',
  'A workspace whose name is far too long to fit in the width of the panel, of the menu or of a phone'
]

/** `count` workspaces in no useful order, the mocked one among them, with an ID each: `ws-0`, `ws-1`… */
export const manyWorkspaces = (count: number) => [
  ...Array.from({ length: count - 1 }, (_, index) => ({
    ...mockWorkspace,
    id: `ws-${index}`,
    name: NAMES[index] ?? `Brand ${String.fromCharCode(65 + (index % 26))}${index}`
  })),
  mockWorkspace
]

/** Registered after the fixture's routes, so this answer comes first. */
export async function mockWorkspaceList(page: Page, count: number) {
  const body = JSON.stringify({ ...mockUserMeResponse, workspaces: manyWorkspaces(count) })
  await page.route('**/api/user.me*', (route) => route.fulfill({ contentType: 'application/json', body }))
}
