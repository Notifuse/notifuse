import { describe, expect, it, vi, beforeEach } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { useSyncExternalStore, type ReactNode } from 'react'
import type { AnalyticsQuery } from '../../services/api/analytics'
import type { UserPermissions } from '../../services/api/workspace'
import type { WebAnalyticsSearch } from '../../components/web_analytics/context'
import type { InstallState } from '../../components/web_analytics/lib/installStatus'

const url = vi.hoisted(() => {
  let search: WebAnalyticsSearch = {}
  const listeners = new Set<() => void>()
  return {
    get: () => search,
    set: (next: WebAnalyticsSearch) => {
      search = next
      listeners.forEach((listener) => listener())
    },
    subscribe: (listener: () => void) => {
      listeners.add(listener)
      return () => listeners.delete(listener)
    }
  }
})

const navigate = vi.hoisted(() =>
  vi.fn((options: { search?: (previous: WebAnalyticsSearch) => WebAnalyticsSearch }) => {
    if (options.search) url.set(options.search(url.get()))
  })
)

const state = vi.hoisted(() => ({
  params: { workspaceId: 'ws1', tab: 'dashboard' } as Record<string, string>,
  permissions: {} as UserPermissions,
  /** The permissions not answered yet: null with loading, as the real hook returns them. */
  permissionsLoading: false,
  preferFull: vi.fn(),
  /** Undefined runs the real install probe. */
  install: undefined as InstallState | undefined,
  installCalls: [] as unknown[],
  query: vi.fn(),
  webAnalytics: { enabled: true } as Record<string, unknown> | undefined
}))

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useParams: () => state.params,
  useSearch: () => useSyncExternalStore(url.subscribe, url.get),
  useNavigate: () => navigate,
  Link: ({ children, to, params, className }: { children: ReactNode; to: string; params: Record<string, string>; className?: string }) => (
    <a href={to.replace('$workspaceId', params.workspaceId)} className={className}>
      {children}
    </a>
  )
}))
vi.mock('../../contexts/AuthContext', () => ({
  useAuth: () => ({
    workspaces: [
      { id: 'ws1', name: 'Acme', created_at: '2026-01-01T00:00:00Z', settings: { timezone: 'UTC', web_analytics: state.webAnalytics } },
      { id: 'demo', name: 'Demo', created_at: '2026-01-01T00:00:00Z', settings: { timezone: 'UTC', web_analytics: { enabled: true } } }
    ]
  }),
  useWorkspacePermissions: () => ({
    permissions: state.permissionsLoading ? null : state.permissions,
    loading: state.permissionsLoading
  })
}))
vi.mock('../consoleMode', () => ({
  useConsoleMode: () => ({ mode: 'mobile', phone: true, preferFull: state.preferFull, preferAuto: vi.fn() }),
  consoleModeStore: () => ({ getSnapshot: () => ({ mode: 'mobile', phone: true }) })
}))
vi.mock('../MobileDesktopOnly', () => ({
  MobileDesktopOnly: ({ onFullConsole }: { onFullConsole: () => void }) => (
    <button type="button" onClick={onFullConsole}>
      desktop only
    </button>
  )
}))
vi.mock('../../services/api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }))
vi.mock('../../services/api/analytics', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../services/api/analytics')>()),
  AnalyticsService: {
    create: (options: { cacheTTL?: number }) => ({
      query: (query: AnalyticsQuery, workspaceId: string) =>
        state.query(query, workspaceId, options.cacheTTL === 5_000 ? 'live' : 'report')
    })
  }
}))
vi.mock('../../components/web_analytics/lib/installStatus', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../components/web_analytics/lib/installStatus')>()
  return {
    ...actual,
    useInstallStatus: (options?: { checkTraffic?: boolean }) => {
      state.installCalls.push(options)
      // Called on every render, as the real hook is, so the hook order holds whichever answers.
      const real = actual.useInstallStatus(options)
      return state.install ?? real
    }
  }
})

import { PRESET_GROUPS } from '../../components/web_analytics/lib/types'
import { MobileWebAnalyticsPage } from './MobileWebAnalyticsPage'
import { MobileWebAnalyticsLivePage } from './MobileWebAnalyticsLivePage'

type Rows = Record<string, unknown>[]

