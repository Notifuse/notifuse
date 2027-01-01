import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App, ConfigProvider } from 'antd'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { LicenseContext, type LicenseContextValue } from '../../../contexts/licenseState'
import { ApiError } from '../../../services/api/errors'
import { sendingStatusApi, type SendingStatus } from '../../../services/api/sending_status'
import type { Workspace } from '../../../services/api/types'
import { workspaceService } from '../../../services/api/workspace'
import type { EmailRole } from '../../../lib/emailRoles'
import { FallbackPanel } from './FallbackPanel'

vi.mock('../../../services/api/sending_status', () => ({ sendingStatusApi: { get: vi.fn() } }))
vi.mock('../../../services/api/workspace', () => ({ workspaceService: { updateIntegration: vi.fn() } }))

i18n.loadAndActivate({ locale: 'en', messages: {} })

const integration = (id: string, name: string, kind: string, senders: string[], sending?: object) => ({
  id,
  name,
  type: 'email',
  email_provider: { kind, senders: senders.map((email) => ({ id: email, email, name: 'Acme', is_default: true })) },
  sending,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z'
})

const workspaceOf = (settings: Partial<Workspace['settings']> = {}) =>
  ({
    id: 'ws1',
    settings: {
      timezone: 'UTC',
      marketing_email_provider_id: 'ses',
      marketing_fallback_ids: ['pm'],
      transactional_email_provider_id: 'pm',
      ...settings
    },
    integrations: [
      integration('ses', 'Amazon SES', 'ses', ['news@acme.io'], { disabled: false, cap_24h: 1000, cap_month: 0 }),
      integration('pm', 'Postmark', 'postmark', ['News@acme.io']),
      integration('sg', 'SendGrid', 'sendgrid', ['news@acme.io']),
      integration('smtp', 'Office relay', 'smtp', ['office@acme.io']),
      integration('mj', 'Mailjet', 'mailjet', ['news@acme.io'])
    ]
  }) as unknown as Workspace

const sending = (integrations: SendingStatus['integrations']) =>
  vi.mocked(sendingStatusApi.get).mockResolvedValue({ integrations, chains: {} })

const unlicensed = {
  entitlements: { tier: 'community', features: [] },
  loading: false,
  canManage: false,
  refresh: vi.fn()
} as unknown as LicenseContextValue

interface Options {
  workspace?: Workspace
  role?: EmailRole
  isOwner?: boolean
  licence?: LicenseContextValue
}

const onClose = vi.fn()
const onSaveSettings = vi.fn()
const onSaved = vi.fn()

const renderPanel = async ({ workspace = workspaceOf(), role = 'marketing', isOwner = true, licence }: Options = {}) => {
  const panelOf = (read: Workspace) => (
    <FallbackPanel
      workspace={read}
      role={role}
      isOwner={isOwner}
      onClose={onClose}
      onSaveSettings={onSaveSettings}
      onSaved={onSaved}
    />
  )
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const page = (read: Workspace) => (
    <QueryClientProvider client={client}>
      <I18nProvider i18n={i18n}>
        <ConfigProvider>
          <App>
            {licence ? <LicenseContext.Provider value={licence}>{panelOf(read)}</LicenseContext.Provider> : panelOf(read)}
          </App>
        </ConfigProvider>
      </I18nProvider>
    </QueryClientProvider>
  )
  const { rerender } = render(page(workspace))
  await waitFor(() => expect(sendingStatusApi.get).toHaveBeenCalled())
  /** The workspace as read again. */
  return { reads: (read: Workspace) => rerender(page(read)) }
}

const cards = () => [...document.querySelectorAll<HTMLElement>('[data-chain-provider]')]
const order = () => cards().map((card) => card.dataset.chainProvider)
const card = (id: string) => cards().find((element) => element.dataset.chainProvider === id)!
const cap = (id: string, label: string) => within(card(id)).getByLabelText(label)
const save = () => fireEvent.click(screen.getByRole('button', { name: 'Save' }))

const addBackup = async (name: string) => {
  fireEvent.click(screen.getByRole('button', { name: 'Add a backup' }))
  fireEvent.click(await screen.findByRole('menuitem', { name: new RegExp(name) }))
}

