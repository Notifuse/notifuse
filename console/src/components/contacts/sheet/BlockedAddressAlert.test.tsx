import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App, ConfigProvider } from 'antd'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { suppressionsApi, type Suppression } from '../../../services/api/suppressions'
import { BlockedAddressAlert } from './BlockedAddressAlert'

vi.mock('../../../services/api/suppressions', () => ({ suppressionsApi: { get: vi.fn(), lift: vi.fn() } }))

i18n.loadAndActivate({ locale: 'en', messages: {} })

const blockedBy = (...suppressions: Suppression[]) => vi.mocked(suppressionsApi.get).mockResolvedValue({ suppressions })
const hardBounce: Suppression = { cause: 'hard_bounce', active: true, suppressed_at: '2026-12-02T10:00:00Z' }
const complaint: Suppression = { cause: 'complaint', active: true, suppressed_at: '2026-12-05T10:00:00Z' }

const renderAlert = (canWrite = true) =>
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <I18nProvider i18n={i18n}>
        <ConfigProvider>
          <App>
            <BlockedAddressAlert workspaceId="ws1" email="ann@example.com" timezone="UTC" canWrite={canWrite} />
          </App>
        </ConfigProvider>
      </I18nProvider>
    </QueryClientProvider>
  )

describe('BlockedAddressAlert', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(suppressionsApi.lift).mockResolvedValue({ lifted: true })
  })

  it('says what is blocked, why and since when, the block that stops the most first', async () => {
    blockedBy(complaint, hardBounce)
    renderAlert()
    await screen.findByText('No email goes to this address: it bounced on Dec 2, 2026')
    expect(screen.getAllByRole('alert').map((alert) => alert.textContent)).toEqual([
      expect.stringContaining('No email goes to this address: it bounced on Dec 2, 2026'),
      expect.stringContaining('No marketing email goes to this address: an email was marked as spam on Dec 5, 2026')
    ])
  })

  it('unblocks the cause asked for, after a confirmation, then reads the address again', async () => {
    blockedBy(complaint)
    renderAlert()
    fireEvent.click(await screen.findByRole('button', { name: 'Unblock' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('Someone marked an email as spam at this address.')
    expect(suppressionsApi.lift).not.toHaveBeenCalled()
    blockedBy({ ...complaint, active: false })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Unblock' }))
    await waitFor(() => expect(suppressionsApi.lift).toHaveBeenCalledWith('ws1', 'ann@example.com', 'complaint'))
    expect(await screen.findByText('Block removed')).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByText(/^No marketing email goes/)).toBeNull())
  })

  it('shows nothing for an address no longer blocked', async () => {
    blockedBy({ ...hardBounce, active: false })
    renderAlert()
    await waitFor(() => expect(suppressionsApi.get).toHaveBeenCalled())
    await vi.mocked(suppressionsApi.get).mock.results[0].value
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('offers no button to a member who cannot change contacts', async () => {
    blockedBy(hardBounce)
    renderAlert(false)
    await screen.findByText(/it bounced on/)
    expect(screen.queryByRole('button', { name: 'Unblock' })).toBeNull()
  })

  it('says when it could not be read, rather than let the address pass for open', async () => {
    vi.mocked(suppressionsApi.get).mockRejectedValue(new Error('down'))
    renderAlert()
    expect(await screen.findByText("Couldn't check whether this address is blocked")).toBeInTheDocument()
  })
})
