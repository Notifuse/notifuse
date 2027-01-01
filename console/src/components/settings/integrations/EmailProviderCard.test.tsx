import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { App, ConfigProvider } from 'antd'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { EmailProviderCard, type EmailIntegration } from './EmailProviderCard'
import type { Workspace } from '../../../services/api/types'
import type { WebhookRegistrationStatus } from '../../../services/api/webhook_registration'
import { getWebhookStatus, registerWebhook } from '../../../services/api/webhook_registration'
import { sendingStatusApi, type IntegrationSendingStatus } from '../../../services/api/sending_status'

vi.mock('../../../services/api/webhook_registration', () => ({
  getWebhookStatus: vi.fn(),
  registerWebhook: vi.fn()
}))

vi.mock('../../../services/api/sending_status', () => ({ sendingStatusApi: { get: vi.fn() } }))

// Empty messages: the Lingui macro falls back to the source text as the message.
i18n.loadAndActivate({ locale: 'en', messages: {} })

const onEdit = vi.fn()
const onAddSender = vi.fn()
const onTest = vi.fn()
const onSetDefault = vi.fn().mockResolvedValue(undefined)
const onDelete = vi.fn().mockResolvedValue(undefined)
const onWebhooksRegistered = vi.fn().mockResolvedValue(undefined)

interface Roles {
  marketing?: string
  transactional?: string
  transactionalBackups?: string[]
}

const mailgun = (overrides: Partial<EmailIntegration> = {}): EmailIntegration =>
  ({
    id: 'int_mg',
    name: 'Newsletters',
    type: 'email',
    email_provider: {
      kind: 'mailgun',
      senders: [{ id: 's1', email: 'hello@acme.io', name: 'Acme', is_default: true }],
      rate_limit_per_minute: 25,
      mailgun: { domain: 'mg.acme.io', region: 'EU' }
    },
    credential_hints: { 'mailgun.api_key': 'a91c' },
    configured_credentials: ['mailgun.api_key', 'webhook_secret'],
    created_at: '2026-08-01T00:00:00Z',
    updated_at: '2026-08-01T00:00:00Z',
    ...overrides
  }) as EmailIntegration

const workspaceWith = (roles: Roles, integration: EmailIntegration): Workspace =>
  ({
    id: 'ws1',
    name: 'Acme',
    settings: {
      marketing_email_provider_id: roles.marketing,
      transactional_email_provider_id: roles.transactional,
      transactional_fallback_ids: roles.transactionalBackups
    },
    integrations: [integration]
  }) as unknown as Workspace

const status = (overrides: Partial<WebhookRegistrationStatus> = {}): WebhookRegistrationStatus => ({
  email_provider_kind: 'mailgun',
  is_registered: true,
  endpoints: [
    {
      webhook_id: 'wh_1',
      url: 'https://api.acme.io/webhooks/email?provider=mailgun',
      event_type: 'delivered',
      active: true
    },
    {
      webhook_id: 'wh_2',
      url: 'https://api.acme.io/webhooks/email?provider=mailgun',
      event_type: 'bounce',
      active: true
    }
  ],
  ...overrides
})

interface RenderOptions {
  integration?: EmailIntegration
  roles?: Roles
  isOwner?: boolean
}

const renderCard = ({ integration = mailgun(), roles = {}, isOwner = true }: RenderOptions = {}) =>
  render(
    <I18nProvider i18n={i18n}>
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ConfigProvider>
        <App>
          <EmailProviderCard
            integration={integration}
            workspace={workspaceWith(roles, integration)}
            isOwner={isOwner}
            onEdit={onEdit}
            onAddSender={onAddSender}
            onTest={onTest}
            onSetDefault={onSetDefault}
            onDelete={onDelete}
            onWebhooksRegistered={onWebhooksRegistered}
          />
        </App>
      </ConfigProvider>
      </QueryClientProvider>
    </I18nProvider>
  )

const sending = (state: IntegrationSendingStatus) =>
  vi.mocked(sendingStatusApi.get).mockResolvedValue({ integrations: { int_mg: state }, chains: {} })

const openMenu = async () => {
  fireEvent.click(screen.getByRole('button', { name: 'More actions' }))
  await screen.findByRole('menu')
}

