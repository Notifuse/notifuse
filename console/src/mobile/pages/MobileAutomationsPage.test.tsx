import { describe, expect, it, vi, beforeEach } from 'vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { I18nProvider } from '@lingui/react'
import { i18n } from '@lingui/core'
import { useSyncExternalStore } from 'react'
import type { AutomationsSearch } from '../../router'
import type { Automation, AutomationNode, AutomationStatus, NodeStats, NodeType } from '../../services/api/automation'
import type { UserPermissions } from '../../services/api/workspace'

const url = vi.hoisted(() => {
  let search: AutomationsSearch = {}
  const listeners = new Set<() => void>()
  return {
    get: () => search,
    set: (next: AutomationsSearch) => {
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
  vi.fn((options: { search?: (previous: AutomationsSearch) => AutomationsSearch }) => {
    if (options.search) url.set(options.search(url.get()))
  })
)

const state = vi.hoisted(() => ({
  listAutomations: vi.fn(),
  listSegments: vi.fn(),
  listLists: vi.fn(),
  nodeStatsArgs: [] as Record<string, unknown>[],
  nodeStats: undefined as Record<string, NodeStats> | undefined,
  permissions: {} as UserPermissions,
  /** The permissions not answered yet: null with loading, as the real hook returns them. */
  permissionsLoading: false,
  preferFull: vi.fn()
}))

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useParams: () => ({ workspaceId: 'ws1' }),
  useSearch: () => useSyncExternalStore(url.subscribe, url.get),
  useNavigate: () => navigate
}))
vi.mock('../../contexts/AuthContext', () => ({
  useAuth: () => ({ workspaces: [{ id: 'ws1', name: 'Acme', settings: { timezone: 'UTC' } }] }),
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
vi.mock('../readApi', () => ({
  listAutomations: (...args: unknown[]) => state.listAutomations(...args),
  listSegments: (...args: unknown[]) => state.listSegments(...args)
}))
vi.mock('../../components/contacts/useContactsLookups', () => ({
  useListsQuery: (_ws: string, enabled = true) => ({
    data: enabled ? { lists: [{ id: 'l1', name: 'Loyal customers' }] } : undefined
  })
}))
vi.mock('../../components/automations/useNodeStats', () => ({
  useNodeStats: (args: Record<string, unknown>) => {
    state.nodeStatsArgs.push(args)
    return { data: state.nodeStats ? { nodes: state.nodeStats } : undefined, isLoading: false, isError: false }
  }
}))

import { MobileAutomationsPage } from './MobileAutomationsPage'
import { automationStatusLabel } from '../automations/automationSteps'

const node = (id: string, type: NodeType, config: Record<string, unknown> = {}, next?: string): AutomationNode => ({
  id,
  automation_id: 'a1',
  type,
  config,
  next_node_id: next,
  position: { x: 0, y: 0 },
  created_at: '2026-01-01T00:00:00Z'
})

const welcome = (overrides: Partial<Automation> = {}): Automation =>
  ({
    id: 'a1',
    workspace_id: 'ws1',
    name: 'Welcome',
    status: 'live',
    list_id: 'l1',
    trigger: { event_kind: 'list.subscribed', list_id: 'l1', frequency: 'once' },
    root_node_id: 'n0',
    nodes: [
      node('n0', 'trigger', {}, 'n1'),
      node('n1', 'email', { template_id: 't1', description: 'Welcome to Acme' }, 'n2'),
      node('n2', 'delay', { duration: 2, unit: 'days' }, 'n3'),
      node('n3', 'filter', { continue_node_id: 'n4', exit_node_id: '' }),
      node('n4', 'add_to_list', { list_id: 'l1', status: 'active' })
    ],
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides
  }) as Automation

const stats = (overrides: Partial<NodeStats> = {}): NodeStats => ({
  node_type: 'email',
  visits: 0,
  completed: 0,
  failed_attempts: 0,
  skipped: 0,
  skip_reasons: {},
  errors: 0,
  failed_journeys: 0,
  in_progress: 0,
  waiting: 0,
  retrying: 0,
  branches: {},
  ...overrides
})

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <I18nProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <MobileAutomationsPage />
      </QueryClientProvider>
    </I18nProvider>
  )
}

beforeEach(() => {
  state.permissionsLoading = false
  url.set({})
  navigate.mockClear()
  state.listAutomations.mockReset()
  state.listAutomations.mockResolvedValue({
    automations: [
      welcome(),
      welcome({ id: 'a2', name: 'Win back', status: 'paused', trigger: { event_kind: 'custom_event', custom_event_name: 'cart_abandoned', frequency: 'every_time' } }),
      welcome({ id: 'a3', name: 'Birthday', status: 'draft', trigger: undefined, nodes: [node('n0', 'trigger')] })
    ],
    journey_counts: {
      a1: { active: 128, completed: 200, exited: 10, failed: 2, total: 340 },
      a2: { active: 36, completed: 0, exited: 0, failed: 0, total: 36 }
    }
  })
  state.listSegments.mockReset()
  state.listSegments.mockResolvedValue({ segments: [] })
  state.nodeStatsArgs = []
  state.nodeStats = {
    n0: stats({ node_type: 'trigger', visits: 412, completed: 412 }),
    n1: stats({
      visits: 398,
      completed: 398,
      email: {
        executions: 398,
        queued: 0,
        not_sent: 0,
        sent: 398,
        delivered: 395,
        opened: 230,
        opens_tracked: 398,
        clicked: 48,
        clicks_tracked: 398,
        failed: 0,
        bounced: 3
      } as NodeStats['email']
    }),
    n2: stats({ node_type: 'delay', visits: 398, waiting: 34, completed: 364 }),
    n3: stats({ node_type: 'filter', visits: 364, completed: 364, branches: { yes: 231, no: 133 } }),
    n4: stats({ node_type: 'add_to_list', visits: 231, completed: 229, failed_journeys: 2 })
  }
  state.permissions = {
    automations: { read: true, write: false },
    lists: { read: true, write: false },
    segments: { read: true, write: false },
    message_history: { read: true, write: false }
  } as UserPermissions
  state.preferFull.mockReset()
})

describe('automationStatusLabel', () => {
  // Every declared status, plus an empty and an unknown one, which read as a draft.
  it.each([
    ['live', 'Live'],
    ['paused', 'Paused'],
    ['draft', 'Draft'],
    ['', 'Draft'],
    ['archived', 'Draft']
  ])('names %s as %s', (status, label) => {
    const i18n = { _: (descriptor: { message?: string }) => descriptor.message ?? '' }
    expect(automationStatusLabel(status as AutomationStatus, i18n as never).label).toBe(label)
  })
})

describe('MobileAutomationsPage, the list', () => {
  it('lists the automations with their status, trigger, journeys in progress and steps', async () => {
    renderPage()
    expect(screen.getByRole('heading', { level: 1, name: 'Automations' })).toBeInTheDocument()
    const live = await screen.findByRole('button', { name: /Welcome/ })
    expect(within(live).getByText('Live')).toBeInTheDocument()
    expect(live).toHaveTextContent('Subscribed to Loyal customers')
    expect(live).toHaveTextContent('128 in progress · 4 steps')
    const paused = screen.getByRole('button', { name: /Win back/ })
    expect(within(paused).getByText('Paused')).toBeInTheDocument()
    expect(paused).toHaveTextContent('Event cart_abandoned')
    const draft = screen.getByRole('button', { name: /Birthday/ })
    expect(within(draft).getByText('Draft')).toBeInTheDocument()
    expect(draft).toHaveTextContent('No trigger configured')
    expect(draft).toHaveTextContent('Never started')
  })

  it('filters by status in the URL the desktop reads', async () => {
    renderPage()
    await screen.findByRole('button', { name: /Welcome/ })
    fireEvent.click(within(screen.getByRole('group', { name: 'Status' })).getByRole('button', { name: /Paused/ }))
    expect(url.get().status).toBe('paused')
    expect(screen.queryByRole('button', { name: /Welcome/ })).toBeNull()
    expect(screen.getByRole('button', { name: /Win back/ })).toBeInTheDocument()
  })

  it('says the workspace has none yet, says when none match, and offers Retry on failure', async () => {
    state.listAutomations.mockResolvedValueOnce({ automations: [] })
    const first = renderPage()
    expect(await screen.findByText('No automations yet')).toBeInTheDocument()
    first.unmount()

    url.set({ status: 'paused' })
    state.listAutomations.mockResolvedValueOnce({ automations: [welcome()] })
    const second = renderPage()
    expect(await screen.findByText('No automations match')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Show all' }))
    expect(url.get().status).toBeUndefined()
    second.unmount()

    state.listAutomations.mockRejectedValueOnce(new Error('down'))
    renderPage()
    expect(await screen.findByText("Couldn't load the automations")).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByRole('button', { name: /Welcome/ })).toBeInTheDocument()
  })

  it('waits for the permissions before saying there is no access, and reads nothing meanwhile', () => {
    state.permissionsLoading = true
    renderPage()
    expect(screen.getByTestId('mobile-permissions-loading')).toHaveAttribute('aria-busy', 'true')
    expect(screen.queryByText("You don't have access to automations")).not.toBeInTheDocument()
    expect(state.listAutomations).not.toHaveBeenCalled()
  })

  it('reads nothing without automations.read and says so', () => {
    state.permissions = {} as UserPermissions
    renderPage()
    expect(screen.getByText("You don't have access to automations")).toBeInTheDocument()
    expect(state.listAutomations).not.toHaveBeenCalled()
  })

  it('shows the notice for a new automation, which is built on a computer', () => {
    url.set({ automation: 'new' })
    renderPage()
    fireEvent.click(screen.getByRole('button', { name: 'desktop only' }))
    expect(state.preferFull).toHaveBeenCalled()
  })
})

describe('MobileAutomationsPage, an automation', () => {
  it('opens an automation from the list and goes back', async () => {
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: /Welcome/ }))
    expect(url.get().automation).toBe('a1')
    fireEvent.click(await screen.findByRole('button', { name: 'Automations' }))
    expect(url.get().automation).toBeUndefined()
  })

  it('lists each step in the order a journey meets them, with its figures over 30 days', async () => {
    url.set({ automation: 'a1' })
    renderPage()
    expect(await screen.findByRole('heading', { level: 1, name: 'Welcome' })).toBeInTheDocument()
    expect(state.nodeStatsArgs.at(-1)).toMatchObject({
      workspaceId: 'ws1',
      automationId: 'a1',
      period: 'last30',
      available: true,
      watched: true,
      live: true
    })
    const steps = within(screen.getByRole('list', { name: 'Steps' })).getAllByRole('listitem')
    expect(steps.map((step) => step.querySelector('[data-step-kind]')?.textContent)).toEqual([
      'Trigger',
      'Email',
      'Delay',
      'Filter',
      'Add to list'
    ])
    expect(steps[0]).toHaveTextContent('Subscribed to Loyal customers')
    expect(steps[0]).toHaveTextContent('412 entered')
    expect(steps[1]).toHaveTextContent('Welcome to Acme')
    expect(steps[1]).toHaveTextContent('398 sent · Open rate 57.8% · Click rate 12.1%')
    expect(steps[2]).toHaveTextContent('Wait 2 days')
    expect(steps[2]).toHaveTextContent('34 waiting · 364 passed')
    expect(steps[3]).toHaveTextContent('Yes 231 · No 133')
    expect(steps[4]).toHaveTextContent('Add to Loyal customers')
    expect(steps[4]).toHaveTextContent('231 reached · 229 completed · 2 failed')
  })

  // A label for each step type, and figures for the ones the stats name.
  it.each([
    [node('x', 'remove_from_list', { list_id: 'l1' }), 'Remove from Loyal customers'],
    [node('x', 'list_status_branch', { list_id: 'l1' }), 'Status in Loyal customers'],
    [node('x', 'ab_test', { variants: [] }), 'A/B test'],
    [node('x', 'branch', { paths: [] }), 'Branch'],
    [node('x', 'webhook', { url: 'https://hooks.example.com/notify' }), 'hooks.example.com'],
    [node('x', 'webhook', { url: 'not a url' }), 'Webhook'],
    [node('x', 'email', { template_id: 't9' }), 'Email'],
    [node('x', 'delay', { duration: 1, unit: 'hours' }), 'Wait 1 hour'],
    [node('x', 'delay', { duration: 15, unit: 'minutes' }), 'Wait 15 minutes'],
    [node('x', 'delay', { duration: 3, unit: 'weeks' }), 'Delay']
  ])('names a %s step', async (step, title) => {
    url.set({ automation: 'a1' })
    state.listAutomations.mockResolvedValue({
      automations: [welcome({ root_node_id: 'n0', nodes: [node('n0', 'trigger', {}, 'x'), step] })]
    })
    renderPage()
    const steps = within(await screen.findByRole('list', { name: 'Steps' })).getAllByRole('listitem')
    expect(steps[1]).toHaveTextContent(title)
  })

  it('switches the period in the URL the desktop editor reads', async () => {
    url.set({ automation: 'a1' })
    renderPage()
    await screen.findByRole('heading', { level: 1, name: 'Welcome' })
    const periods = screen.getByRole('group', { name: 'Period' })
    fireEvent.click(within(periods).getByRole('button', { name: '7 days' }))
    expect(url.get().period).toBe('7d')
    expect(state.nodeStatsArgs.at(-1)).toMatchObject({ period: 'last7' })
    fireEvent.click(within(periods).getByRole('button', { name: 'All time' }))
    expect(url.get().period).toBe('all')
    fireEvent.click(within(periods).getByRole('button', { name: '30 days' }))
    expect(url.get().period).toBeUndefined()
  })

  it('asks no figures of a draft nobody entered', async () => {
    url.set({ automation: 'a3' })
    renderPage()
    await screen.findByRole('heading', { level: 1, name: 'Birthday' })
    expect(state.nodeStatsArgs.at(-1)).toMatchObject({ available: false, live: false })
  })

  it('says an automation is not found when the workspace has none, answered as null', async () => {
    state.listAutomations.mockResolvedValue({ automations: null, journey_counts: null })
    url.set({ automation: 'a1' })
    renderPage()
    expect(await screen.findByText('Automation not found')).toBeInTheDocument()
  })

  it('says an automation that does not exist is not found', async () => {
    url.set({ automation: 'gone' })
    renderPage()
    expect(await screen.findByText('Automation not found')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Back to automations' }))
    expect(url.get().automation).toBeUndefined()
  })
})
