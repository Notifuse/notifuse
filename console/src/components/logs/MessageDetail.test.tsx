import type { ReactNode } from 'react'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { App, ConfigProvider } from 'antd'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { MessageHistory } from '../../services/api/messages_history'
import { ApiError } from '../../services/api/errors'

const state = vi.hoisted(() => ({
  navigate: vi.fn(),
  listMessages: vi.fn(),
  relaunchMessage: vi.fn(),
  getTemplate: vi.fn(),
  preview: vi.fn(),
  // templates.compile, which the subject-only render calls.
  compile: vi.fn(),
  permissions: {} as Record<string, { read: boolean; write: boolean }>,
  // Workspace settings laid over the defaults below.
  settings: {} as Record<string, string | undefined>
}))

vi.mock('../../services/api/client', () => ({
  api: { get: vi.fn(), post: vi.fn() }
}))
vi.mock('@tanstack/react-router', () => ({
  useNavigate: () => state.navigate,
  // The href the router would build: the params filled into the path, then the search.
  Link: ({
    children,
    to,
    params,
    search
  }: {
    children: ReactNode
    to: string
    params?: Record<string, string>
    search?: Record<string, string>
  }) => (
    <a
      href={
        Object.entries(params ?? {}).reduce(
          (path, [key, value]) => path.replace(`$${key}`, value),
          to
        ) + (search ? `?${new URLSearchParams(search).toString()}` : '')
      }
    >
      {children}
    </a>
  )
}))
vi.mock('../../contexts/AuthContext', () => ({
  useAuth: () => ({
    workspaces: [
      {
        id: 'ws1',
        settings: {
          timezone: 'UTC',
          default_language: 'en',
          marketing_email_provider_id: 'm',
          transactional_email_provider_id: 't',
          ...state.settings
        },
        integrations: [
          {
            id: 'm',
            type: 'email',
            email_provider: {
              kind: 'ses',
              senders: [{ id: 's9', name: 'News', email: 'news@acme.io', is_default: true }]
            }
          },
          {
            id: 't',
            type: 'email',
            email_provider: {
              kind: 'postmark',
              senders: [
                { id: 's1', name: 'Acme', email: 'hello@acme.io', is_default: false },
                { id: 's2', name: 'Default', email: 'default@acme.io', is_default: true }
              ]
            }
          }
        ]
      }
    ]
  }),
  useWorkspacePermissions: () => ({ permissions: state.permissions, loading: false })
}))
vi.mock('../../services/api/messages_history', () => ({
  listMessages: state.listMessages,
  relaunchMessage: state.relaunchMessage
}))
vi.mock('../../services/api/template', () => ({
  templatesApi: { get: state.getTemplate, compile: state.compile }
}))
// The whole-email compile is mocked; the subject-only render is the real one, over templates.compile.
vi.mock('../templates/compileTemplatePreview', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../templates/compileTemplatePreview')>()),
  compileTemplatePreview: state.preview
}))

import { MessageDetail, type MessageNames } from './MessageDetail'

i18n.loadAndActivate({ locale: 'en', messages: {} })

const message = (overrides: Partial<MessageHistory> = {}): MessageHistory => ({
  id: 'm1',
  external_id: 'order-42',
  contact_email: 'ann@example.com',
  template_id: 'tpl_welcome',
  template_version: 3,
  channel: 'email',
  message_data: { data: { name: 'Ann' }, metadata: { order: 42 } },
  sent_at: '2026-11-12T09:00:00Z',
  created_at: '2026-11-12T09:00:00Z',
  updated_at: '2026-11-12T09:00:00Z',
  ...overrides
})

const template = (overrides: Record<string, unknown> = {}) => ({
  id: 'tpl_welcome',
  name: 'Welcome',
  version: 3,
  category: 'transactional',
  email: { subject: 'Hello {{ name }}', subject_preview: 'Start here', sender_id: 's1' },
  ...overrides
})

