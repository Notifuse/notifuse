import { test, expect } from '../fixtures/auth'
import { waitForLoading } from '../fixtures/test-utils'
import { emptyBroadcastQueue, emptyBroadcastStats, mockBroadcasts, mockContacts, mockUserMeResponse, mockWorkspace } from '../fixtures/mock-data'
import type { Locator, Page } from '@playwright/test'

const WORKSPACE = '/console/workspace/test-workspace'

const drawer = (page: Page): Locator => page.locator('.ant-drawer-open [role="dialog"]').last()

/** Answers one endpoint with its own data, over the answers of the fixture. */
const answer = (page: Page, endpoint: string, body: unknown) =>
  page.route(`**/api/${endpoint}*`, (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(body) })
  )

/** Answers the calls that change something, and keeps what each one sent. */
const record = async (page: Page, endpoint: string, body: unknown): Promise<unknown[]> => {
  const sent: unknown[] = []
  await page.route(`**/api/${endpoint}*`, (route) => {
    sent.push(route.request().postDataJSON())
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(body) })
  })
  return sent
}

/** Opens the sent broadcast of the mock data with these fields and numbers over its own. */
const openBroadcast = async (page: Page, broadcast: object, stats: object, queue: object = {}) => {
  const shown = { ...mockBroadcasts[1], ...broadcast }
  await answer(page, 'broadcasts.list', { broadcasts: [shown], total_count: 1 })
  await answer(page, 'broadcasts.get', { broadcast: shown })
  await answer(page, 'messages.broadcastStats', {
    broadcast_id: shown.id,
    stats: { ...emptyBroadcastStats, ...stats },
    queue: { ...emptyBroadcastQueue, ...queue }
  })
  await page.goto(`${WORKSPACE}/broadcasts?broadcast=${shown.id}`)
  await waitForLoading(page)
  const detail = drawer(page)
  await expect(detail.getByRole('heading', { name: 'Product Launch' })).toBeVisible()
  return detail
}

const provider = (id: string, name: string, kind: string) => ({
  id,
  name,
  type: 'email',
  email_provider: {
    kind,
    [kind]: {},
    rate_limit_per_minute: 25,
    senders: [{ id: `${id}-1`, email: 'news@example.com', name: 'News', is_default: true }]
  },
  created_at: '2024-01-01T00:00:00Z',
  updated_at: '2024-01-01T00:00:00Z'
})

const withProviders = async (page: Page) => {
  const workspace = {
    ...mockWorkspace,
    settings: { ...mockWorkspace.settings, marketing_email_provider_id: 'pm', transactional_email_provider_id: 'pm' },
    integrations: [provider('pm', 'Postmark', 'postmark'), provider('sg', 'SendGrid', 'sendgrid')]
  }
  await answer(page, 'user.me', { ...mockUserMeResponse, workspaces: [workspace] })
  await answer(page, 'workspaces.get', { workspace })
}

