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
import { RoleChain } from './RoleChain'

vi.mock('../../../services/api/sending_status', () => ({ sendingStatusApi: { get: vi.fn() } }))
vi.mock('../../../services/api/workspace', () => ({ workspaceService: { updateIntegration: vi.fn() } }))
// Outside a router. What the guard would answer is read from here.
const guard = vi.hoisted((): { asks: (to: object) => boolean } => ({ asks: () => false }))
vi.mock('@tanstack/react-router', () => ({
  useBlocker: ({ shouldBlockFn }: { shouldBlockFn: (to: object) => boolean }) => {
    guard.asks = shouldBlockFn
    return { status: 'idle', proceed: undefined, reset: undefined }
  }
}))
const leaving = () => guard.asks({ current: { pathname: '/email-sending' }, next: { pathname: '/team' } })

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
      integration('smtp', 'Office relay', 'smtp', ['office@acme.io'])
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

const onSaveSettings = vi.fn()
const onSaved = vi.fn()

const renderChain = async ({ workspace = workspaceOf(), role = 'marketing', isOwner = true, licence }: Options = {}) => {
  const chainOf = (read: Workspace) => (
    <RoleChain
      workspace={read}
      role={role}
      isOwner={isOwner}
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
            {licence ? <LicenseContext.Provider value={licence}>{chainOf(read)}</LicenseContext.Provider> : chainOf(read)}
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
const saved = () => screen.findByText('Changes saved')
/** Picks a provider in the field of a place: 'Marketing emails' for the main one, 'Backup 1' next. */
const choose = async (place: string, name: string) => {
  fireEvent.mouseDown(screen.getByRole('combobox', { name: place }))
  const option = await waitFor(() => {
    const found = [...document.querySelectorAll('.ant-select-item-option')].find((one) => one.textContent === name)
    expect(found).toBeDefined()
    return found!
  })
  fireEvent.click(option)
}

const addBackup = async (name: string) => {
  fireEvent.click(screen.getByRole('button', { name: 'Add a backup' }))
  fireEvent.click(await screen.findByRole('menuitem', { name: new RegExp(name) }))
}

async function remove(name: string) {
  fireEvent.click(screen.getByRole('button', { name: `Remove ${name}` }))
  await screen.findByText(`Remove ${name} from the backups?`)
  // The one of this question: antd leaves those answered before in the page.
  fireEvent.click(screen.getAllByRole('button', { name: 'Remove' }).at(-1)!)
}

describe('RoleChain', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    sending({ ses: { sent_24h: 400, sent_month: 9000 }, pm: { sent_24h: 0, sent_month: 12 } })
    onSaveSettings.mockResolvedValue(undefined)
    onSaved.mockResolvedValue(undefined)
    vi.mocked(workspaceService.updateIntegration).mockResolvedValue({} as never)
  })

  it('lists the providers in order, with what each sent against its caps', async () => {
    await renderChain()
    expect(await within(card('ses')).findByText('400 of 1,000')).toBeInTheDocument()
    expect(order()).toEqual(['ses', 'pm'])
    expect(within(card('ses')).getByText('9,000 sent')).toBeInTheDocument()
    expect(within(card('ses')).getByText('Sending')).toBeInTheDocument()
    expect(within(card('pm')).getByText('Standby')).toBeInTheDocument()
  })

  it('shows the backup sending while the main provider is at its cap', async () => {
    sending({ ses: { stopped: 'cap_24h', sent_24h: 1000, sent_month: 9000 }, pm: { sent_24h: 5, sent_month: 12 } })
    await renderChain()
    expect(await within(card('ses')).findByText('Cap reached')).toBeInTheDocument()
    expect(within(card('pm')).getByText('Sending')).toBeInTheDocument()
  })

  it('adds a backup and saves the order', async () => {
    await renderChain()
    fireEvent.click(screen.getByRole('button', { name: 'Add a backup' }))
    expect(await screen.findByRole('menuitem', { name: /SendGrid/ })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('menuitem', { name: /SendGrid/ }))
    save()
    await saved()
    expect(onSaveSettings).toHaveBeenCalledWith({
      marketing_email_provider_id: 'ses',
      marketing_fallback_ids: ['pm', 'sg']
    })
    expect(workspaceService.updateIntegration).not.toHaveBeenCalled()
    expect(onSaved).toHaveBeenCalled()
  })

  it('saves a cap on its provider and leaves the order alone', async () => {
    await renderChain()
    fireEvent.change(cap('pm', 'Cap per month'), { target: { value: '5000' } })
    save()
    await saved()
    expect(workspaceService.updateIntegration).toHaveBeenCalledTimes(1)
    // The cap left alone is not sent: another tab may have changed it.
    expect(workspaceService.updateIntegration).toHaveBeenCalledWith(
      expect.objectContaining({ workspace_id: 'ws1', integration_id: 'pm', sending: { cap_month: 5000 } })
    )
    expect(onSaveSettings).not.toHaveBeenCalled()
  })

  it('leaves a provider without a cap when its empty field is only visited', async () => {
    await renderChain()
    const field = cap('pm', 'Cap per 24 hours')
    fireEvent.focus(field)
    fireEvent.blur(field)
    expect(field).toHaveValue('')
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
  })

  it.each(['', '0'])('removes a cap once "%s" is typed in its field, rather than bring it down to 1', async (typed) => {
    await renderChain()
    const field = cap('ses', 'Cap per 24 hours')
    fireEvent.focus(field)
    fireEvent.change(field, { target: { value: typed } })
    fireEvent.blur(field)
    save()
    await saved()
    expect(workspaceService.updateIntegration).toHaveBeenCalledWith(
      expect.objectContaining({ integration_id: 'ses', sending: { cap_24h: 0 } })
    )
  })

  it('says what is saved when the order is refused after the caps, and saves only the rest next', async () => {
    const logged = vi.spyOn(console, 'error').mockImplementation(() => {})
    onSaveSettings.mockRejectedValueOnce(new ApiError('This provider lacks a sender', 400))
    const { reads } = await renderChain()
    await addBackup('SendGrid')
    fireEvent.change(cap('sg', 'Cap per 24 hours'), { target: { value: '200' } })
    save()
    expect(await screen.findByText('This provider lacks a sender')).toBeInTheDocument()
    expect(vi.mocked(workspaceService.updateIntegration).mock.invocationCallOrder[0]).toBeLessThan(
      onSaveSettings.mock.invocationCallOrder[0]
    )
    expect(screen.getByText('Some caps are saved and already apply. Your other changes are not.')).toBeInTheDocument()
    await waitFor(() => expect(onSaved).toHaveBeenCalled())

    const read = workspaceOf()
    read.integrations = read.integrations!.map((one) =>
      one.id === 'sg' ? { ...one, sending: { disabled: false, cap_24h: 200, cap_month: 0 } } : one
    ) as Workspace['integrations']
    reads(read)
    expect(order()).toEqual(['ses', 'pm', 'sg'])
    save()
    await saved()
    expect(onSaveSettings).toHaveBeenLastCalledWith({ marketing_email_provider_id: 'ses', marketing_fallback_ids: ['pm', 'sg'] })
    expect(workspaceService.updateIntegration).toHaveBeenCalledTimes(1)
    logged.mockRestore()
  })

  it('puts back a cap it just removed, even when the workspace could not be read again', async () => {
    const logged = vi.spyOn(console, 'error').mockImplementation(() => {})
    onSaveSettings.mockRejectedValue(new ApiError('This provider lacks a sender', 400))
    onSaved.mockRejectedValue(new Error('offline'))
    await renderChain()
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
    await renderChain()
    await addBackup('Office relay')
    expect(
      within(card('smtp')).getByText('Add these senders of Amazon SES to it first: news@acme.io')
    ).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
  })

  it('removes a backup, never the main provider', async () => {
    await renderChain()
    expect(screen.queryByRole('button', { name: 'Remove Amazon SES' })).toBeNull()
    await remove('Postmark')
    expect(order()).toEqual(['ses'])
    save()
    await waitFor(() =>
      expect(onSaveSettings).toHaveBeenCalledWith({ marketing_email_provider_id: 'ses', marketing_fallback_ids: [] })
    )
  })

  it('warns that a cap set for marketing also holds the transactional emails of that provider', async () => {
    await renderChain()
    expect(screen.queryByRole('alert')).toBeNull()
    fireEvent.change(cap('pm', 'Cap per 24 hours'), { target: { value: '100' } })
    expect(
      screen.getByText(
        'Transactional emails also count toward the caps of: Postmark. Once a cap is reached, they leave through their next provider, or wait if they have none.'
      )
    ).toBeInTheDocument()
  })

  it('warns of it in the transactional box, as long as the cap is there', async () => {
    await renderChain({ workspace: workspaceOf({ transactional_email_provider_id: 'ses' }), role: 'transactional' })
    expect(
      screen.getByText(
        'Marketing emails also count toward the caps of: Amazon SES. Once a cap is reached, transactional emails leave through their next provider, or wait if they have none.'
      )
    ).toBeInTheDocument()
  })

  it("keeps the changes on a refusal, with the server's own words", async () => {
    onSaveSettings.mockRejectedValue(new ApiError('This provider lacks a sender', 400))
    const logged = vi.spyOn(console, 'error').mockImplementation(() => {})
    await renderChain()
    await addBackup('SendGrid')
    save()
    expect(await screen.findByText('This provider lacks a sender')).toBeInTheDocument()
    expect(order()).toEqual(['ses', 'pm', 'sg'])
    expect(screen.getByRole('button', { name: 'Save' })).toBeInTheDocument()
    logged.mockRestore()
  })

  it('shows Save only with a change, and guards the page until it is saved or cancelled', async () => {
    await renderChain()
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    expect(leaving()).toBe(false)
    await remove('Postmark')
    expect(screen.getByText('Unsaved changes')).toBeInTheDocument()
    expect(leaving()).toBe(true)
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(order()).toEqual(['ses', 'pm'])
    expect(screen.queryByText('Unsaved changes')).toBeNull()
    expect(leaving()).toBe(false)
    expect(onSaveSettings).not.toHaveBeenCalled()
  })

  it('replaces the main provider from its field, and waits for Save', async () => {
    await renderChain()
    await choose('Marketing emails', 'SendGrid')
    expect(order()).toEqual(['sg', 'pm'])
    expect(onSaveSettings).not.toHaveBeenCalled()
    save()
    await saved()
    expect(onSaveSettings).toHaveBeenCalledWith({ marketing_email_provider_id: 'sg', marketing_fallback_ids: ['pm'] })
  })

  it('has two providers trade places when one is chosen in the place of the other', async () => {
    await renderChain()
    await choose('Backup 1', 'Amazon SES')
    expect(order()).toEqual(['pm', 'ses'])
    save()
    await waitFor(() =>
      expect(onSaveSettings).toHaveBeenCalledWith({ marketing_email_provider_id: 'pm', marketing_fallback_ids: ['ses'] })
    )
  })

  it('takes a first provider for a kind of email that has none', async () => {
    await renderChain({ workspace: workspaceOf({ marketing_email_provider_id: '', marketing_fallback_ids: [] }) })
    expect(screen.getByText('Not set')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Add a backup' })).toBeNull()
    await choose('Marketing emails', 'Postmark')
    save()
    await waitFor(() =>
      expect(onSaveSettings).toHaveBeenCalledWith({ marketing_email_provider_id: 'pm', marketing_fallback_ids: [] })
    )
  })

  it('keeps what it saved on screen while the workspace cannot be read again', async () => {
    const logged = vi.spyOn(console, 'error').mockImplementation(() => {})
    onSaved.mockRejectedValue(new Error('offline'))
    await renderChain()
    await addBackup('SendGrid')
    fireEvent.change(cap('sg', 'Cap per 24 hours'), { target: { value: '200' } })
    save()
    await saved()
    expect(order()).toEqual(['ses', 'pm', 'sg'])
    expect(cap('sg', 'Cap per 24 hours')).toHaveValue('200')
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Save' })).toBeNull())
    logged.mockRestore()
  })

  it('keeps an edited cap when the workspace is read again, and follows an order changed elsewhere', async () => {
    const { reads } = await renderChain()
    await remove('Postmark')
    fireEvent.change(cap('ses', 'Cap per month'), { target: { value: '7000' } })
    reads(workspaceOf())
    expect(order()).toEqual(['ses'])
    // The menu of a provider, or another tab.
    reads(workspaceOf({ marketing_email_provider_id: 'sg', marketing_fallback_ids: ['ses', 'pm'] }))
    expect(order()).toEqual(['sg', 'ses', 'pm'])
    expect(cap('ses', 'Cap per month')).toHaveValue('7,000')
    save()
    await saved()
    expect(onSaveSettings).not.toHaveBeenCalled()
  })

  it('follows a change made elsewhere after its own save, even when it could not read the workspace again', async () => {
    const logged = vi.spyOn(console, 'error').mockImplementation(() => {})
    onSaved.mockRejectedValue(new Error('offline'))
    const { reads } = await renderChain()
    fireEvent.change(cap('ses', 'Cap per 24 hours'), { target: { value: '500' } })
    await remove('Postmark')
    save()
    await saved()
    expect(order()).toEqual(['ses'])
    const read = workspaceOf({ marketing_email_provider_id: 'sg', marketing_fallback_ids: ['ses'] })
    read.integrations = read.integrations!.map((one) =>
      one.id === 'ses' ? { ...one, sending: { disabled: false, cap_24h: 800, cap_month: 0 } } : one
    ) as Workspace['integrations']
    reads(read)
    expect(order()).toEqual(['sg', 'ses'])
    expect(cap('ses', 'Cap per 24 hours')).toHaveValue('800')
    logged.mockRestore()
  })

  it('no longer edits a cap typed back to what is saved', async () => {
    const { reads } = await renderChain()
    const field = () => cap('ses', 'Cap per 24 hours')
    fireEvent.change(field(), { target: { value: '600' } })
    fireEvent.change(field(), { target: { value: '1000' } })
    expect(screen.queryByText('Unsaved changes')).toBeNull()
    // The other kind of email saves another cap for the same provider.
    const read = workspaceOf()
    read.integrations = read.integrations!.map((one) =>
      one.id === 'ses' ? { ...one, sending: { disabled: false, cap_24h: 800, cap_month: 0 } } : one
    ) as Workspace['integrations']
    reads(read)
    expect(field()).toHaveValue('800')
    expect(screen.queryByText('Unsaved changes')).toBeNull()
  })

  it('does not bring back a change dropped by an order saved elsewhere', async () => {
    const { reads } = await renderChain()
    await addBackup('SendGrid')
    fireEvent.change(cap('sg', 'Cap per 24 hours'), { target: { value: '200' } })
    reads(workspaceOf({ marketing_email_provider_id: 'pm', marketing_fallback_ids: ['ses'] }))
    expect(order()).toEqual(['pm', 'ses'])
    reads(workspaceOf())
    expect(order()).toEqual(['ses', 'pm'])
    expect(screen.queryByText('Unsaved changes')).toBeNull()
    await addBackup('SendGrid')
    expect(cap('sg', 'Cap per 24 hours')).toHaveValue('')
  })

  it('says no more that the rest is not saved once the rest is given up', async () => {
    const logged = vi.spyOn(console, 'error').mockImplementation(() => {})
    onSaveSettings.mockRejectedValueOnce(new ApiError('Refused', 400))
    await renderChain()
    await addBackup('SendGrid')
    fireEvent.change(cap('ses', 'Cap per 24 hours'), { target: { value: '200' } })
    save()
    const warning = 'Some caps are saved and already apply. Your other changes are not.'
    expect(await screen.findByText(warning)).toBeInTheDocument()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Remove SendGrid' })).toBeEnabled())
    await remove('SendGrid')
    expect(screen.queryByText(warning)).toBeNull()
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    logged.mockRestore()
  })

  it('saves nothing once the only provider chosen is deleted', async () => {
    const { reads } = await renderChain({ workspace: workspaceOf({ marketing_fallback_ids: [] }) })
    await choose('Marketing emails', 'SendGrid')
    const read = workspaceOf({ marketing_fallback_ids: [] })
    read.integrations = read.integrations!.filter((one) => one.id !== 'sg')
    reads(read)
    expect(screen.getByText('Not set')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
  })

  it('without the licence, never puts a provider it did not have in the backups', async () => {
    await renderChain({ licence: unlicensed })
    await choose('Marketing emails', 'SendGrid')
    expect(order()).toEqual(['sg', 'pm'])
    await choose('Marketing emails', 'Postmark')
    expect(order()).toEqual(['pm'])
    save()
    await waitFor(() =>
      expect(onSaveSettings).toHaveBeenCalledWith({ marketing_email_provider_id: 'pm', marketing_fallback_ids: [] })
    )
  })

  it('asks before it removes a backup', async () => {
    await renderChain()
    fireEvent.click(screen.getByRole('button', { name: 'Remove Postmark' }))
    expect(await screen.findByText('Remove Postmark from the backups?')).toBeInTheDocument()
    expect(order()).toEqual(['ses', 'pm'])
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(order()).toEqual(['ses', 'pm'])
    expect(screen.queryByText('Unsaved changes')).toBeNull()
    await remove('Postmark')
    expect(order()).toEqual(['ses'])
  })

  it('lets a member read it and change nothing', async () => {
    await renderChain({ isOwner: false })
    expect(screen.queryByRole('button', { name: 'Add a backup' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Remove Postmark' })).toBeDisabled()
    expect(cap('ses', 'Cap per 24 hours')).toBeDisabled()
    expect(screen.getByRole('combobox', { name: 'Marketing emails' })).toBeDisabled()
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
  })

  it('without the licence, adds no backup and no cap, and still removes the ones saved', async () => {
    await renderChain({ licence: unlicensed })
    expect(screen.getByRole('button', { name: 'Add a backup' })).toBeDisabled()
    expect(cap('pm', 'Cap per month')).toBeDisabled()
    expect(cap('ses', 'Cap per 24 hours')).toBeEnabled()
    await remove('Postmark')
    save()
    await waitFor(() => expect(onSaveSettings).toHaveBeenCalled())
  })
})
