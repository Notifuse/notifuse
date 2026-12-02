import { test, expect } from './fixtures/auth'
import type { Page } from '@playwright/test'

const WORKSPACE = '/console/workspace/test-workspace'

// The console registers only the ECharts parts it draws (src/lib/echarts.ts). A chart that needs
// one that is missing logs an [ECharts] message, or falls back to another renderer: each chart on
// these pages must draw in SVG, with no such message.
const PAGES = [
  // The mocks hold no message, so the dashboard shows its empty state: one message sent three days
  // ago makes it draw its chart.
  ['the dashboard', `${WORKSPACE}/`],
  ['a broadcast', `${WORKSPACE}/broadcasts?broadcast=bc-2`],
  ['a transactional notification', `${WORKSPACE}/transactional-notifications?notification=transactional-1`]
] as const

function echartsMessages(page: Page): string[] {
  const messages: string[] = []
  page.on('console', (message) => {
    if (message.text().includes('[ECharts]')) messages.push(message.text())
  })
  return messages
}

async function withOneSentMessage(page: Page) {
  const sentAt = new Date(Date.now() - 3 * 24 * 3600 * 1000).toISOString()
  // Registered after the fixture's routes, so it answers first.
  await page.route('**/api/messages.list*', (route) =>
    route.fulfill({
      contentType: 'application/json',
      body: JSON.stringify({
        messages: [{ id: 'm-1', created_at: sentAt }],
        has_more: false
      })
    })
  )
}

test.describe('Charts', () => {
  for (const [name, url] of PAGES) {
    test(`draws the charts of ${name} in SVG`, async ({ authenticatedPageWithData: page }) => {
      // Longer than the 30 s the first chart may take to appear below.
      test.setTimeout(60_000)
      const messages = echartsMessages(page)
      if (name === 'the dashboard') await withOneSentMessage(page)
      await page.goto(url)

      const charts = page.locator('.echarts-for-react')
      // The first visit of a page compiles it on the dev server.
      await expect(charts.first()).toBeVisible({ timeout: 30_000 })
      await expect(charts.first().locator('svg').first()).toBeAttached()
      for (const chart of await charts.all()) {
        await expect(chart.locator('canvas')).toHaveCount(0)
      }
      expect(messages).toEqual([])
    })
  }
})
