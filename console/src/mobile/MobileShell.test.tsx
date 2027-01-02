import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import type { UserPermissions } from '../services/api/types'
import type { Workspace } from '../services/api/workspace'
import { MobileShell, type MobileShellProps } from './MobileShell'

function fill(to: string, params: Record<string, string>): string {
  return Object.entries(params).reduce((href, [key, value]) => href.replace('$' + key, value), to)
}

vi.mock('@tanstack/react-router', () => ({
  Link: ({
    children,
    to,
    params,
    className,
    onClick,
    'aria-current': current,
    'aria-label': label,
    'data-plain-link': plain
  }: {
    children: ReactNode
    to: string
    params: Record<string, string>
    className?: string
    onClick?: () => void
    'aria-current'?: 'page'
    'aria-label'?: string
    'data-plain-link'?: string
  }) => (
    <a
      data-plain-link={plain}
      aria-label={label}
      href={fill(to, params)}
      className={className}
      onClick={(event) => {
        event.preventDefault()
        onClick?.()
      }}
      aria-current={current}
    >
      {children}
    </a>
  )
}))

const changeLanguage = vi.hoisted(() => vi.fn())
// The real module saves the language through the API client, which pulls the router and every page.
vi.mock('../i18n/languages', () => ({
  LANGUAGES: [
    { locale: 'en', name: 'English' },
    { locale: 'fr', name: 'Français' }
  ],
  changeLanguage
}))
vi.mock('../contexts/LocaleContext', () => ({
  useLocale: () => ({ locale: 'en', setLocale: vi.fn() })
}))

const workspace = (id: string, name: string) => ({ id, name, settings: {} }) as Workspace

function renderShell(overrides: Partial<MobileShellProps> = {}) {
  const props: MobileShellProps = {
    workspaces: [workspace('ws1', 'Acme Shop'), workspace('ws2', 'Acme Stores')],
    workspaceId: 'ws1',
    onSelectWorkspace: vi.fn(),
    user: { email: 'you@example.com' },
    onSignout: vi.fn(),
    onFullConsole: vi.fn(),
    hasAccess: () => true,
    canOpenLogs: true,
    loadingPermissions: false,
    currentPath: '/console/workspace/ws1',
    children: <p>page content</p>,
    ...overrides
  }
  render(<MobileShell {...props} />)
  return props
}

const bar = () => screen.getByRole('navigation', { name: 'Main navigation' })