const confirmWith = async (title: string) => {
  expect((await screen.findAllByText(title)).length).toBeGreaterThan(0)
  fireEvent.click(screen.getByRole('button', { name: 'Yes' }))
}

describe('EmailProviderCard', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(getWebhookStatus).mockResolvedValue({ status: status() })
    sending({ sent_24h: 0, sent_month: 0 })
  })

  it('names its roles, and its provider when the name differs', async () => {
    renderCard({ roles: { marketing: 'int_mg' } })

    expect(screen.getByText('Default marketing')).toBeInTheDocument()
    expect(screen.queryByText('Default transactional')).toBeNull()
    expect(screen.getByText('Mailgun')).toBeInTheDocument()
    await screen.findByText('Webhooks registered')
  })

  it('says a card with no role is not assigned', async () => {
    renderCard()

    expect(screen.getByText('Mailgun · Not assigned')).toBeInTheDocument()
    await screen.findByText('Webhooks registered')
  })

  it('shows the integration id on its name', async () => {
    renderCard()

    fireEvent.mouseEnter(screen.getByRole('heading', { name: 'Newsletters' }))
    expect(await screen.findByText('int_mg')).toBeInTheDocument()
  })

  it('checks the webhooks, then says they are registered and lists them on hover', async () => {
    let answer: (value: { status: WebhookRegistrationStatus }) => void = () => {}
    vi.mocked(getWebhookStatus).mockReturnValue(new Promise((resolve) => (answer = resolve)))
    renderCard()

    expect(screen.getByText('Checking webhooks…')).toBeInTheDocument()
    answer({ status: status() })

    expect(await screen.findByText('Webhooks registered')).toBeInTheDocument()
    fireEvent.mouseEnter(document.querySelector('[data-webhook-status]') as HTMLElement)
    expect(await screen.findByText(/wh_2/)).toBeInTheDocument()
    expect(screen.getByText(/bounce · active/)).toBeInTheDocument()
  })

  it('warns when the webhooks are not registered', async () => {
    vi.mocked(getWebhookStatus).mockResolvedValue({
      status: status({ is_registered: false, endpoints: [] })
    })
    renderCard()

    expect(await screen.findByText('Webhooks not registered')).toBeInTheDocument()
  })

  it('reads the workspace again once it registered the webhooks: their secret is now stored', async () => {
    vi.mocked(getWebhookStatus).mockResolvedValue({ status: status({}) })
    vi.mocked(registerWebhook).mockResolvedValue({ status: status({}) } as never)
    // Registered by a version that did not check signatures: nothing proves where its events come from.
    renderCard({
      integration: mailgun({
        name: 'SendGrid',
        email_provider: { kind: 'sendgrid', senders: [], rate_limit_per_minute: 25, sendgrid: {} } as unknown as EmailIntegration['email_provider'],
        configured_credentials: ['sendgrid.api_key']
      })
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Register webhooks' }))
    await waitFor(() => expect(onWebhooksRegistered).toHaveBeenCalled())
  })

  it('counts the inactive endpoints', async () => {
    vi.mocked(getWebhookStatus).mockResolvedValue({
      status: status({
        endpoints: [
          { webhook_id: 'wh_1', url: 'u', event_type: 'delivered', active: true },
          { webhook_id: 'wh_2', url: 'u', event_type: 'bounce', active: false }
        ]
      })
    })
    renderCard()

    expect(await screen.findByText('1 webhook inactive')).toBeInTheDocument()
  })

  it('says the webhook status is unavailable instead of not registered when it fails', async () => {
    vi.mocked(getWebhookStatus).mockRejectedValue(new Error('provider down'))
    renderCard()

    expect(await screen.findByText('Webhook status unavailable')).toBeInTheDocument()
    expect(screen.queryByText('Webhooks not registered')).toBeNull()
  })

  it('names no provider under the title of an SMTP server', () => {
    const smtp = (name: string) =>
      mailgun({
        name,
        email_provider: {
          kind: 'smtp',
          senders: [],
          rate_limit_per_minute: 25,
          smtp: { host: 'smtp.acme.io', port: 587, username: 'u', use_tls: true }
        }
      })
    renderCard({ integration: smtp('Office relay'), roles: { marketing: 'int_mg' } })
    expect(screen.getByText('Office relay')).toBeInTheDocument()
    expect(screen.queryByText('SMTP')).toBeNull()
  })

  it('says no email leaves through Mailjet, and offers neither a test nor a role for it', async () => {
    renderCard({
      integration: mailgun({
        name: 'Mailjet',
        email_provider: {
          kind: 'mailjet',
          senders: [],
          rate_limit_per_minute: 25,
          mailjet: { sandbox_mode: false }
        } as unknown as EmailIntegration['email_provider']
      })
    })
    fireEvent.mouseEnter(screen.getByText('No longer supported'))
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'No email leaves through Mailjet any more: it replaces the unsubscribe links.'
    )
    expect(screen.queryByRole('button', { name: /Send test/ })).toBeNull()
    await openMenu()
    expect(screen.queryByText('Use for marketing')).toBeNull()
    expect(screen.queryByText('Use for transactional')).toBeNull()
    expect(screen.getByText('Delete')).toBeInTheDocument()
  })

  it('says nothing of the kind on a provider still in use', () => {
    renderCard()
    expect(screen.queryByText('No longer supported')).toBeNull()
  })

  it('says why the provider takes no email at the moment, and when it is tried again', async () => {
    sending({ stopped: 'circuit_open', until: '2026-11-02T10:30:00Z', sent_24h: 12, sent_month: 40 })
    renderCard()
    fireEvent.mouseEnter(await screen.findByText('Not responding'))
    expect(await screen.findByText(/^Tried again on /)).toBeInTheDocument()
  })

  it('warns when nothing proves where the events received come from, and opens the form for the key', async () => {
    renderCard({ integration: mailgun({ configured_credentials: ['mailgun.api_key'] }) })
    expect(
      await screen.findByText('Nothing proves that the events received come from Mailgun. Add its webhook signing key.')
    ).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Edit' }))
    expect(onEdit).toHaveBeenCalledWith(expect.objectContaining({ id: 'int_mg' }))
  })

  it('warns of nothing once the events are checked', async () => {
    renderCard()
    await screen.findByText('Webhooks registered')
    expect(screen.queryByText(/^Nothing proves/)).toBeNull()
  })

  it('draws the send test button as a primary ghost button', () => {
    renderCard()
    const button = screen.getByRole('button', { name: /Send test/ })
    expect(button).toHaveClass('ant-btn-color-primary', 'ant-btn-background-ghost')
  })

  it('checks no webhook for an SMTP server, which has none', () => {
    renderCard({
      integration: mailgun({
        email_provider: {
          kind: 'smtp',
          senders: [],
          rate_limit_per_minute: 25,
          smtp: { host: 'smtp.acme.io', port: 587, username: 'u', use_tls: true }
        }
      })
    })

    expect(getWebhookStatus).not.toHaveBeenCalled()
    expect(screen.queryByText(/webhook/i)).toBeNull()
  })

  it('shows the error of the provider over the body', async () => {
    vi.mocked(getWebhookStatus).mockResolvedValue({
      status: status({ error: 'Mailgun refused the route' })
    })
    renderCard()

    expect(await screen.findByText('Mailgun refused the route')).toBeInTheDocument()
  })

  it('lists the details of the provider, with the end of its API key', async () => {
    renderCard()

    expect(screen.getByText('mg.acme.io')).toBeInTheDocument()
    expect(screen.getByText('EU')).toBeInTheDocument()
    expect(screen.getByText('••••a91c')).toBeInTheDocument()
    await screen.findByText('Webhooks registered')
  })

  it('says whether replies are forwarded', async () => {
    vi.mocked(getWebhookStatus).mockResolvedValue({
      status: status({ provider_details: { inbound_registered: true } })
    })
    renderCard()

    expect(await screen.findByText('Reply forwarding')).toBeInTheDocument()
    expect(screen.getByText('Set up')).toBeInTheDocument()
  })

  it('lists the senders with the default one, and adds one', async () => {
    renderCard()

    const sender = document.querySelector('[data-sender]') as HTMLElement
    expect(sender).toHaveTextContent('Acme <hello@acme.io>')
    expect(sender).toHaveTextContent('default')
    fireEvent.click(screen.getByRole('button', { name: /Add/ }))
    expect(onAddSender).toHaveBeenCalledWith(expect.objectContaining({ id: 'int_mg' }))
    await screen.findByText('Webhooks registered')
  })

  it('warns when the provider has no sender', async () => {
    renderCard({
      integration: mailgun({ email_provider: { ...mailgun().email_provider, senders: [] } })
    })

    expect(screen.getByText('No senders configured')).toBeInTheDocument()
    await screen.findByText('Webhooks registered')
  })

  it('offers only the roles the card does not hold', async () => {
    renderCard({ roles: { marketing: 'int_mg' } })
    await screen.findByText('Webhooks registered')

    await openMenu()

    expect(screen.queryByText('Use for marketing')).toBeNull()
    expect(screen.getByText('Use for transactional')).toBeInTheDocument()
    expect(screen.getByText('Re-register webhooks')).toBeInTheDocument()
  })

  it('confirms before setting the transactional provider', async () => {
    renderCard()
    await screen.findByText('Webhooks registered')

    await openMenu()
    fireEvent.click(screen.getByText('Use for transactional'))
    expect(onSetDefault).not.toHaveBeenCalled()
    await confirmWith('Set as transactional email provider?')

    await waitFor(() => expect(onSetDefault).toHaveBeenCalledWith('int_mg', 'transactional'))
  })

  it('confirms before replacing registered webhooks', async () => {
    vi.mocked(registerWebhook).mockResolvedValue({ status: status() })
    renderCard()
    await screen.findByText('Webhooks registered')

    await openMenu()
    fireEvent.click(screen.getByText('Re-register webhooks'))
    await confirmWith('Register webhooks?')

    await waitFor(() => expect(registerWebhook).toHaveBeenCalledTimes(1))
  })

  it('confirms before deleting', async () => {
    renderCard()
    await screen.findByText('Webhooks registered')

    await openMenu()
    fireEvent.click(screen.getByText('Delete'))
    expect((await screen.findAllByText('Delete this integration?')).length).toBeGreaterThan(0)
    expect(screen.getByText('This action cannot be undone.')).toBeInTheDocument()
    const remove = screen.getByRole('button', { name: 'Delete' })
    expect(remove).toHaveClass('ant-btn-dangerous')
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeInTheDocument()
    fireEvent.click(remove)

    await waitFor(() => expect(onDelete).toHaveBeenCalledWith('int_mg'))
  })

  // The server refuses it too: the emails would have nowhere to go.
  it.each<[Roles, string]>([
    [
      { marketing: 'int_mg', transactional: 'int_mg' },
      'It sends marketing and transactional emails. Take it out of both in Who sends what first.'
    ],
    [{ marketing: 'int_mg' }, 'It sends marketing emails. Take it out of them in Who sends what first.'],
    [
      { transactional: 'int_other', transactionalBackups: ['int_mg'] },
      'It sends transactional emails. Take it out of them in Who sends what first.'
    ]
  ])('does not delete a provider in use, as a backup included (%o)', async (roles, warning) => {
    renderCard({ roles })
    await screen.findByText('Webhooks registered')
    await openMenu()
    fireEvent.click(screen.getByText('Delete'))
    expect(await screen.findByText(warning)).toBeInTheDocument()
    expect(onDelete).not.toHaveBeenCalled()
  })

  it('sends a test email from its own button, out of the menu', async () => {
    renderCard()
    await screen.findByText('Webhooks registered')

    fireEvent.click(screen.getByRole('button', { name: /Send test/ }))
    expect(onTest).toHaveBeenCalledWith('int_mg')

    await openMenu()
    expect(screen.queryByText('Send a test email')).toBeNull()
  })

  it('shows a member the card without any button', async () => {
    renderCard({ isOwner: false })
    await screen.findByText('Webhooks registered')

    expect(screen.queryByRole('button', { name: /Edit/ })).toBeNull()
    expect(screen.queryByRole('button', { name: 'More actions' })).toBeNull()
    expect(screen.queryByRole('button', { name: /Send test/ })).toBeNull()
    expect(screen.queryByRole('button', { name: /Add/ })).toBeNull()
  })
})
