import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import { App, ConfigProvider } from 'antd'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { WorkspaceMember } from '../services/api/workspace'

const state = vi.hoisted(() => ({
  navigate: vi.fn(),
  section: 'general',
  workspaces: [{ id: 'ws1', name: 'Acme', settings: { timezone: 'UTC' } }] as unknown[],
  getMembers: vi.fn()
}))

// services/api/client imports the router, which imports every page.
vi.mock('../services/api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), download: vi.fn() } }))
vi.mock('@tanstack/react-router', () => ({
  useNavigate: () => state.navigate,
  useParams: () => ({ workspaceId: 'ws1', section: state.section }),
  useSearch: () => ({}),
  Link: ({ children }: { children: React.ReactNode }) => <a>{children}</a>
}))
vi.mock('../contexts/AuthContext', () => ({
  useAuth: () => ({
    user: { id: 'u1', email: 'ann@example.com' },
    workspaces: state.workspaces,
    refreshWorkspaces: vi.fn()
  })
}))
vi.mock('../services/api/workspace', () => ({ workspaceService: { getMembers: state.getMembers } }))
vi.mock('../components/settings/GeneralSettings', () => ({
  GeneralSettings: ({ isOwner }: { isOwner: boolean }) => <div>general owner={String(isOwner)}</div>
}))
vi.mock('../components/settings/WorkspaceMembers', () => ({
  WorkspaceMembers: ({
    loading,
    error,
    onMembersChange
  }: {
    loading: boolean
    error: boolean
    onMembersChange: () => void
  }) => (
    <div>
      team loading={String(loading)} error={String(error)}
      <button onClick={onMembersChange}>refetch</button>
    </div>
  )
}))
vi.mock('../components/settings/MCPSettings', () => ({
  MCPSettings: ({ isOwner, members }: { isOwner: boolean; members: WorkspaceMember[] }) => (
    <div>
      mcp owner={String(isOwner)} members={members.length}
    </div>
  )
}))
vi.mock('../components/settings/WebhooksSettings', () => ({
  WebhooksSettings: ({ canManage }: { canManage: boolean }) => <div>webhooks canManage={String(canManage)}</div>
}))

vi.mock('../components/settings/CustomFieldsConfiguration', () => ({
  CustomFieldsConfiguration: ({ target, canManage }: { target: string; canManage: boolean }) => (
    <div data-testid="custom-fields-section">
      custom fields target={target} canManage={String(canManage)}
    </div>
  )
}))

vi.mock('../components/settings/EmailSendingSettings', () => ({
  EmailSendingSettings: ({ isOwner }: { isOwner: boolean }) => <div>email sending owner={String(isOwner)}</div>
}))
vi.mock('../components/settings/AppsSettings', () => ({
  AppsSettings: ({ isOwner }: { isOwner: boolean }) => <div>apps owner={String(isOwner)}</div>
}))

import { WorkspaceSettingsPage } from './WorkspaceSettingsPage'

i18n.loadAndActivate({ locale: 'en', messages: {} })

const me = (overrides: Partial<WorkspaceMember>): WorkspaceMember => ({
  user_id: 'u1',
  workspace_id: 'ws1',
  role: 'member',
  email: 'ann@example.com',
  type: 'user',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  permissions: undefined,
  ...overrides
})

const renderPage = () =>
  render(
    <QueryClientProvider client={new QueryClient()}>
      <I18nProvider i18n={i18n}>
        <ConfigProvider>
          <App>
            <WorkspaceSettingsPage />
          </App>
        </ConfigProvider>
      </I18nProvider>
    </QueryClientProvider>
  )

describe('WorkspaceSettingsPage', () => {
  beforeEach(() => {
    state.section = 'general'
    state.workspaces = [{ id: 'ws1', name: 'Acme', settings: { timezone: 'UTC' } }]
    state.navigate.mockClear()
    state.getMembers.mockReset()
  })

  it('sends an unknown section to General', async () => {
    state.section = 'nope'
    state.getMembers.mockResolvedValue({ members: [] })
    renderPage()
    await waitFor(() =>
      expect(state.navigate).toHaveBeenCalledWith(
        expect.objectContaining({ params: { workspaceId: 'ws1', section: 'general' }, replace: true })
      )
    )
  })

  it('shows a skeleton until the workspace is known', () => {
    state.workspaces = []
    state.getMembers.mockReturnValue(new Promise(() => {}))
    renderPage()
    expect(screen.getByTestId('settings-skeleton')).toBeInTheDocument()
    expect(screen.queryByText(/general owner/)).not.toBeInTheDocument()
  })

  it('shows General as a skeleton while the members load, never the read-only view first', async () => {
    let answer: (value: { members: WorkspaceMember[] }) => void = () => {}
    state.getMembers.mockReturnValue(new Promise((resolve) => (answer = resolve)))
    renderPage()
    expect(screen.getByTestId('settings-skeleton')).toBeInTheDocument()
    expect(screen.queryByText(/general owner/)).not.toBeInTheDocument()

    answer({ members: [me({ role: 'owner' })] })
    expect(await screen.findByText('general owner=true')).toBeInTheDocument()
  })

  it('names the custom fields of the contacts, then of the companies, under one page title', async () => {
    state.section = 'custom-fields'
    state.getMembers.mockResolvedValue({ members: [me({ role: 'owner' })] })
    renderPage()
    await waitFor(() => expect(screen.getAllByTestId('custom-fields-section')).toHaveLength(2))
    expect(screen.getByRole('heading', { name: 'Custom fields', level: 1 })).toBeInTheDocument()
    expect(screen.getAllByTestId('custom-fields-section').map((section) => section.textContent)).toEqual([
      'custom fields target=contacts canManage=true',
      'custom fields target=companies canManage=true'
    ])
  })

  it('lets the owner manage webhooks', async () => {
    state.section = 'webhooks'
    state.getMembers.mockResolvedValue({ members: [me({ role: 'owner' })] })
    renderPage()
    expect(await screen.findByText('webhooks canManage=true')).toBeInTheDocument()
  })

  it('lets a member with webhook subscriptions write manage webhooks', async () => {
    state.section = 'webhooks'
    state.getMembers.mockResolvedValue({
      members: [me({ permissions: { webhook_subscriptions: { read: true, write: true } } })]
    })
    renderPage()
    expect(await screen.findByText('webhooks canManage=true')).toBeInTheDocument()
  })

  it('keeps webhooks read-only for a member without that write', async () => {
    state.section = 'webhooks'
    state.getMembers.mockResolvedValue({
      members: [me({ permissions: { webhook_subscriptions: { read: true, write: false } } })]
    })
    renderPage()
    await waitFor(() => expect(state.getMembers).toHaveBeenCalled())
    expect(await screen.findByText('webhooks canManage=false')).toBeInTheDocument()
  })

  it('opens the MCP section with the members and the owner flag', async () => {
    state.section = 'mcp'
    state.getMembers.mockResolvedValue({ members: [me({ role: 'owner' })] })
    renderPage()
    expect(await screen.findByText('mcp owner=true members=1')).toBeInTheDocument()
    expect(state.navigate).not.toHaveBeenCalled()
  })

  it('tells the team section when the members could not load', async () => {
    state.section = 'team'
    state.getMembers.mockRejectedValue(new Error('boom'))
    renderPage()
    expect(await screen.findByText('team loading=false error=true')).toBeInTheDocument()
  })

  it('treats a member as without write rights when the members could not load', async () => {
    state.getMembers.mockRejectedValue(new Error('boom'))
    renderPage()
    expect(await screen.findByText('general owner=false')).toBeInTheDocument()
  })

  it('keeps the section mounted while the members refetch', async () => {
    state.section = 'team'
    state.getMembers.mockResolvedValueOnce({ members: [me({ role: 'owner' })] })
    renderPage()
    expect(await screen.findByText('team loading=false error=false')).toBeInTheDocument()

    state.getMembers.mockReturnValueOnce(new Promise(() => {}))
    screen.getByRole('button', { name: 'refetch' }).click()

    await waitFor(() => expect(state.getMembers).toHaveBeenCalledTimes(2))
    expect(screen.getByText('team loading=false error=false')).toBeInTheDocument()
    expect(screen.queryByTestId('settings-skeleton')).not.toBeInTheDocument()
  })

  it('shows Email sending and Apps at their own URL, without redirecting', async () => {
    state.section = 'email-sending'
    state.getMembers.mockResolvedValue({ members: [me({ role: 'owner' })] })
    const { unmount } = renderPage()
    expect(await screen.findByText('email sending owner=true')).toBeInTheDocument()
    unmount()

    state.section = 'apps'
    renderPage()
    expect(await screen.findByText('apps owner=true')).toBeInTheDocument()
    expect(state.navigate).not.toHaveBeenCalled()
  })

  // Bookmarks, links in emails and the docs of earlier versions name the old sections.
  it('sends the old Domains URL to the DKIM section of Email sending, and shows it at once', async () => {
    state.section = 'domains'
    state.getMembers.mockResolvedValue({ members: [me({ role: 'owner' })] })
    renderPage()
    expect(await screen.findByText('email sending owner=true')).toBeInTheDocument()
    expect(screen.queryByText(/general owner/)).not.toBeInTheDocument()
    expect(state.navigate).toHaveBeenCalledWith({
      to: '/console/workspace/$workspaceId/settings/$section',
      params: { workspaceId: 'ws1', section: 'email-sending' },
      hash: 'dkim',
      replace: true
    })
  })

  // Its links and bookmarks were about setting up an email provider.
  it('sends the old Integrations URL to Email sending', async () => {
    state.section = 'integrations'
    state.getMembers.mockResolvedValue({ members: [me({ role: 'owner' })] })
    renderPage()
    expect(await screen.findByText('email sending owner=true')).toBeInTheDocument()
    expect(state.navigate).toHaveBeenCalledWith(
      expect.objectContaining({ params: { workspaceId: 'ws1', section: 'email-sending' }, replace: true })
    )
  })

  it('does not take a property every object has for a moved section', async () => {
    state.section = 'toString'
    state.getMembers.mockResolvedValue({ members: [me({ role: 'owner' })] })
    renderPage()
    expect(await screen.findByText('general owner=true')).toBeInTheDocument()
    expect(state.navigate).toHaveBeenCalledWith(
      expect.objectContaining({ params: { workspaceId: 'ws1', section: 'general' }, replace: true })
    )
  })
})