const allRead = {
  templates: { read: true, write: false },
  contacts: { read: true, write: false },
  broadcasts: { read: true, write: false },
  automations: { read: true, write: false },
  transactional: { read: true, write: false }
}

const names: MessageNames = {
  broadcast: (id) => (id === 'b1' ? 'November newsletter' : undefined),
  automation: (id) => (id === 'a1' ? 'Onboarding' : undefined),
  list: (id) => (id === 'l1' ? 'Customers' : undefined)
}

const compiled = {
  html: '<p>Hello Ann</p>',
  mjml: '<mjml>Hello</mjml>',
  text: 'Hello Ann',
  subject: 'Hello Ann',
  subject_preview: 'Start here'
}

interface DetailProps {
  id?: string
  row?: MessageHistory
  onClose: () => void
  onNext: () => void
  onPrev: () => void
  copyLink?: boolean
}

const renderDetail = (props: Partial<DetailProps> = {}) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const makeUi = (current: Partial<DetailProps>) => (
    <QueryClientProvider client={client}>
      <I18nProvider i18n={i18n}>
        <ConfigProvider>
          <App>
            <MessageDetail
              workspaceId="ws1"
              permissions={state.permissions as never}
              id={'id' in current ? current.id : 'm1'}
              row={current.row}
              names={names}
              nav={{ position: 1, total: 2, onNext: current.onNext, onPrev: current.onPrev }}
              onClose={current.onClose ?? vi.fn()}
              copyLink={current.copyLink}
            />
          </App>
        </ConfigProvider>
      </I18nProvider>
    </QueryClientProvider>
  )
  const view = render(makeUi(props))
  // Another message in the same panel, as J and K open it: the tab passes its row.
  const show = (id: string, row?: MessageHistory) => view.rerender(makeUi({ ...props, id, row }))
  return { ...view, show }
}

const value = (label: string) => {
  const term = screen.getByText(label, { selector: 'dt' })
  return term.nextElementSibling as HTMLElement
}