test.describe('Sending', () => {
  // Requirements: SEND-150.
  test('shows that a broadcast failed, and why', async ({ authenticatedPageWithData }) => {
    const detail = await openBroadcast(
      authenticatedPageWithData,
      { status: 'failed', failure_reason: 'segment_deleted', failed_at: '2024-01-15T10:20:00Z', completed_at: undefined },
      { total_sent: 100 }
    )
    await expect(detail.getByText('Failed', { exact: true }).first()).toBeVisible()
    await expect(detail.getByRole('alert').getByText('One of its segments was deleted.')).toBeVisible()
  })

  // Requirements: SEND-144.
  test('offers to retry the failed recipients only when the server kept them', async ({ authenticatedPageWithData }) => {
    const page = authenticatedPageWithData
    const numbers = { total_sent: 480, total_failed: 20 }

    const kept = await openBroadcast(page, {}, numbers, { failed_terminal: 20 })
    await expect(kept.getByRole('button', { name: 'Retry failed' })).toBeVisible()

    // One sent before the upgrade: its failures are counted, and none can go again.
    const old = await openBroadcast(page, {}, numbers, { failed_terminal: 0 })
    await expect(old.getByText('480', { exact: true }).first()).toBeVisible()
    await expect(old.getByRole('button', { name: 'Retry failed' })).toHaveCount(0)
  })

  test('shows how far a broadcast is, and that no provider can send it', async ({ authenticatedPageWithData }) => {
    const page = authenticatedPageWithData
    await answer(page, 'workspaces.sendingStatus', {
      integrations: {},
      chains: { marketing: { down: true, down_since: '2024-01-15T10:05:00Z' } }
    })
    const detail = await openBroadcast(
      page,
      { status: 'sending', completed_at: undefined },
      { total_sent: 300, total_failed: 10 },
      { pending: 190 }
    )
    await expect(detail.getByText('No email provider can send right now. The remaining emails leave as soon as one can.')).toBeVisible()
    await expect(detail.getByText('310 of 500 processed')).toBeVisible()
  })

  test('sends a failed email again from its details', async ({ authenticatedPageWithData }) => {
    const page = authenticatedPageWithData
    const failedAt = new Date(Date.now() - 3600_000).toISOString()
    await answer(page, 'messages.list', {
      messages: [
        {
          id: 'm-1',
          contact_email: 'john@example.com',
          template_id: 'tpl-1',
          template_version: 1,
          channel: 'email',
          status: 'failed',
          cause: 'provider_refused',
          status_info: '550 no such user',
          message_data: { data: {} },
          failed_at: failedAt,
          created_at: failedAt,
          updated_at: failedAt
        }
      ],
      has_more: false
    })
    const sent = await record(page, 'messages.relaunch', { message_id: 'm-1', status: 'pending' })

    await page.goto(`${WORKSPACE}/logs?message=m-1`)
    await waitForLoading(page)
    const detail = drawer(page)
    await expect(detail.getByRole('alert')).toContainText('550 no such user')
    await detail.getByRole('button', { name: 'Send again' }).click()
    await expect(page.getByText('The email leaves again')).toBeVisible()
    expect(sent).toEqual([{ workspace_id: 'test-workspace', id: 'm-1' }])
  })

  test('unblocks an address from the contact, after a confirmation', async ({ authenticatedPageWithData }) => {
    const page = authenticatedPageWithData
    await answer(page, 'suppressions.get', {
      suppressions: [{ cause: 'hard_bounce', active: true, suppressed_at: '2024-01-15T10:00:00Z' }]
    })
    const sent = await record(page, 'suppressions.lift', { lifted: true })

    await page.goto(`${WORKSPACE}/contacts?contact=${mockContacts[0].id}`)
    await waitForLoading(page)
    await expect(page.getByText('No email goes to this address: it bounced on Jan 15, 2024')).toBeVisible()
    await page.getByRole('button', { name: 'Unblock' }).click()
    await page.getByRole('dialog', { name: 'Unblock john@example.com?' }).getByRole('button', { name: 'Unblock' }).click()
    await expect(page.getByText('Block removed')).toBeVisible()
    expect(sent).toEqual([{ workspace_id: 'test-workspace', email: 'john@example.com', cause: 'hard_bounce' }])
  })

  test('adds a backup provider and a cap', async ({ authenticatedPageWithData }) => {
    const page = authenticatedPageWithData
    await withProviders(page)
    const settings = await record(page, 'workspaces.update', { workspace: mockWorkspace })
    const integrations = await record(page, 'workspaces.updateIntegration', {})

    await page.goto(`${WORKSPACE}/settings/email-sending`)
    await waitForLoading(page)
    await page.getByRole('button', { name: 'Add a fallback' }).first().click()
    const panel = drawer(page)
    await panel.getByLabel('Cap per 24 hours').fill('200')
    await panel.getByRole('button', { name: 'Add a backup' }).click()
    await page.getByRole('menuitem', { name: 'SendGrid' }).click()
    await panel.getByRole('button', { name: 'Save' }).click()
    await expect(page.getByText('Fallback saved')).toBeVisible()

    expect(settings).toEqual([
      expect.objectContaining({
        settings: expect.objectContaining({ marketing_email_provider_id: 'pm', marketing_fallback_ids: ['sg'] })
      })
    ])
    expect(integrations).toEqual([
      expect.objectContaining({ integration_id: 'pm', sending: { cap_24h: 200 } })
    ])
  })
})