describe('FallbackPanel', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    sending({ ses: { sent_24h: 400, sent_month: 9000 }, pm: { sent_24h: 0, sent_month: 12 } })
    onSaveSettings.mockResolvedValue(undefined)
    onSaved.mockResolvedValue(undefined)
    vi.mocked(workspaceService.updateIntegration).mockResolvedValue({} as never)
  })

  it('lists the providers in order, with what each sent against its caps', async () => {
    await renderPanel()
    expect(await within(card('ses')).findByText('400 of 1,000')).toBeInTheDocument()
    expect(order()).toEqual(['ses', 'pm'])
    expect(within(card('ses')).getByText('9,000 sent')).toBeInTheDocument()
    expect(within(card('ses')).getByText('Sending')).toBeInTheDocument()
    expect(within(card('pm')).getByText('Standby')).toBeInTheDocument()
  })

  it('shows the backup sending while the main provider is at its cap', async () => {
    sending({ ses: { stopped: 'cap_24h', sent_24h: 1000, sent_month: 9000 }, pm: { sent_24h: 5, sent_month: 12 } })
    await renderPanel()
    expect(await within(card('ses')).findByText('Cap reached')).toBeInTheDocument()
    expect(within(card('pm')).getByText('Sending')).toBeInTheDocument()
  })

  it('adds a backup, never one Notifuse no longer sends through, and saves the order', async () => {
    await renderPanel()
    fireEvent.click(screen.getByRole('button', { name: 'Add a backup' }))
    expect(await screen.findByRole('menuitem', { name: /SendGrid/ })).toBeInTheDocument()
    expect(screen.queryByRole('menuitem', { name: /Mailjet/ })).toBeNull()
    fireEvent.click(screen.getByRole('menuitem', { name: /SendGrid/ }))
    save()
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(onSaveSettings).toHaveBeenCalledWith({
      marketing_email_provider_id: 'ses',
      marketing_fallback_ids: ['pm', 'sg']
    })
    expect(workspaceService.updateIntegration).not.toHaveBeenCalled()
    expect(onSaved).toHaveBeenCalled()
  })

  it('saves a cap on its provider and leaves the order alone', async () => {
    await renderPanel()
    fireEvent.change(cap('pm', 'Cap per month'), { target: { value: '5000' } })
    save()
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(workspaceService.updateIntegration).toHaveBeenCalledTimes(1)
    // The cap left alone is not sent: another tab may have changed it.
    expect(workspaceService.updateIntegration).toHaveBeenCalledWith(
      expect.objectContaining({ workspace_id: 'ws1', integration_id: 'pm', sending: { cap_month: 5000 } })
    )
    expect(onSaveSettings).not.toHaveBeenCalled()
  })

  it('leaves a provider without a cap when its empty field is only visited', async () => {
    await renderPanel()
    const field = cap('pm', 'Cap per 24 hours')
    fireEvent.focus(field)
    fireEvent.blur(field)
    expect(field).toHaveValue('')
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
  })

  it.each(['', '0'])('removes a cap once "%s" is typed in its field, rather than bring it down to 1', async (typed) => {
    await renderPanel()
    const field = cap('ses', 'Cap per 24 hours')
    fireEvent.focus(field)
    fireEvent.change(field, { target: { value: typed } })
    fireEvent.blur(field)
    save()
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(workspaceService.updateIntegration).toHaveBeenCalledWith(
      expect.objectContaining({ integration_id: 'ses', sending: { cap_24h: 0 } })
    )
  })

  it('says what is saved when the order is refused after the caps, and saves only the rest next', async () => {
    const logged = vi.spyOn(console, 'error').mockImplementation(() => {})
    onSaveSettings.mockRejectedValueOnce(new ApiError('This provider lacks a sender', 400))
    const { reads } = await renderPanel()
    await addBackup('SendGrid')
    fireEvent.change(cap('sg', 'Cap per 24 hours'), { target: { value: '200' } })
    save()
    expect(await screen.findByText('This provider lacks a sender')).toBeInTheDocument()
    expect(vi.mocked(workspaceService.updateIntegration).mock.invocationCallOrder[0]).toBeLessThan(
      onSaveSettings.mock.invocationCallOrder[0]
    )
    expect(screen.getByText('Some caps are saved and already apply. Your other changes are not.')).toBeInTheDocument()
    expect(onClose).not.toHaveBeenCalled()
    await waitFor(() => expect(onSaved).toHaveBeenCalled())

    const saved = workspaceOf()
    saved.integrations = saved.integrations!.map((one) =>
      one.id === 'sg' ? { ...one, sending: { disabled: false, cap_24h: 200, cap_month: 0 } } : one
    ) as Workspace['integrations']
    reads(saved)
    expect(order()).toEqual(['ses', 'pm', 'sg'])
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(await screen.findByText('The saved caps stay. Your other changes will be lost.')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Keep editing' }))
    save()
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(onSaveSettings).toHaveBeenLastCalledWith({ marketing_email_provider_id: 'ses', marketing_fallback_ids: ['pm', 'sg'] })
    expect(workspaceService.updateIntegration).toHaveBeenCalledTimes(1)
    logged.mockRestore()
  })

  it('puts back a cap it just removed, even when the workspace could not be read again', async () => {
    const logged = vi.spyOn(console, 'error').mockImplementation(() => {})
    onSaveSettings.mockRejectedValue(new ApiError('This provider lacks a sender', 400))
    onSaved.mockRejectedValue(new Error('offline'))
    await renderPanel()
    await addBackup('SendGrid')
    fireEvent.change(cap('ses', 'Cap per 24 hours'), { target: { value: '' } })
    save()
    await screen.findByText('Some caps are saved and already apply. Your other changes are not.')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Save' })).not.toHaveClass('ant-btn-loading'))
    fireEvent.change(cap('ses', 'Cap per 24 hours'), { target: { value: '1000' } })
    save()
    await waitFor(() => expect(workspaceService.updateIntegration).toHaveBeenCalledTimes(2))
    const sent = vi.mocked(workspaceService.updateIntegration).mock.calls.map(([request]) => request.sending)
    expect(sent).toEqual([{ cap_24h: 0 }, { cap_24h: 1000 }])
    logged.mockRestore()
  })

  it('refuses a backup without the senders of the main provider, naming them', async () => {
    await renderPanel()
    await addBackup('Office relay')
    expect(
      within(card('smtp')).getByText('Add these senders of Amazon SES to it first: news@acme.io')
    ).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
  })

  it('removes a backup, never the main provider', async () => {
    await renderPanel()
    expect(screen.getByRole('button', { name: 'Remove Amazon SES' })).toBeDisabled()
    fireEvent.click(screen.getByRole('button', { name: 'Remove Postmark' }))
    expect(order()).toEqual(['ses'])
    save()
    await waitFor(() =>
      expect(onSaveSettings).toHaveBeenCalledWith({ marketing_email_provider_id: 'ses', marketing_fallback_ids: [] })
    )
  })

  it('warns that a cap set for marketing also holds the transactional emails of that provider', async () => {
    await renderPanel()
    expect(screen.queryByRole('alert')).toBeNull()
    fireEvent.change(cap('pm', 'Cap per 24 hours'), { target: { value: '100' } })
    expect(
      screen.getByText(
        'Postmark also sends transactional emails, which count toward its cap. Once it is reached, they leave through their next provider, or wait if they have none.'
      )
    ).toBeInTheDocument()
  })

  it('warns of it in the transactional panel too', async () => {
    await renderPanel({ workspace: workspaceOf({ transactional_email_provider_id: 'ses' }), role: 'transactional' })
    expect(
      screen.getByText(
        'Amazon SES also sends marketing emails, which count toward its cap. Once it is reached, transactional emails leave through their next provider, or wait if they have none.'
      )
    ).toBeInTheDocument()
  })

  it("keeps the panel open on a refusal, with the server's own words", async () => {
    onSaveSettings.mockRejectedValue(new ApiError('This provider lacks a sender', 400))
    const logged = vi.spyOn(console, 'error').mockImplementation(() => {})
    await renderPanel()
    await addBackup('SendGrid')
    save()
    expect(await screen.findByText('This provider lacks a sender')).toBeInTheDocument()
    expect(onClose).not.toHaveBeenCalled()
    logged.mockRestore()
  })

  it('asks before it drops a change, and closes at once without one', async () => {
    await renderPanel()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(onClose).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: 'Remove Postmark' }))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(await screen.findByRole('dialog', { name: 'Close without saving?' })).toBeInTheDocument()
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('lets a member read it and change nothing', async () => {
    await renderPanel({ isOwner: false })
    expect(screen.queryByRole('button', { name: 'Add a backup' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Remove Postmark' })).toBeDisabled()
    expect(cap('ses', 'Cap per 24 hours')).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
  })

  it('without the licence, adds no backup and no cap, and still removes the ones saved', async () => {
    await renderPanel({ licence: unlicensed })
    expect(screen.getByText(/^Fallback providers and sending caps need a/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Add a backup' })).toBeDisabled()
    expect(cap('pm', 'Cap per month')).toBeDisabled()
    expect(cap('ses', 'Cap per 24 hours')).toBeEnabled()
    fireEvent.click(screen.getByRole('button', { name: 'Remove Postmark' }))
    save()
    await waitFor(() => expect(onSaveSettings).toHaveBeenCalled())
  })
})