describe('MessageDetail', () => {
  beforeEach(() => {
    state.navigate.mockClear()
    state.permissions = allRead
    state.settings = {}
    state.listMessages.mockReset()
    state.listMessages.mockResolvedValue({ messages: [message()], has_more: false })
    state.getTemplate.mockReset()
    state.getTemplate.mockResolvedValue({ template: template() })
    state.preview.mockReset()
    state.preview.mockResolvedValue(compiled)
    state.compile.mockReset()
    state.compile.mockResolvedValue({ subject: compiled.subject, subject_preview: compiled.subject_preview })
  })

  it('loads the message by its id, without a period', async () => {
    renderDetail()
    expect(await screen.findByText('To ann@example.com')).toBeInTheDocument()
    expect(state.listMessages).toHaveBeenCalledWith('ws1', { id: 'm1', limit: 1 })
    expect(state.getTemplate).toHaveBeenCalledWith({
      workspace_id: 'ws1',
      id: 'tpl_welcome',
      version: 3
    })
  })

  it('has a copy-link button by default, and none with copyLink off', async () => {
    const { unmount } = renderDetail()
    await screen.findByText('To ann@example.com')
    expect(screen.getByRole('button', { name: 'Copy link' })).toBeInTheDocument()
    unmount()

    renderDetail({ copyLink: false })
    await screen.findByText('To ann@example.com')
    expect(screen.queryByRole('button', { name: 'Copy link' })).not.toBeInTheDocument()
  })

  it('says a message is not found, with a way out', async () => {
    state.listMessages.mockResolvedValue({ messages: [], has_more: false })
    const onClose = vi.fn()
    renderDetail({ onClose })
    expect(await screen.findByText('Message not found')).toBeInTheDocument()
    // The panel has its own close button too: this is the one in the empty state.
    const empty = screen.getByText('Message not found').closest('.ant-empty') as HTMLElement
    await userEvent.click(within(empty).getByRole('button', { name: 'Close' }))
    expect(onClose).toHaveBeenCalled()
  })

  it('goes to the next message with J and the previous one with K', async () => {
    const onNext = vi.fn()
    const onPrev = vi.fn()
    renderDetail({ onNext, onPrev })
    await screen.findByText('To ann@example.com')
    fireEvent.keyDown(document, { key: 'j' })
    expect(onNext).toHaveBeenCalledTimes(1)
    fireEvent.keyDown(document, { key: 'k' })
    expect(onPrev).toHaveBeenCalledTimes(1)
  })

  it('renders only the subject of each message stepped through with J, never the whole template', async () => {
    state.listMessages.mockImplementation(async (_ws: string, params: { id: string }) => ({
      messages: [message({ id: params.id, contact_email: `${params.id}@example.com` })],
      has_more: false
    }))
    const { show } = renderDetail({ onNext: vi.fn() })
    await screen.findByText('To m1@example.com')
    await waitFor(() => expect(value('Subject')).toHaveTextContent('Hello Ann'))
    fireEvent.keyDown(document, { key: 'j' })
    show('m2', message({ id: 'm2', contact_email: 'm2@example.com' }))
    await screen.findByText('To m2@example.com')
    await waitFor(() => expect(state.compile).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(value('Subject')).toHaveTextContent('Hello Ann'))
    // No whole-email compile: every templates.compile call renders the subject alone.
    expect(state.preview).not.toHaveBeenCalled()
    for (const [request] of state.compile.mock.calls) {
      expect(request).toMatchObject({ subject_only: true })
      expect(request).not.toHaveProperty('visual_editor_tree')
      expect(request).not.toHaveProperty('mjml_source')
    }
  })

  it('keeps the panel when another message opens, back on its Events tab', async () => {
    state.listMessages.mockImplementation(async (_ws: string, params: { id: string }) => ({
      messages: [message({ id: params.id, contact_email: `${params.id}@example.com` })],
      has_more: false
    }))
    const { show } = renderDetail({ onNext: vi.fn() })
    await screen.findByText('To m1@example.com')
    const drawer = document.querySelector('.ant-drawer')
    const body = document.querySelector('[data-sidepanel-body]')
    await userEvent.click(screen.getByRole('tab', { name: 'Data' }))
    const next = screen.getByRole('button', { name: 'Next' })
    next.focus()
    show('m2', message({ id: 'm2', contact_email: 'm2@example.com' }))
    expect(await screen.findByText('To m2@example.com')).toBeInTheDocument()
    expect(document.querySelector('.ant-drawer')).toBe(drawer)
    // A new body, so it starts at the top.
    expect(document.querySelector('[data-sidepanel-body]')).not.toBe(body)
    // The focus stays on the button J and K mirror.
    expect(document.activeElement).toBe(next)
    expect(screen.getByRole('tab', { name: 'Events' })).toHaveAttribute('aria-selected', 'true')
  })

  it('says when the message cannot be loaded, with a retry', async () => {
    state.listMessages.mockRejectedValueOnce(new Error('database is down'))
    renderDetail()
    expect(await screen.findByText("Couldn't load the message")).toBeInTheDocument()
    expect(screen.getByText('database is down')).toBeInTheDocument()
    expect(screen.queryByText('Message not found')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('To ann@example.com')).toBeInTheDocument()
  })

  it('says when the template cannot be loaded for another reason than being gone', async () => {
    state.getTemplate.mockRejectedValue(new Error('server error'))
    renderDetail()
    await screen.findByText('To ann@example.com')
    await userEvent.click(screen.getByRole('tab', { name: 'Sent content' }))
    // The template query retries once, a second later.
    expect(
      await screen.findByText("Couldn't load the template", undefined, { timeout: 4000 })
    ).toBeInTheDocument()
    expect(screen.getByText('server error')).toBeInTheDocument()
  })

  it('says in the console language that the server returned no template', async () => {
    state.getTemplate.mockResolvedValue({})
    i18n.load('fr', { 'The server returned no template': "Le serveur n'a renvoyé aucun modèle" })
    i18n.activate('fr')
    try {
      renderDetail()
      await screen.findByText('To ann@example.com')
      await userEvent.click(screen.getByRole('tab', { name: 'Sent content' }))
      expect(
        await screen.findByText("Le serveur n'a renvoyé aucun modèle", undefined, {
          timeout: 4000
        })
      ).toBeInTheDocument()
    } finally {
      i18n.activate('en')
    }
  })

  it('takes the sender of the provider the message went through', async () => {
    // A newsletter goes through the marketing provider, whatever is known of its template.
    state.permissions = { ...allRead, templates: { read: false, write: false } }
    state.listMessages.mockResolvedValue({
      messages: [message({ broadcast_id: 'b1' })],
      has_more: false
    })
    const { unmount } = renderDetail()
    await screen.findByText('To ann@example.com')
    expect(value('From')).toHaveTextContent('News <news@acme.io>')
    unmount()

    // A double opt-in confirmation too: no origin, and an opt-in template.
    state.permissions = allRead
    state.getTemplate.mockResolvedValue({ template: template({ category: 'opt_in', email: {} }) })
    state.listMessages.mockResolvedValue({ messages: [message()], has_more: false })
    const second = renderDetail()
    await screen.findByText('To ann@example.com')
    await waitFor(() => expect(value('From')).toHaveTextContent('News <news@acme.io>'))
    second.unmount()

    // Without a marketing provider, no sender is guessed for it: the server would not have sent it.
    state.settings = { marketing_email_provider_id: undefined }
    const doi = renderDetail()
    await screen.findByText('To ann@example.com')
    // While the template loads it counts as marketing, and the first email integration stands in
    await waitFor(() => expect(value('From')).toHaveTextContent('—'))
    doi.unmount()
    state.settings = {}

    // A notification goes through the transactional provider, whatever its template's category.
    state.getTemplate.mockResolvedValue({
      template: template({ category: 'marketing', email: {} })
    })
    state.listMessages.mockResolvedValue({
      messages: [message({ transactional_notification_id: 'password_reset' })],
      has_more: false
    })
    const third = renderDetail()
    await screen.findByText('To ann@example.com')
    await waitFor(() => expect(value('From')).toHaveTextContent('Default <default@acme.io>'))
    third.unmount()

    // A test of any other template: the dialog's default provider, the transactional one (the
    // sender shown, the template's, is a guess: the dialog sends its own).
    state.getTemplate.mockResolvedValue({ template: template({ category: 'welcome' }) })
    state.listMessages.mockResolvedValue({ messages: [message()], has_more: false })
    const fourth = renderDetail()
    await screen.findByText('To ann@example.com')
    await waitFor(() => expect(value('From')).toHaveTextContent('Acme <hello@acme.io>'))
    fourth.unmount()

    // Without a transactional provider, the dialog falls back to the first email integration.
    state.settings = { transactional_email_provider_id: undefined }
    const fifth = renderDetail()
    await screen.findByText('To ann@example.com')
    await waitFor(() => expect(value('From')).toHaveTextContent('News <news@acme.io>'))
    fifth.unmount()

    // A notification has no such fallback: without its provider, no sender is known.
    state.listMessages.mockResolvedValue({
      messages: [message({ transactional_notification_id: 'password_reset' })],
      has_more: false
    })
    const sixth = renderDetail()
    await screen.findByText('To ann@example.com')
    await waitFor(() => expect(state.getTemplate).toHaveBeenCalled())
    expect(value('From')).toHaveTextContent('—')
    sixth.unmount()
    state.settings = {}
    state.listMessages.mockResolvedValue({ messages: [message()], has_more: false })

    // An unknown template counts as marketing.
    state.permissions = { ...allRead, templates: { read: false, write: false } }
    renderDetail()
    await screen.findByText('To ann@example.com')
    expect(value('From')).toHaveTextContent('News <news@acme.io>')
  })

  it('lists the events in time order, the send among them', async () => {
    state.listMessages.mockResolvedValue({
      messages: [
        message({
          broadcast_id: 'b1',
          delivered_at: '2026-11-12T09:00:02Z',
          clicked_at: '2026-11-12T09:30:00Z',
          opened_at: '2026-11-12T09:10:00Z',
          bounced_at: '2026-11-13T08:00:00Z',
          status_info: 'Mailbox full'
        })
      ],
      has_more: false
    })
    renderDetail()
    await screen.findByText('Created by the newsletter November newsletter')
    await waitFor(() => expect(screen.getByText('Template Welcome · v3')).toBeInTheDocument())
    const order = Array.from(document.querySelectorAll('[data-event]')).map((item) =>
      item.getAttribute('data-event')
    )
    expect(order).toEqual(['created', 'sent', 'delivered', 'opened', 'clicked', 'bounced'])
    expect(screen.getByText('First open')).toBeInTheDocument()
    expect(screen.getByText('Mailbox full')).toBeInTheDocument()
    // Another day than the send: the date goes with the time.
    expect(screen.getByText('13 Nov, 08:00:00')).toBeInTheDocument()
  })

  it('names a deleted template as such', async () => {
    state.getTemplate.mockResolvedValue({
      template: template({ deleted_at: '2026-11-01T00:00:00Z' })
    })
    renderDetail()
    expect(await screen.findByText('Welcome · deleted')).toBeInTheDocument()
  })

  it('shows the template id and no subject without templates read', async () => {
    state.permissions = { ...allRead, templates: { read: false, write: false } }
    renderDetail()
    await screen.findByText('To ann@example.com')
    expect(value('Template').querySelector('code')).toHaveTextContent('tpl_welcome')
    expect(screen.queryByText('Subject', { selector: 'dt' })).toBeNull()
    expect(state.getTemplate).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('tab', { name: 'Sent content' }))
    expect(screen.getByText('You need access to templates')).toBeInTheDocument()
  })

  it('says when the template behind the message is gone', async () => {
    state.getTemplate.mockRejectedValue(new ApiError('not found', 404))
    renderDetail()
    await screen.findByText('To ann@example.com')
    await userEvent.click(screen.getByRole('tab', { name: 'Sent content' }))
    expect(
      await screen.findByText("The template behind this message isn't available")
    ).toBeInTheDocument()
  })

  it('shows an erased contact: no contact to open, no content, no data', async () => {
    state.listMessages.mockResolvedValue({
      // The server answers an erased message's data as null.
      messages: [
        message({ contact_email: 'DELETED_EMAIL', message_data: { data: null as never } })
      ],
      has_more: false
    })
    renderDetail()
    expect(await screen.findByText('Contact erased')).toBeInTheDocument()
    expect(screen.queryByText('To DELETED_EMAIL')).toBeNull()
    expect(screen.getByRole('button', { name: /Open contact/ })).toBeDisabled()
    await userEvent.click(screen.getByRole('tab', { name: 'Sent content' }))
    expect(screen.getByText('The contact was erased; the message data is gone')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('tab', { name: 'Data' }))
    expect(document.querySelector('.ant-empty-description')).toHaveTextContent('No data')
  })

  it('opens the contact, which needs contacts read', async () => {
    const { unmount } = renderDetail()
    await userEvent.click(await screen.findByRole('button', { name: /Open contact/ }))
    expect(state.navigate).toHaveBeenCalledWith(
      expect.objectContaining({
        to: '/console/workspace/$workspaceId/contacts',
        search: { contact: 'ann@example.com' }
      })
    )
    unmount()
    state.permissions = { ...allRead, contacts: { read: false, write: false } }
    renderDetail()
    expect(await screen.findByRole('button', { name: /Open contact/ })).toBeDisabled()
  })

  it('opens the contact by its id when the message names it: its address may have changed since', async () => {
    state.listMessages.mockResolvedValue({
      messages: [message({ contact_id: '00000000-0000-4000-8000-00000000000a' })],
      has_more: false
    })
    renderDetail()
    await userEvent.click(await screen.findByRole('button', { name: /Open contact/ }))
    expect(state.navigate).toHaveBeenCalledWith(
      expect.objectContaining({ search: { contact: '00000000-0000-4000-8000-00000000000a' } })
    )
  })

  it('links to what sent the message, as text without its read right', async () => {
    state.listMessages.mockResolvedValue({
      messages: [message({ automation_id: 'a1' })],
      has_more: false
    })
    const { unmount } = renderDetail()
    await screen.findByText('Created by the automation Onboarding')
    expect(screen.getByRole('link', { name: 'Onboarding' })).toHaveAttribute(
      'href',
      '/console/workspace/ws1/automations?automation=a1'
    )
    unmount()

    state.listMessages.mockResolvedValue({
      messages: [message({ broadcast_id: 'b1' })],
      has_more: false
    })
    const newsletter = renderDetail()
    await screen.findByText('Created by the newsletter November newsletter')
    expect(screen.getByRole('link', { name: 'November newsletter' })).toHaveAttribute(
      'href',
      '/console/workspace/ws1/broadcasts?broadcast=b1'
    )
    newsletter.unmount()

    state.listMessages.mockResolvedValue({
      messages: [message({ transactional_notification_id: 'password_reset' })],
      has_more: false
    })
    const notification = renderDetail()
    expect(await screen.findByRole('link', { name: 'password_reset' })).toHaveAttribute(
      'href',
      '/console/workspace/ws1/transactional-notifications?notification=password_reset'
    )
    notification.unmount()

    state.listMessages.mockResolvedValue({
      messages: [message({ automation_id: 'a1' })],
      has_more: false
    })
    state.permissions = { ...allRead, automations: { read: false, write: false } }
    renderDetail()
    await screen.findByText('Created by the automation Onboarding')
    expect(screen.queryByRole('link', { name: 'Onboarding' })).toBeNull()
    expect(value('Sent by')).toHaveTextContent('Onboarding')
  })

  it('shows a subject forced at send time as stored', async () => {
    state.listMessages.mockResolvedValue({
      messages: [
        message({
          transactional_notification_id: 'reset',
          channel_options: { subject: 'Reset for {{ name }}', from_name: 'Support' }
        })
      ],
      has_more: false
    })
    renderDetail()
    await screen.findByText('To ann@example.com')
    await waitFor(() => expect(value('Subject')).toHaveTextContent('Reset for {{ name }}'))
    expect(value('Subject')).toHaveTextContent('Set at send time')
    expect(value('From')).toHaveTextContent('Support <hello@acme.io>')
  })

  it('takes the template subject and the sender of the template otherwise', async () => {
    renderDetail()
    await screen.findByText('To ann@example.com')
    await waitFor(() => expect(value('Subject')).toHaveTextContent('Hello Ann'))
    expect(value('From')).toHaveTextContent('Acme <hello@acme.io>')
  })

  it('renders a Liquid subject with the message data on open, never showing it raw', async () => {
    // The drawer showed "{{contact.first_name}}, Your Weekly Update…" until Sent content was opened.
    let resolve: (value: { subject: string; subject_preview: string }) => void = () => {}
    state.compile.mockReturnValue(new Promise((done) => (resolve = done)))
    renderDetail()
    await screen.findByText('To ann@example.com')
    await waitFor(() => expect(value('Subject')).toHaveTextContent('Rendering…'))
    expect(screen.queryByText(/\{\{ name \}\}/)).toBeNull()
    // Only the subject and preview text are rendered, with the message's data.
    expect(state.compile).toHaveBeenCalledWith({
      workspace_id: 'ws1',
      message_id: 'preview',
      subject: 'Hello {{ name }}',
      subject_preview: 'Start here',
      test_data: { name: 'Ann', tracking_opens_url: '' },
      subject_only: true
    })
    expect(state.preview).not.toHaveBeenCalled()
    resolve({ subject: compiled.subject, subject_preview: compiled.subject_preview })
    await waitFor(() => expect(value('Subject')).toHaveTextContent('Hello Ann'))
    // The subject preview has no Liquid: shown as written all along.
    expect(value('Subject preview')).toHaveTextContent('Start here')
  })

  it('compiles nothing on open when the subject has no Liquid', async () => {
    state.getTemplate.mockResolvedValue({
      template: template({ email: { subject: 'Welcome aboard', subject_preview: 'Start here', sender_id: 's1' } })
    })
    renderDetail()
    await screen.findByText('To ann@example.com')
    await waitFor(() => expect(value('Subject')).toHaveTextContent('Welcome aboard'))
    expect(state.preview).not.toHaveBeenCalled()
    expect(state.compile).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('tab', { name: 'Sent content' }))
    await waitFor(() => expect(state.preview).toHaveBeenCalledTimes(1))
  })

  it('counts a message without tracking fields as tracked', async () => {
    const { unmount } = renderDetail()
    await screen.findByText('To ann@example.com')
    expect(value('Tracking')).toHaveTextContent('On (default)')
    unmount()
    state.listMessages.mockResolvedValue({
      messages: [message({ opens_tracked: true, clicks_tracked: false })],
      has_more: false
    })
    renderDetail()
    await screen.findByText('To ann@example.com')
    expect(value('Tracking')).toHaveTextContent('Opens on · clicks off')
  })

  it('renders the content sent again, with its HTML, text and MJML', async () => {
    renderDetail()
    await screen.findByText('To ann@example.com')
    await waitFor(() => expect(state.getTemplate).toHaveBeenCalled())
    await userEvent.click(screen.getByRole('tab', { name: 'Sent content' }))
    expect(await screen.findByTitle('Sent content')).toHaveAttribute('srcdoc', '<p>Hello Ann</p>')
    // Compiled with the message's own data.
    expect(state.preview).toHaveBeenCalledWith(
      expect.objectContaining({
        email: expect.objectContaining({ subject: 'Hello {{ name }}' }),
        // The recorded open pixel is blanked: viewing must not record an open.
        testData: { name: 'Ann', tracking_opens_url: '' }
      })
    )
    expect(
      screen.getByText(
        "Rendered again from the template and the message data; Notifuse doesn't store the sent HTML"
      )
    ).toBeInTheDocument()
    await userEvent.click(screen.getByText('Text version'))
    expect(screen.getByText('Hello Ann', { selector: 'pre' })).toBeInTheDocument()
    await userEvent.click(screen.getByText('MJML Source'))
    expect(screen.getByText('<mjml>Hello</mjml>', { selector: 'pre' })).toBeInTheDocument()
    // Once compiled, the subject is the rendered one.
    await userEvent.click(screen.getByRole('tab', { name: 'Events' }))
    expect(value('Subject')).toHaveTextContent('Hello Ann')
  })

  it('renders a message sent in a translation in that language', async () => {
    state.listMessages.mockResolvedValue({
      messages: [message({ message_data: { data: { name: 'Léa', contact: { language: 'fr' } } } })],
      has_more: false
    })
    state.getTemplate.mockResolvedValue({
      template: template({
        translations: { fr: { email: { subject: 'Bonjour {{ name }}', sender_id: '' } } }
      })
    })
    renderDetail()
    await screen.findByText('To ann@example.com')
    await waitFor(() => expect(value('Language')).toHaveTextContent('French'))
    // The translation leaves its sender empty: the template's.
    expect(value('From')).toHaveTextContent('Acme <hello@acme.io>')
    // Its Liquid subject is rendered on open, from the translation.
    await waitFor(() =>
      expect(state.compile).toHaveBeenCalledWith(
        expect.objectContaining({ subject: 'Bonjour {{ name }}', subject_only: true })
      )
    )
  })

  it('says when the content cannot be rendered', async () => {
    state.preview.mockResolvedValue({
      html: '',
      mjml: '',
      error: { message: 'Unclosed tag', details: [] }
    })
    renderDetail()
    await screen.findByText('To ann@example.com')
    await waitFor(() => expect(state.getTemplate).toHaveBeenCalled())
    await userEvent.click(screen.getByRole('tab', { name: 'Sent content' }))
    expect(await screen.findByText("Couldn't render this message")).toBeInTheDocument()
    expect(screen.getByText('Unclosed tag')).toBeInTheDocument()
  })

  it('shows the template data and the metadata', async () => {
    renderDetail()
    await screen.findByText('To ann@example.com')
    await userEvent.click(screen.getByRole('tab', { name: 'Data' }))
    expect(screen.getByText('Template data')).toBeInTheDocument()
    expect(screen.getByText(/"name": "Ann"/)).toBeInTheDocument()
    expect(screen.getByText(/"order": 42/)).toBeInTheDocument()
  })
})

