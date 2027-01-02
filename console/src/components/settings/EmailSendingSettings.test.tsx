import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen } from '@testing-library/react'
import { App } from 'antd'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { EmailSendingSettings } from './EmailSendingSettings'
import type { Integration, Workspace } from '../../services/api/types'
import { api } from '../../services/api/client'

const location = vi.hoisted(() => ({ hash: '', state: { __TSR_key: 'nav-1' } }))

// Outside a router: the page reads the hash of the URL, and the tracking save bar its blocker.
vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useLocation: ({ select }: { select: (l: typeof location) => unknown }) => select(location),
  useBlocker: () => ({ status: 'idle', proceed: undefined, reset: undefined })
}))

// The API client is the only service mocked: the DKIM list is read as the server answers it.
vi.mock('../../services/api/client', () => ({
  api: { get: vi.fn(), post: vi.fn() }
}))
vi.mock('../../services/api/webhook_registration', () => ({
  getWebhookStatus: vi.fn().mockResolvedValue({ status: { endpoints: [] } }),
  registerWebhook: vi.fn(),
  WebhookRegistrationStatus: {}
}))

i18n.loadAndActivate({ locale: 'en', messages: {} })

const postmark = {
  id: 'int_pm',
  name: 'Postmark main',
  type: 'email',
  email_provider: {
    kind: 'postmark',
    senders: [{ id: 's1', email: 'hello@acme.com', name: 'Acme', is_default: true }],
    rate_limit_per_minute: 25,
    postmark: {}
  },
  created_at: '2026-08-01T10:00:00Z',
  updated_at: '2026-08-01T10:00:00Z'
} as unknown as Integration

const workspace = {
  id: 'ws1',
  name: 'Acme',
  settings: { transactional_email_provider_id: 'int_pm', email_tracking_enabled: true },
  integrations: [postmark]
} as unknown as Workspace

const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
const page = (isOwner: boolean) => (
  <I18nProvider i18n={i18n}>
    <QueryClientProvider client={client}>
      <App>
        <EmailSendingSettings workspace={workspace} onWorkspaceUpdate={vi.fn()} isOwner={isOwner} />
      </App>
    </QueryClientProvider>
  </I18nProvider>
)
const renderPage = (isOwner = true) => {
  const result = render(page(isOwner))
  return { ...result, rerender: () => result.rerender(page(isOwner)) }
}

const scrolled = vi.fn()

describe('EmailSendingSettings', () => {
  beforeEach(() => {
    location.hash = ''
    location.state = { __TSR_key: 'nav-1' }
    scrolled.mockReset()
    Element.prototype.scrollIntoView = function (this: Element) {
      scrolled(this.id)
    }
    vi.mocked(api.get).mockReset()
    vi.mocked(api.get).mockImplementation(async (path: string) =>
      path.startsWith('/api/workspaces.sendingStatus') ? { integrations: {}, chains: {} } : { domains: [] }
    )
  })

  it('shows its four sections in order, each with the id a link can open it at', async () => {
    renderPage()

    expect(await screen.findByRole('heading', { name: 'Postmark main' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { level: 1, name: 'Email sending' })).toBeInTheDocument()
    const sections = Array.from(document.querySelectorAll('section[id]')).map((section) => section.id)
    expect(sections).toEqual(['who-sends-what', 'providers', 'dkim', 'email-tracking'])
    const headings = screen.getAllByRole('heading', { level: 2 }).map((heading) => heading.textContent)
    expect(headings).toEqual(['Who sends what', 'Providers', 'DKIM', 'Email tracking'])
  })

  it('opens at the section the URL names', async () => {
    location.hash = 'dkim'
    renderPage()

    await screen.findByRole('heading', { name: 'Postmark main' })
    expect(scrolled).toHaveBeenCalledWith('dkim')
  })

  // A second click on Manage domains reaches #dkim again with the same hash: it scrolls again.
  it('scrolls again when a new navigation names the same section', async () => {
    location.hash = 'dkim'
    const { rerender } = renderPage()
    await screen.findByRole('heading', { name: 'Postmark main' })
    expect(scrolled).toHaveBeenCalledTimes(1)

    location.state = { __TSR_key: 'nav-2' }
    rerender()

    expect(scrolled).toHaveBeenCalledTimes(2)
    expect(scrolled).toHaveBeenLastCalledWith('dkim')
  })

  it('stays at the top when the URL names no section', async () => {
    renderPage()

    await screen.findByRole('heading', { name: 'Postmark main' })
    expect(scrolled).not.toHaveBeenCalled()
  })

  it('gives a member nothing to add or save', async () => {
    renderPage(false)

    expect(await screen.findByRole('heading', { name: 'Postmark main' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Add provider' })).toBeNull()
    // The section's button, and the empty list's when there is no domain yet.
    for (const button of await screen.findAllByRole('button', { name: /Add domain/ })) expect(button).toBeDisabled()
    expect(screen.queryByRole('switch')).toBeNull()
    expect(screen.getByRole('combobox', { name: 'Transactional emails' })).toBeDisabled()
  })
})
