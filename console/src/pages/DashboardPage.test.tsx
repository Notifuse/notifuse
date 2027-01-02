import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'

const state = vi.hoisted(() => ({
  navigate: vi.fn(),
  workspaces: [] as { id: string; name: string; settings: object }[],
  updates: {
    data: null as null | Record<string, unknown>,
    available: false,
    dismissed: false,
    ignore: () => {}
  }
}))

vi.mock('@tanstack/react-router', () => ({
  useNavigate: () => state.navigate,
  Link: ({ children, to, params, ...rest }: { children: ReactNode; to: string; params: { workspaceId: string } }) => (
    <a href={to.replace('$workspaceId', params.workspaceId)} {...rest}>
      {children}
    </a>
  )
}))
vi.mock('../contexts/AuthContext', () => ({
  useAuth: () => ({
    user: { email: 'root@example.com' },
    workspaces: state.workspaces
  })
}))
vi.mock('../services/api/auth', () => ({ isRootUser: () => true }))
vi.mock('../layouts/MainLayout', () => ({
  MainLayout: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  MainLayoutSidebar: ({
    extra,
    toolbar,
    children,
    footer
  }: {
    extra?: ReactNode
    toolbar?: ReactNode
    children: ReactNode
    footer?: ReactNode
  }) => (
    <div>
      {extra}
      {toolbar}
      {children}
      {footer}
    </div>
  )
}))
vi.mock('../components/settings/SystemSettingsDrawer', () => ({ SystemSettingsDrawer: () => null }))
vi.mock('../components/workspace/PendingInvitations', () => ({ PendingInvitations: () => null }))
vi.mock('../hooks/useUpdateCheck', () => ({ useUpdateCheck: () => state.updates }))
vi.mock('../components/updates/UpdateDrawer', () => ({ UpdateDrawer: () => null }))

import { DashboardPage } from './DashboardPage'
import { RECENT_WORKSPACES_KEY } from '../components/workspace/recentWorkspaces'

i18n.loadAndActivate({ locale: 'en', messages: {} })

const renderPage = () =>
  render(
    <I18nProvider i18n={i18n}>
      <DashboardPage />
    </I18nProvider>
  )