/** The answer to each query, by what it asks: totals, a breakdown by one dimension, the live count. */
function answer(query: AnalyticsQuery, _workspaceId: string, client: string): { data: Rows } {
  const window = query.filters?.[0]
  const live = window?.member === 'updated_at'
  const dimension = query.dimensions[0]
  if (!dimension) {
    if (live) return { data: [{ sessions: client === 'live' ? liveCount.value : 12 }] }
    const previous = window?.values[0] !== reportStart.value
    return {
      data: [
        previous
          ? { sessions: 1000, median_duration: 60, bounce_rate: 40, median_scroll: 50 }
          : { sessions: 1200, median_duration: 75, bounce_rate: 30, median_scroll: 55 }
      ]
    }
  }
  const rows: Record<string, Rows> = {
    landing_path: [
      { landing_path: '/', sessions: 1420 },
      { landing_path: '/pricing', sessions: 710 }
    ],
    channel: [{ channel: 'Organic Search', sessions: 900 }],
    country: [{ country: 'FR', sessions: 600 }],
    device: [{ device: 'mobile', sessions: 800 }],
    city: [{ city: 'Lyon', sessions: 3 }],
    referrer_domain: [],
    channel_group: [{ channel_group: 'Organic', sessions: 4 }],
    utm_campaign: [{ utm_campaign: 'winter', sessions: 2 }]
  }
  return { data: rows[dimension] ?? [] }
}

const liveCount = { value: 7 }
const reportStart = { value: '' }

function renderPage(page: ReactNode = <MobileWebAnalyticsPage />) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={client}>{page}</QueryClientProvider>)
}

const reportQueries = () =>
  state.query.mock.calls.filter(([query]) => (query as AnalyticsQuery).filters?.[0]?.member !== 'updated_at')

beforeEach(() => {
  state.permissionsLoading = false
  url.set({})
  navigate.mockClear()
  localStorage.clear()
  state.params = { workspaceId: 'ws1', tab: 'dashboard' }
  state.permissions = { web_analytics: { read: true, write: false } } as UserPermissions
  state.preferFull.mockReset()
  state.install = 'ok'
  state.installCalls = []
  state.webAnalytics = { enabled: true }
  liveCount.value = 7
  state.query.mockReset()
  state.query.mockImplementation(async (query: AnalyticsQuery, workspaceId: string, client: string) => {
    if (!query.dimensions.length && query.filters?.[0]?.member === 'created_at' && !reportStart.value) {
      reportStart.value = String(query.filters[0].values[0])
    }
    return answer(query, workspaceId, client)
  })
  reportStart.value = ''
})