describe('MobileShell', () => {
  it('renders the page between its two bars', () => {
    renderShell()
    expect(screen.getByText('page content')).toBeInTheDocument()
    expect(
      within(bar())
        .getAllByRole('link')
        .map((link) => link.textContent)
    ).toEqual(['Dashboard', 'Broadcasts', 'Contacts', 'Analytics'])
    expect(within(bar()).getByRole('button', { name: 'More' })).toBeInTheDocument()
  })

  it('shows a short label for web analytics in the bar and keeps its full name for screen readers', () => {
    renderShell()
    const link = within(bar()).getByRole('link', { name: 'Web Analytics' })
    expect(link).toHaveTextContent(/^Analytics$/)
    expect(within(bar()).getByRole('link', { name: 'Dashboard' })).not.toHaveAttribute('aria-label')
  })

  it('colours its home-made buttons by their classes', () => {
    renderShell()
    expect(within(bar()).getByRole('button', { name: 'More' })).toHaveAttribute('data-unreset')
  })

  it('colours the entries by their classes, not as links', () => {
    renderShell()
    for (const link of within(bar()).getAllByRole('link')) expect(link).toHaveAttribute('data-plain-link')
  })

  it('links each bar entry to its page', () => {
    renderShell()
    const href = (name: string) => within(bar()).getByRole('link', { name }).getAttribute('href')
    expect(href('Dashboard')).toBe('/console/workspace/ws1')
    expect(href('Broadcasts')).toBe('/console/workspace/ws1/broadcasts')
    expect(href('Contacts')).toBe('/console/workspace/ws1/contacts')
    expect(href('Web Analytics')).toBe('/console/workspace/ws1/web-analytics/dashboard')
  })

  const denied: [keyof UserPermissions, string][] = [
    ['message_history', 'Dashboard'],
    ['broadcasts', 'Broadcasts'],
    ['web_analytics', 'Web Analytics']
  ]
  it.each(denied)('hides the bar entry without %s', (resource, name) => {
    renderShell({ hasAccess: (granted) => granted !== resource })
    expect(within(bar()).queryByRole('link', { name })).toBeNull()
  })

  it('hides Contacts only without both contacts and lists', () => {
    renderShell({ hasAccess: (granted) => granted !== 'contacts' })
    expect(within(bar()).getByRole('link', { name: 'Contacts' })).toBeInTheDocument()
  })

  it('hides Contacts without contacts and lists', () => {
    renderShell({ hasAccess: (granted) => granted !== 'contacts' && granted !== 'lists' })
    expect(within(bar()).queryByRole('link', { name: 'Contacts' })).toBeNull()
  })

  it('shows no entry while the rights load', () => {
    renderShell({ loadingPermissions: true })
    expect(within(bar()).queryAllByRole('link')).toEqual([])
    expect(within(bar()).queryByRole('button')).toBeNull()
  })

  const current: [string, string | null][] = [
    ['/console/workspace/ws1', 'Dashboard'],
    ['/console/workspace/ws1/broadcasts', 'Broadcasts'],
    ['/console/workspace/ws1/contacts', 'Contacts'],
    ['/console/workspace/ws1/web-analytics', 'Web Analytics'],
    ['/console/workspace/ws1/web-analytics/dashboard', 'Web Analytics'],
    ['/console/workspace/ws1/web-analytics/live', 'Web Analytics'],
    ['/console/workspace/ws1/web-analytics/explore', 'Web Analytics'],
    ['/console/workspace/ws1/settings/web-analytics', null],
    ['/console/workspace/ws1/automations', 'More'],
    ['/console/workspace/ws1/transactional-notifications', 'More'],
    ['/console/workspace/ws1/logs', 'More'],
    ['/console/workspace/ws1/templates', null]
  ]
  it.each(current)('on %s marks %s as current', (currentPath, name) => {
    renderShell({ currentPath })
    const marked = [...within(bar()).queryAllByRole('link'), ...within(bar()).queryAllByRole('button')]
      .filter((element) => element.getAttribute('aria-current') === 'page')
      .map((element) => element.getAttribute('aria-label') ?? element.textContent)
    expect(marked).toEqual(name ? [name] : [])
  })

  it('opens More with the entries the member may open', async () => {
    renderShell({ hasAccess: (granted) => granted !== 'transactional' })
    await userEvent.click(within(bar()).getByRole('button', { name: 'More' }))
    const sheet = screen.getByRole('dialog', { name: 'More' })
    expect(
      within(sheet)
        .getAllByRole('link')
        .map((link) => link.textContent)
    ).toEqual(['Automations', 'Logs'])
    expect(within(sheet).getByRole('link', { name: 'Logs' })).toHaveAttribute('href', '/console/workspace/ws1/logs')
    expect(within(sheet).getByRole('link', { name: 'Automations' })).toHaveAttribute(
      'href',
      '/console/workspace/ws1/automations'
    )
  })

  it('links Transactional to its page in More', async () => {
    renderShell()
    await userEvent.click(within(bar()).getByRole('button', { name: 'More' }))
    expect(screen.getByRole('link', { name: 'Transactional' })).toHaveAttribute(
      'href',
      '/console/workspace/ws1/transactional-notifications'
    )
  })

  it('drops More when none of its entries is allowed', () => {
    renderShell({
      hasAccess: (granted) => granted !== 'automations' && granted !== 'transactional',
      canOpenLogs: false
    })
    expect(within(bar()).queryByRole('button', { name: 'More' })).toBeNull()
  })

  it('closes a sheet with its close button', async () => {
    renderShell()
    await userEvent.click(within(bar()).getByRole('button', { name: 'More' }))
    await userEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('closes a sheet with Escape', async () => {
    renderShell()
    await userEvent.click(within(bar()).getByRole('button', { name: 'More' }))
    await userEvent.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('closes More when an entry is followed', async () => {
    renderShell()
    await userEvent.click(within(bar()).getByRole('button', { name: 'More' }))
    await userEvent.click(screen.getByRole('link', { name: 'Logs' }))
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('lists the workspaces without a way to create one, even for root', async () => {
    const props = renderShell({ user: { email: 'root@example.com' } })
    await userEvent.click(screen.getByRole('button', { name: 'Switch workspace' }))
    const sheet = screen.getByRole('dialog', { name: 'Workspaces' })
    const rows = within(sheet)
      .getAllByRole('button')
      .filter((button) => button.getAttribute('aria-label') !== 'Close')
    expect(rows).toHaveLength(2)
    expect(rows[0]).toHaveAccessibleName('Acme Shop Current workspace')
    expect(rows[1]).toHaveAccessibleName('Acme Stores')
    expect(within(sheet).getByRole('button', { name: /Acme Shop/ })).toHaveAttribute('aria-current', 'page')
    expect(within(sheet).queryByRole('button', { name: /new workspace/i })).toBeNull()
    expect(within(sheet).queryByRole('link')).toBeNull()
    await userEvent.click(within(sheet).getByRole('button', { name: /Acme Stores/ }))
    expect(props.onSelectWorkspace).toHaveBeenCalledWith('ws2')
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  // Requirements: PICKER-001, PICKER-002, PICKER-004, PICKER-010.
  it('searches a long list of workspaces, without taking the focus for it', async () => {
    const many = ['Zephyr', 'Acme', 'Beta', 'Café Lumen', 'Delta', 'Gamma', 'Kappa', 'Omega'].map((name, index) =>
      workspace(`ws${index + 1}`, name)
    )
    const props = renderShell({ workspaces: many })
    await userEvent.click(screen.getByRole('button', { name: 'Switch workspace' }))
    const sheet = screen.getByRole('dialog', { name: 'Workspaces' })
    const field = within(sheet).getByRole('searchbox', { name: 'Search by name or ID' })
    expect(field).not.toHaveFocus()
    expect(within(sheet).getByText('All workspaces').parentElement).toHaveTextContent('8')
    await userEvent.type(field, 'cafe')
    expect(within(sheet).getByRole('status')).toHaveTextContent('1 result')
    await userEvent.type(field, '{Enter}')
    expect(props.onSelectWorkspace).toHaveBeenCalledWith('ws4')
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  // Requirements: PICKER-007.
  it('says when no workspace matches', async () => {
    renderShell({ workspaces: Array.from({ length: 8 }, (_, index) => workspace(`ws${index}`, `Shop ${index}`)) })
    await userEvent.click(screen.getByRole('button', { name: 'Switch workspace' }))
    await userEvent.type(screen.getByRole('searchbox'), 'zzz')
    expect(screen.getByText('No workspace matches “zzz”')).toBeInTheDocument()
  })

  it('switches to the full console from the account menu', async () => {
    const props = renderShell()
    await userEvent.click(screen.getByRole('button', { name: 'Account menu' }))
    const sheet = screen.getByRole('dialog', { name: 'Your account' })
    expect(within(sheet).getByText('you@example.com')).toBeInTheDocument()
    await userEvent.click(within(sheet).getByRole('button', { name: /Full console/ }))
    expect(props.onFullConsole).toHaveBeenCalledTimes(1)
  })

  // VoiceOver has no backdrop to tap: every sheet has a button that closes it.
  it('closes the account menu from its own button', async () => {
    renderShell()
    await userEvent.click(screen.getByRole('button', { name: 'Account menu' }))
    const sheet = screen.getByRole('dialog', { name: 'Your account' })
    await userEvent.click(within(sheet).getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('dialog', { name: 'Your account' })).toBeNull()
  })

  it('signs out from the account menu', async () => {
    const props = renderShell()
    await userEvent.click(screen.getByRole('button', { name: 'Account menu' }))
    await userEvent.click(screen.getByRole('button', { name: 'Sign out' }))
    expect(props.onSignout).toHaveBeenCalledTimes(1)
  })

  it('changes the language from the account menu', async () => {
    renderShell()
    await userEvent.click(screen.getByRole('button', { name: 'Account menu' }))
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Language' }), 'fr')
    expect(changeLanguage).toHaveBeenCalledWith(expect.any(Function), 'fr')
  })

  it('keeps the bars and the page clear of the notch and the home indicator', () => {
    // jsdom drops a max() that holds an env(), so these two are read as they are set.
    const style = Object.getPrototypeOf(document.createElement('div').style)
    const paddingTop = vi.spyOn(style, 'paddingTop', 'set')
    const paddingBottom = vi.spyOn(style, 'paddingBottom', 'set')
    const lastSet = (setter: typeof paddingTop, element: HTMLElement) =>
      setter.mock.calls.filter((_, call) => setter.mock.contexts[call] === element.style).at(-1)?.[0]
    renderShell()
    const header = screen.getByRole('banner')
    const main = screen.getByRole('main')
    for (const element of [header, main, bar()]) {
      expect(element.style.paddingLeft).toContain('safe-area-inset-left')
      expect(element.style.paddingRight).toContain('safe-area-inset-right')
    }
    expect(lastSet(paddingTop, header)).toContain('safe-area-inset-top')
    expect(lastSet(paddingBottom, bar())).toContain('safe-area-inset-bottom')
  })

  it('keeps More for Logs alone, opened through webhooks or audit rights', async () => {
    renderShell({ hasAccess: (granted) => granted !== 'automations' && granted !== 'transactional' && granted !== 'message_history' })
    await userEvent.click(within(bar()).getByRole('button', { name: 'More' }))
    expect(
      within(screen.getByRole('dialog', { name: 'More' }))
        .getAllByRole('link')
        .map((link) => link.textContent)
    ).toEqual(['Logs'])
  })

  it('keeps the top bar under the licence banner', () => {
    renderShell()
    expect(screen.getByRole('banner').style.top).toContain('--license-banner-height')
  })
})
