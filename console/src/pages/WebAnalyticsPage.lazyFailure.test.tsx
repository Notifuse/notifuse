import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import type { ReactNode } from 'react'

const { params, context, stub } = vi.hoisted(() => ({
  // Every section and control is a marker: this suite checks where the page puts them.
  stub: (name: string) => () => <div data-testid={name} />,
  params: { workspaceId: 'ws1', tab: 'dashboard' },
  context: {
    settings: { enabled: true } as { enabled: boolean } | null,
    dimensions: [] as string[],
    setDimensions: vi.fn(),
    workspace: null as { id: string } | null
  }
}))

vi.mock('@tanstack/react-router', () => ({ useParams: () => params }))

vi.mock('../components/web_analytics/context', () => ({
  WEB_ANALYTICS_TABS: ['dashboard', 'explore', 'goals', 'filters', 'annotations'],
  WebAnalyticsProvider: ({ children }: { children: ReactNode }) => <>{children}</>
}))
vi.mock('../components/web_analytics/useWebAnalytics', () => ({ useWebAnalytics: () => context }))
vi.mock('../components/web_analytics/InstallOverlay', () => ({
  WebAnalyticsGate: ({ children }: { children: ReactNode }) => <div data-testid="gate">{children}</div>
}))

vi.mock('../components/web_analytics/toolbar', () => ({
  DateRangePicker: stub('date-range'),
  ComparisonPicker: stub('comparison')
}))
vi.mock('../components/web_analytics/explore/CsvExportModal', () => ({ CsvExportModal: () => null }))
vi.mock('../components/web_analytics/explore/DimensionSelector', () => ({ DimensionSelector: stub('dimensions') }))
vi.mock('../components/web_analytics/explore/MinSessionsInput', () => ({ MinSessionsInput: stub('min-sessions') }))
vi.mock('../components/web_analytics/FilterBuilder', () => ({ FilterBuilder: stub('filter-builder') }))
vi.mock('../components/web_analytics/tabs/DashboardTab', () => ({ DashboardTab: stub('dashboard-tab') }))
vi.mock('../components/web_analytics/tabs/FiltersTab', () => ({ FiltersTab: stub('filters-tab') }))
// A deploy replaced the build: the Explore tab and the assistant can no longer be fetched.
vi.mock('../components/web_analytics/tabs/ExploreTab', () => {
  throw new Error('Failed to fetch dynamically imported module')
})
vi.mock('../components/web_analytics/tabs/GoalsTab', () => ({ GoalsTab: stub('goals-tab') }))
vi.mock('../components/web_analytics/tabs/AnnotationsTab', () => ({ AnnotationsTab: stub('annotations-tab') }))
vi.mock('../components/web_analytics/WebAnalyticsAIAssistant', () => {
  throw new Error('Failed to fetch dynamically imported module')
})
vi.mock('../components/web_analytics/LiveButton', () => ({ LiveButton: stub('live-button') }))

import { WebAnalyticsPage } from './WebAnalyticsPage'

afterEach(() => {
  vi.restoreAllMocks()
})

describe('WebAnalyticsPage when a part that loads on demand cannot load', () => {
  it('keeps the page and its toolbar, and says the tab could not load', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    params.tab = 'explore'
    context.dimensions = ['device']
    render(<WebAnalyticsPage />)
    expect(await screen.findByText('This part could not load')).toBeInTheDocument()
    expect(screen.getByTestId('filter-builder')).toBeInTheDocument()
    expect(screen.getByTestId('dimensions')).toBeInTheDocument()
  })

  it('shows the next tab once the person moves on', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    params.tab = 'explore'
    const { rerender } = render(<WebAnalyticsPage />)
    await screen.findByText('This part could not load')
    params.tab = 'goals'
    rerender(<WebAnalyticsPage />)
    expect(await screen.findByTestId('goals-tab')).toBeInTheDocument()
    expect(screen.queryByText('This part could not load')).toBeNull()
  })

  it('leaves the dashboard on screen when the assistant cannot load', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    params.tab = 'dashboard'
    context.workspace = { id: 'ws1' }
    render(<WebAnalyticsPage />)
    expect(await screen.findByTestId('dashboard-tab')).toBeInTheDocument()
    // Give the assistant's import time to fail.
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(screen.getByTestId('dashboard-tab')).toBeInTheDocument()
    expect(screen.queryByText('This part could not load')).toBeNull()
  })
})
