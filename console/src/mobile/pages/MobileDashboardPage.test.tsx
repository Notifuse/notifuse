import { describe, expect, it, vi, beforeEach } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { StoredPermissions } from '../../services/api/permissions'
import type { DashboardPeriods } from '../../components/analytics/dashboardPeriods'

const state = vi.hoisted(() => ({
  search: {} as Record<string, unknown>,
  permissions: null as StoredPermissions | null,
  loading: false,
  navigate: vi.fn(),
  seriesError: false,
  latestAt: '2026-01-01T00:00:00Z' as string | null | undefined,
  hasWorkspace: true,
  props: {} as Record<string, Record<string, unknown>>
}))
const seen = (name: string, props: Record<string, unknown>) => {
  state.props[name] = props
}

vi.mock('@tanstack/react-router', () => ({
  useParams: () => ({ workspaceId: 'ws1' }),
  useSearch: () => state.search,
  useNavigate: () => state.navigate,
  Navigate: ({ to, params }: { to: string; params: Record<string, string> }) => (
    <div data-testid="redirect">{to.replace('$workspaceId', params.workspaceId)}</div>
  )
}))
vi.mock('../../contexts/AuthContext', () => ({
  useAuth: () => ({
    user: { id: 'u1', email: 'you@acme.com' },
    workspaces: state.hasWorkspace ? [{ id: 'ws1', name: 'Acme', settings: { timezone: 'Europe/Paris' } }] : []
  }),
  useWorkspacePermissions: () => ({ permissions: state.permissions, role: 'member', loading: state.loading })
}))
vi.mock('../../components/analytics/useLatestMessage', () => ({
  useLatestMessage: () => ({ latestAt: state.latestAt, isError: false })
}))
vi.mock('../../components/analytics/useOriginSeries', () => ({
  useOriginSeries: () => ({ isError: state.seriesError, refetch: vi.fn(), totals: undefined })
}))
vi.mock('../../components/analytics/DashboardKpis', () => ({
  DashboardKpis: (props: { periods: DashboardPeriods }) => {
    seen('kpis', props)
    return <div data-testid="kpis" />
  }
}))
vi.mock('../../components/analytics/RecentFailures', () => ({
  RecentFailures: (props: Record<string, unknown>) => {
    seen('failures', props)
    return <div data-testid="failures" />
  }
}))
vi.mock('../../components/analytics/SendingCard', () => ({
  SendingCard: (props: Record<string, unknown>) => {
    seen('sending', props)
    return <div data-testid="sending" />
  }
}))
vi.mock('../../components/analytics/UpcomingSends', () => ({
  UpcomingSends: (props: Record<string, unknown>) => {
    seen('upcoming', props)
    return <div data-testid="upcoming" />
  }
}))

import { MobileDashboardPage } from './MobileDashboardPage'

const all = { read: true, write: true }
const readOnly = { read: true, write: false }

beforeEach(() => {
  state.search = {}
  state.permissions = { message_history: readOnly, broadcasts: all, lists: all, contacts: all, workspace: all }
  state.loading = false
  state.navigate.mockReset()
  state.seriesError = false
  state.latestAt = '2026-01-01T00:00:00Z'
  state.hasWorkspace = true
  state.props = {}
})

describe('MobileDashboardPage', () => {
  it('shows the KPIs on two columns, the sending state, the recent failures and the upcoming sends', () => {
    render(<MobileDashboardPage />)
    expect(screen.getByRole('heading', { level: 1, name: 'Dashboard' })).toBeInTheDocument()
    for (const block of ['kpis', 'sending', 'failures', 'upcoming']) {
      expect(screen.getByTestId(block)).toBeInTheDocument()
    }
    expect(state.props.kpis.maxColumns).toBe(2)
    expect((state.props.kpis.periods as DashboardPeriods).days).toBe(30)
  })

  it('turns off the sending and upcoming configure links and the new broadcast button', () => {
    render(<MobileDashboardPage />)
    expect(state.props.sending.canConfigure).toBe(false)
    expect(state.props.upcoming.canCreate).toBe(false)
    expect(state.props.upcoming.canConfigure).toBe(false)
    const buttons = screen.getAllByRole('button').map((button) => button.textContent)
    expect(buttons).toEqual(['7 days', '30 days'])
  })

  it('leaves out the upcoming sends without the broadcasts right', () => {
    state.permissions = { message_history: readOnly }
    render(<MobileDashboardPage />)
    expect(screen.queryByTestId('upcoming')).toBeNull()
  })

  it('switches the period through the same search parameter as the desktop', async () => {
    render(<MobileDashboardPage />)
    expect(screen.getByRole('button', { name: '30 days' })).toHaveAttribute('aria-pressed', 'true')
    await userEvent.click(screen.getByRole('button', { name: '7 days' }))
    const [options] = state.navigate.mock.calls.at(-1) as [
      { search: (previous: Record<string, unknown>) => Record<string, unknown> }
    ]
    expect(options.search({ metric: 'opens' })).toEqual({ metric: 'opens', period: '7d' })
  })

  it('writes no period for the default, as the desktop does', async () => {
    state.search = { period: '7d' }
    render(<MobileDashboardPage />)
    await userEvent.click(screen.getByRole('button', { name: '30 days' }))
    const [options] = state.navigate.mock.calls.at(-1) as [
      { search: (previous: Record<string, unknown>) => Record<string, unknown> }
    ]
    expect(options.search({ period: '7d' })).toEqual({ period: undefined })
  })

  it('keeps a 90-day period from a desktop link visible', () => {
    state.search = { period: '90d' }
    render(<MobileDashboardPage />)
    expect(screen.getByRole('button', { name: '90 days' })).toHaveAttribute('aria-pressed', 'true')
    expect((state.props.kpis.periods as DashboardPeriods).days).toBe(90)
  })

  it.each([
    ['this_month', 'This month'],
    ['previous_month', 'Previous month']
  ])('keeps the %s period of a desktop link visible', (period, name) => {
    state.search = { period }
    render(<MobileDashboardPage />)
    expect(screen.getByRole('button', { name })).toHaveAttribute('aria-pressed', 'true')
  })

  it('shows skeletons while the rights load', () => {
    state.loading = true
    state.permissions = null
    render(<MobileDashboardPage />)
    expect(screen.getByTestId('mobile-dashboard-loading')).toHaveAttribute('aria-busy', 'true')
    expect(screen.queryByTestId('kpis')).toBeNull()
  })

  it('passes a failed series to the KPIs, which offer to retry', () => {
    state.seriesError = true
    render(<MobileDashboardPage />)
    expect(state.props.kpis.seriesError).toBe(true)
  })

  it('sends a member who cannot read the dashboard where the desktop sends them', () => {
    state.permissions = { message_history: { read: false, write: true }, broadcasts: readOnly }
    render(<MobileDashboardPage />)
    expect(screen.getByTestId('redirect')).toHaveTextContent('/console/workspace/ws1/broadcasts')
  })

  it('says when the workspace cannot be found', () => {
    state.hasWorkspace = false
    render(<MobileDashboardPage />)
    expect(screen.getByText('Workspace not found')).toBeInTheDocument()
  })

  it('hides the period before the first send', () => {
    state.latestAt = null
    render(<MobileDashboardPage />)
    expect(screen.queryByRole('group', { name: 'Period' })).toBeNull()
  })
})