describe('MobileWebAnalyticsPage', () => {
  it('shows the four figures with their change, the top tables and the live count', async () => {
    renderPage()
    const figures = await screen.findByRole('region', { name: 'Key figures' })
    await waitFor(() => expect(within(figures).getByText('1.2K')).toBeInTheDocument())
    expect(within(figures).getByText('Sessions')).toBeInTheDocument()
    expect(within(figures).getByText('Median TimeScore')).toBeInTheDocument()
    expect(within(figures).getByText('Bounce Rate')).toBeInTheDocument()
    expect(within(figures).getByText('Median Scroll Depth')).toBeInTheDocument()
    // 1,200 against 1,000: up 20%.
    expect(within(figures).getByText('20%')).toBeInTheDocument()

    const pages = screen.getByRole('region', { name: 'Top pages' })
    await waitFor(() => expect(within(pages).getByText('/pricing')).toBeInTheDocument())
    expect(within(pages).getByText('1,420')).toBeInTheDocument()
    const bars = pages.querySelectorAll<HTMLElement>('[data-bar]')
    expect([...bars].map((bar) => bar.style.width)).toEqual(['100%', '50%'])
    expect(within(screen.getByRole('region', { name: 'Top sources' })).getByText('Organic Search')).toBeInTheDocument()
    // A country is named, not left as its code.
    await waitFor(() => expect(within(screen.getByRole('region', { name: 'Countries' })).getByText('France')).toBeInTheDocument())
    expect(within(screen.getByRole('region', { name: 'Devices' })).getByText('mobile')).toBeInTheDocument()

    const live = await screen.findByRole('link', { name: /7 live/ })
    expect(live).toHaveAttribute('href', '/console/workspace/ws1/web-analytics/live')
    expect(state.installCalls.at(-1)).toEqual({ checkTraffic: true })
  })

  it('scales every bar on the largest value, whatever the order of the rows', async () => {
    state.query.mockImplementation(async (query: AnalyticsQuery, workspaceId: string, client: string) =>
      query.dimensions[0] === 'device'
        ? { data: [{ device: 'mobile', sessions: 200 }, { device: 'desktop', sessions: 400 }] }
        : answer(query, workspaceId, client)
    )
    renderPage()
    const devices = await screen.findByRole('region', { name: 'Devices' })
    await waitFor(() => expect(within(devices).getByText('desktop')).toBeInTheDocument())
    const bars = devices.querySelectorAll<HTMLElement>('[data-bar]')
    expect([...bars].map((bar) => bar.style.width)).toEqual(['50%', '100%'])
  })

  it('asks for every table under the page filters, and no table for a goal filter it cannot apply', async () => {
    url.set({
      filters: JSON.stringify([
        { dimension: 'device', operator: 'equals', values: ['mobile'] },
        { dimension: 'goal_name', operator: 'equals', values: ['Signup'] }
      ])
    })
    renderPage()
    await screen.findByText('2 filters from the link')
    await waitFor(() => expect(reportQueries().length).toBeGreaterThan(0))
    for (const [query] of reportQueries()) {
      const members = ((query as AnalyticsQuery).filters ?? []).map((filter) => filter.member)
      expect(members).toContain('device')
      expect(members).not.toContain('goal_name')
    }
    fireEvent.click(screen.getByRole('button', { name: 'Clear filters' }))
    expect(url.get().filters).toBeUndefined()
    expect(screen.queryByRole('group', { name: 'Filters' })).not.toBeInTheDocument()
  })

  it('writes the period in the desktop parameter, and reads it back from a link', async () => {
    url.set({ period: 'previous_28_days' })
    renderPage()
    const period = await screen.findByRole('combobox', { name: 'Period' })
    expect(period).toHaveValue('previous_28_days')
    // A phone cannot pick a custom range: not offered unless the link brought one.
    expect(within(period).queryByRole('option', { name: 'Custom range' })).not.toBeInTheDocument()

    fireEvent.change(period, { target: { value: 'previous_91_days' } })
    expect(url.get().period).toBe('previous_91_days')
    expect(localStorage.getItem('web_analytics_period')).toBe('previous_91_days')
    await waitFor(() => expect(period).toHaveValue('previous_91_days'))
  })

  it('shows the period of a link even when the picker does not list it', async () => {
    url.set({ period: 'previous_30_days' })
    renderPage()
    const period = await screen.findByRole('combobox', { name: 'Period' })
    expect(period).toHaveValue('previous_30_days')
    expect(within(period).getByRole('option', { name: 'Previous 30 days' })).toHaveProperty('selected', true)
  })

  it('offers only the picker presets, without the custom range, when the link brings one of them', async () => {
    url.set({ period: 'previous_28_days' })
    renderPage()
    const period = await screen.findByRole('combobox', { name: 'Period' })
    const offered = within(period)
      .getAllByRole('option')
      .map((option) => (option as HTMLOptionElement).value)
    expect(offered).toEqual(PRESET_GROUPS.flat().filter((preset) => preset !== 'custom'))
    expect(offered).not.toContain('previous_30_days')
  })

  it('keeps a custom range a link brought', async () => {
    url.set({ period: 'custom', customStart: '2026-11-01', customEnd: '2026-11-10' })
    renderPage()
    const period = await screen.findByRole('combobox', { name: 'Period' })
    expect(period).toHaveValue('custom')
    expect(within(period).getByRole('option', { name: 'Custom range' })).toBeInTheDocument()
  })

  it.each([
    ['not_configured', "Web analytics isn't installed"],
    ['disabled', 'Web analytics is turned off'],
    ['never_received', 'No visits received yet']
  ] as const)('shows a notice in place of the page when the install is %s', async (install, title) => {
    state.install = install
    renderPage()
    expect(await screen.findByRole('heading', { name: title })).toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Key figures' })).not.toBeInTheDocument()
    expect(screen.queryByRole('combobox', { name: 'Period' })).not.toBeInTheDocument()
    // No snippet and no settings link: the settings are on a computer.
    expect(screen.queryByText(/<script/)).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /settings/i })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Open the full console' }))
    expect(state.preferFull).toHaveBeenCalledTimes(1)
  })

  it('gives each notice its own title and text', () => {
    const texts = new Set<string>()
    for (const install of ['not_configured', 'disabled', 'never_received', 'stalled'] as const) {
      state.install = install
      const { container, unmount } = renderPage()
      const notice = container.querySelector(`[data-install-state="${install}"]`)
      expect(notice).not.toBeNull()
      texts.add(notice!.textContent ?? '')
      unmount()
    }
    expect(texts.size).toBe(4)
  })

  it('shows the page under a notice it can dismiss when no visit came for a day', async () => {
    state.install = 'stalled'
    renderPage()
    const notice = await screen.findByRole('region', { name: 'No visits in the last 24 hours' })
    expect(screen.getByRole('region', { name: 'Key figures' })).toBeInTheDocument()
    fireEvent.click(within(notice).getByRole('button', { name: 'Dismiss' }))
    expect(screen.queryByRole('region', { name: 'No visits in the last 24 hours' })).not.toBeInTheDocument()
    expect(screen.getByRole('region', { name: 'Key figures' })).toBeInTheDocument()
  })

  it.each(['loading', 'ok'] as const)('shows the page when the install is %s', async (install) => {
    state.install = install
    renderPage()
    expect(await screen.findByRole('region', { name: 'Key figures' })).toBeInTheDocument()
    expect(document.querySelector('[data-install-state]')).toBeNull()
  })

  it('reads the real probe: no settings is the notice, and the demo workspace shows the page', async () => {
    state.install = undefined
    state.webAnalytics = undefined
    const { unmount } = renderPage()
    expect(await screen.findByRole('heading', { name: "Web analytics isn't installed" })).toBeInTheDocument()
    unmount()

    // The traffic probe (totals over the activity time, on the report client) finds no visit at all.
    state.query.mockImplementation(async (query: AnalyticsQuery, workspaceId: string, client: string) => {
      const probe = client === 'report' && !query.dimensions.length && query.filters?.[0]?.member === 'updated_at'
      return probe ? { data: [{ sessions: 0 }] } : answer(query, workspaceId, client)
    })
    // A workspace that collects is probed, and says so.
    state.webAnalytics = { enabled: true }
    const probed = renderPage()
    expect(await screen.findByRole('heading', { name: 'No visits received yet' })).toBeInTheDocument()
    expect(state.query.mock.calls.some(([, workspaceId]) => workspaceId === 'ws1')).toBe(true)
    probed.unmount()

    // The demo is never probed for traffic, so the same answers leave its page in place.
    state.query.mockClear()
    state.params = { workspaceId: 'demo', tab: 'dashboard' }
    renderPage()
    expect(await screen.findByRole('region', { name: 'Key figures' })).toBeInTheDocument()
    expect(document.querySelector('[data-install-state]')).toBeNull()
    const demoProbes = state.query.mock.calls.filter(
      ([query, , client]) =>
        client === 'report' && !(query as AnalyticsQuery).dimensions.length && (query as AnalyticsQuery).filters?.[0]?.member === 'updated_at'
    )
    expect(demoProbes).toHaveLength(0)
  })

  it('says when the figures cannot load, and retries', async () => {
    state.query.mockImplementation(async (query: AnalyticsQuery, workspaceId: string, client: string) => {
      if (!query.dimensions.length && query.filters?.[0]?.member === 'created_at') throw new Error('boom')
      return answer(query, workspaceId, client)
    })
    renderPage()
    expect(await screen.findByText("Couldn't load web analytics")).toBeInTheDocument()
    state.query.mockImplementation(async (query: AnalyticsQuery, workspaceId: string, client: string) =>
      answer(query, workspaceId, client)
    )
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByRole('region', { name: 'Key figures' })).toBeInTheDocument()
  })

  it.each(['explore', 'goals', 'filters', 'annotations'])('shows the computer notice on the %s section', (tab) => {
    state.params = { workspaceId: 'ws1', tab }
    renderPage()
    fireEvent.click(screen.getByRole('button', { name: 'desktop only' }))
    expect(state.preferFull).toHaveBeenCalledTimes(1)
    expect(state.query).not.toHaveBeenCalled()
  })

  it('waits for the permissions before saying there is no access, and asks nothing meanwhile', () => {
    state.permissionsLoading = true
    renderPage()
    expect(screen.getByTestId('mobile-permissions-loading')).toHaveAttribute('aria-busy', 'true')
    expect(screen.queryByText("You don't have access to web analytics")).not.toBeInTheDocument()
    expect(state.query).not.toHaveBeenCalled()
  })

  it('says when the member cannot read web analytics, and asks nothing', () => {
    state.permissions = {} as UserPermissions
    renderPage()
    expect(screen.getByText("You don't have access to web analytics")).toBeInTheDocument()
    expect(state.query).not.toHaveBeenCalled()
  })
})