describe('DashboardPage (workspace selection)', () => {
  beforeEach(() => {
    state.navigate.mockReset()
    state.workspaces = [{ id: 'acme', name: 'Acme', settings: {} }]
    window.localStorage.clear()
    state.updates = { data: null, available: false, dismissed: false, ignore: () => {} }
  })

  // Requirements: PICKER-001, PICKER-008.
  it('links to each workspace of a short list, reached with Tab and without a field', async () => {
    renderPage()
    const link = screen.getByRole('link', { name: 'Acme' })
    expect(link).toHaveAttribute('href', '/console/workspace/acme')
    expect(link).toHaveTextContent('acme')
    await userEvent.tab()
    await userEvent.tab()
    expect(link).toHaveFocus()
    expect(screen.queryByRole('combobox')).toBeNull()
    expect(screen.queryByText('Recent')).toBeNull()
  })

  describe('with many workspaces', () => {
    const names = ['Zephyr Kites', 'Café Lumen', 'Nordwind Coffee', 'Lumen Optics', 'Alder & Finch', 'Blue Harbor', 'Juniper', 'Maple']
    const field = () => screen.getByRole('combobox', { name: 'Search workspaces' })
    const options = () => screen.getAllByRole('option').map((option) => option.getAttribute('aria-label'))
    const marked = () => screen.getByRole('option', { selected: true })
    const opened = (id: string) => ({ to: '/console/workspace/$workspaceId', params: { workspaceId: id } })

    beforeEach(() => {
      state.workspaces = names.map((name, index) => ({ id: `ws${index}`, name, settings: {} }))
    })

    // Requirements: PICKER-002, PICKER-003, PICKER-005.
    it('shows the workspaces opened last, then all of them by name', () => {
      window.localStorage.setItem(RECENT_WORKSPACES_KEY, JSON.stringify(['ws2', 'deleted', 'ws0', 'ws5', 'ws6']))
      renderPage()
      const recent = within(screen.getByRole('group', { name: 'Recent' })).getAllByRole('option')
      expect(recent.map((option) => option.getAttribute('aria-label'))).toEqual(['Nordwind Coffee', 'Zephyr Kites', 'Blue Harbor'])
      const all = within(screen.getByRole('group', { name: 'All workspaces' })).getAllByRole('option')
      expect(all.map((option) => option.getAttribute('aria-label'))).toEqual([...names].sort((a, b) => a.localeCompare(b, 'en')))
      expect(field()).toHaveAttribute('aria-activedescendant', marked().id)
    })

    // Requirements: PICKER-006.
    it('opens the workspace opened last with Enter, and none before a first visit', async () => {
      const { unmount } = renderPage()
      expect(field()).toHaveFocus()
      await userEvent.keyboard('{Enter}')
      expect(state.navigate).not.toHaveBeenCalled()
      expect(screen.queryByRole('option', { selected: true })).toBeNull()
      unmount()

      window.localStorage.setItem(RECENT_WORKSPACES_KEY, JSON.stringify(['ws2']))
      renderPage()
      await userEvent.keyboard('{Enter}')
      expect(state.navigate).toHaveBeenCalledWith(opened('ws2'))
    })

    // Requirements: PICKER-004, PICKER-006.
    it('searches by name or ID, and the arrows choose what Enter opens', async () => {
      renderPage()
      await userEvent.keyboard('LUMEN')
      expect(options()).toEqual(['Lumen Optics', 'Café Lumen'])
      expect(screen.getByRole('status')).toHaveTextContent('2 results')
      await userEvent.keyboard('{ArrowDown}{ArrowDown}')
      expect(marked()).toHaveAccessibleName('Café Lumen')
      await userEvent.keyboard('{ArrowUp}{ArrowDown}{Enter}')
      expect(state.navigate).toHaveBeenCalledWith(opened('ws1'))

      await userEvent.clear(field())
      await userEvent.type(field(), 'ws4')
      expect(options()).toEqual(['Alder & Finch'])
      await userEvent.keyboard('{Escape}')
      expect(field()).toHaveValue('')
      expect(options()).toHaveLength(names.length)
    })

    it('marks the row under the pointer, and a new search starts from its first result', async () => {
      renderPage()
      const maple = screen.getByRole('option', { name: 'Maple' })
      // Rows that scroll under a still pointer send a move too, in Safari
      fireEvent.mouseMove(maple, { clientX: 5, clientY: 5 })
      fireEvent.mouseMove(maple, { clientX: 5, clientY: 5 })
      expect(screen.queryByRole('option', { selected: true })).toBeNull()
      fireEvent.mouseMove(maple, { clientX: 5, clientY: 6 })
      expect(marked()).toHaveAccessibleName('Maple')
      await userEvent.type(field(), 'e')
      expect(screen.getAllByRole('option')[0]).toHaveAttribute('aria-selected', 'true')
    })

    it.each([{ isComposing: true }, { keyCode: 229 }])('leaves the keys of an input method alone (%o)', (key) => {
      renderPage()
      fireEvent.change(field(), { target: { value: 'lumen' } })
      fireEvent.keyDown(field(), { key: 'Enter', ...key })
      expect(state.navigate).not.toHaveBeenCalled()
    })

    // Requirements: PICKER-007.
    it('says when nothing matches, and clears the search', async () => {
      renderPage()
      await userEvent.type(field(), ' nordstar ')
      expect(screen.getByText('No workspace matches “nordstar”')).toBeInTheDocument()
      expect(screen.queryByRole('option')).toBeNull()
      await userEvent.keyboard('{ArrowDown}{Enter}')
      expect(state.navigate).not.toHaveBeenCalled()
      await userEvent.click(screen.getByRole('button', { name: 'Clear search' }))
      expect(options()).toHaveLength(names.length)
      expect(field()).toHaveFocus()
    })
  })

  it('names the button that creates a workspace', () => {
    renderPage()
    fireEvent.click(screen.getByRole('button', { name: 'New workspace' }))
    expect(state.navigate).toHaveBeenCalledWith({ to: '/console/workspace/create' })
  })

  describe('update announcement', () => {
    const data = {
      current: '42.0',
      latest: '44.0',
      update_available: true,
      behind: 2,
      security: false,
      upgrade_url: 'https://docs.notifuse.com/self-hosting/installation',
      releases: []
    }

    it('shows no card when there is nothing to announce, but still the version', () => {
      renderPage()
      expect(screen.queryByText(/is available/)).not.toBeInTheDocument()
      expect(screen.getByText(/^Notifuse v/)).toBeInTheDocument()
    })

    it('shows the card after the workspaces', () => {
      state.updates = { data, available: true, dismissed: false, ignore: () => {} }
      renderPage()
      const workspace = screen.getByRole('link', { name: 'Acme' })
      const card = screen.getByText('Notifuse 44.0 is available')
      expect(workspace.compareDocumentPosition(card) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    })

    it('replaces the card with a link in the footer once dismissed', () => {
      state.updates = { data, available: true, dismissed: true, ignore: () => {} }
      renderPage()
      expect(screen.queryByText('Notifuse 44.0 is available')).not.toBeInTheDocument()
      expect(screen.getByRole('button', { name: '44.0 available' })).toBeInTheDocument()
    })
  })
})