describe('MessageDetail, an email that did not leave', () => {
  const failedNow = (overrides: Partial<MessageHistory> = {}) =>
    message({
      status: 'failed',
      cause: 'provider_refused',
      status_info: '550 no such user',
      integration_id: 't',
      sent_at: undefined,
      failed_at: new Date(Date.now() - 3600_000).toISOString(),
      ...overrides
    })
  const answer = (row: MessageHistory) => state.listMessages.mockResolvedValue({ messages: [row], has_more: false })
  const sendAgain = () => screen.queryByRole('button', { name: 'Send again' })

  beforeEach(() => {
    state.permissions = { ...allRead, transactional: { read: true, write: true } }
    state.settings = {}
    state.listMessages.mockReset()
    state.relaunchMessage.mockReset()
    state.getTemplate.mockResolvedValue({ template: template() })
    state.preview.mockResolvedValue(compiled)
    state.compile.mockResolvedValue({ subject: compiled.subject, subject_preview: compiled.subject_preview })
  })

  it("says why in the provider's own words, and sends it again", async () => {
    answer(failedNow())
    state.relaunchMessage.mockResolvedValue({ message_id: 'm1', status: 'pending' })
    renderDetail()
    expect(await screen.findByRole('alert')).toHaveTextContent('550 no such user')
    fireEvent.click(sendAgain()!)
    expect(await screen.findByText('The email leaves again')).toBeInTheDocument()
    expect(state.relaunchMessage).toHaveBeenCalledWith('ws1', 'm1')
    await waitFor(() => expect(state.listMessages.mock.calls.length).toBeGreaterThan(1))
  })

  it('warns when the first try may have arrived', async () => {
    answer(failedNow())
    state.relaunchMessage.mockResolvedValue({ message_id: 'm1', status: 'pending', possible_duplicate: true })
    renderDetail()
    fireEvent.click(await screen.findByRole('button', { name: 'Send again' }))
    expect(await screen.findByText('The email leaves again. The first try may have arrived too.')).toBeInTheDocument()
  })

  it("shows the server's refusal", async () => {
    answer(failedNow())
    state.relaunchMessage.mockRejectedValue(new ApiError('This address is blocked', 409))
    renderDetail()
    fireEvent.click(await screen.findByRole('button', { name: 'Send again' }))
    expect(await screen.findByText('This address is blocked')).toBeInTheDocument()
  })

  it.each<[string, Partial<MessageHistory>]>([
    ['an email of a broadcast', { broadcast_id: 'b1' }],
    ['a failure older than a week', { failed_at: '2026-01-01T00:00:00Z' }],
    ['a skipped email', { status: 'skipped', cause: 'hard_bounce', failed_at: undefined, status_info: undefined }]
  ])('says why, and offers no new try for %s', async (_case, overrides) => {
    answer(failedNow(overrides))
    renderDetail()
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(sendAgain()).toBeNull()
  })

  it('offers no new try to a member who cannot send transactional emails', async () => {
    state.permissions = allRead
    answer(failedNow())
    renderDetail()
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(sendAgain()).toBeNull()
  })
})