describe('MobileWebAnalyticsLivePage', () => {
  beforeEach(() => {
    state.params = { workspaceId: 'ws1' }
  })

  it('shows the live count and the live tables, polled, on last activity and without comparison', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      renderPage(<MobileWebAnalyticsLivePage />)
      expect(await screen.findByText('7 live now')).toBeInTheDocument()
      const pages = screen.getByRole('region', { name: 'Top pages' })
      await waitFor(() => expect(within(pages).getByText('/pricing')).toBeInTheDocument())
      expect(within(screen.getByRole('region', { name: 'Top cities' })).getByText('Lyon')).toBeInTheDocument()
      expect(within(screen.getByRole('region', { name: 'Top referrers' })).getByText('No referrers')).toBeInTheDocument()
      expect(within(screen.getByRole('region', { name: 'Campaigns' })).getByText('winter')).toBeInTheDocument()

      // Every query reads the live window through the live client, and none asks for a comparison.
      const windows = new Set<string>()
      for (const [query, , client] of state.query.mock.calls) {
        const first = (query as AnalyticsQuery).filters?.[0]
        expect(first?.member).toBe('updated_at')
        if (!(query as AnalyticsQuery).dimensions.length) continue
        expect(client).toBe('live')
        windows.add(JSON.stringify(first?.values))
      }
      expect(windows.size).toBe(1)
      const campaign = state.query.mock.calls.find(([query]) => (query as AnalyticsQuery).dimensions[0] === 'utm_campaign')
      expect((campaign![0] as AnalyticsQuery).filters).toContainEqual({ member: 'utm_campaign', operator: 'notEquals', values: [''] })

      liveCount.value = 9
      await act(async () => {
        await vi.advanceTimersByTimeAsync(10_000)
      })
      expect(await screen.findByText('9 live now')).toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })

  it('goes back to the dashboard', async () => {
    renderPage(<MobileWebAnalyticsLivePage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Web Analytics' }))
    expect(navigate).toHaveBeenCalledWith({
      to: '/console/workspace/$workspaceId/web-analytics/$tab',
      params: { workspaceId: 'ws1', tab: 'dashboard' }
    })
  })

  it.each([
    ['not_configured', "Web analytics isn't installed"],
    ['disabled', 'Web analytics is turned off'],
    ['never_received', 'No visits received yet']
  ] as const)('follows the install state %s as the dashboard does', async (install, title) => {
    state.install = install
    renderPage(<MobileWebAnalyticsLivePage />)
    expect(await screen.findByRole('heading', { name: title })).toBeInTheDocument()
    expect(screen.queryByText(/live now/)).not.toBeInTheDocument()
  })

  it('shows the live page under the dismissible notice when stalled', async () => {
    state.install = 'stalled'
    renderPage(<MobileWebAnalyticsLivePage />)
    expect(await screen.findByRole('region', { name: 'No visits in the last 24 hours' })).toBeInTheDocument()
    expect(await screen.findByText('7 live now')).toBeInTheDocument()
  })

  it('waits for the permissions before saying there is no access', () => {
    state.permissionsLoading = true
    renderPage(<MobileWebAnalyticsLivePage />)
    expect(screen.getByTestId('mobile-permissions-loading')).toHaveAttribute('aria-busy', 'true')
    expect(screen.queryByText("You don't have access to web analytics")).not.toBeInTheDocument()
    expect(state.query).not.toHaveBeenCalled()
  })

  it('says when the member cannot read web analytics', () => {
    state.permissions = {} as UserPermissions
    renderPage(<MobileWebAnalyticsLivePage />)
    expect(screen.getByText("You don't have access to web analytics")).toBeInTheDocument()
  })
})
