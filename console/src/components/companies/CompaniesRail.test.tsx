import '../../__tests__/resizeObserverMock'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { App } from 'antd'
import { createFullPermissions } from '../../services/api/permissions'
import type { UserPermissions } from '../../services/api/types'

const state = vi.hoisted(() => ({ navigate: vi.fn() }))

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useNavigate: () => state.navigate
}))
vi.mock('../../services/api/companies', () => ({
  companiesApi: { list: vi.fn(async () => ({ companies: [], total: 48 })) }
}))
vi.mock('../../services/api/contacts', () => ({
  contactsApi: { getTotalContacts: vi.fn(async () => ({ total_contacts: 1001 })) }
}))
vi.mock('../../services/api/list', () => ({
  listsApi: { list: vi.fn(async () => ({ lists: [{ id: 'news', name: 'Newsletter', active_count: 12 }] })) }
}))
vi.mock('../../services/api/segment', () => ({
  listSegments: vi.fn(async () => ({
    segments: [{ id: 'pro', name: 'Plan Pro', color: 'blue', status: 'active', users_count: 7 }]
  }))
}))
// The drawers have their own tests.
vi.mock('../lists/ListDrawer', () => ({
  CreateListDrawer: (props: { open: boolean; onCreated: (list: { id: string }) => void }) =>
    props.open ? <button onClick={() => props.onCreated({ id: 'fresh' })}>save list</button> : null
}))
vi.mock('../segment/button_upsert', () => ({
  DrawerSegment: (props: { totalContacts?: number }) => <div>segment drawer {props.totalContacts}</div>
}))

import { CompaniesRail } from './CompaniesRail'

const CONTACTS = '/console/workspace/$workspaceId/contacts'

function renderRail(permissions: UserPermissions = createFullPermissions()) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <App>
        <CompaniesRail workspaceId="ws" permissions={permissions} />
      </App>
    </QueryClientProvider>
  )
}

const button = (name: string) => screen.getByText(name).closest('button') as HTMLElement

describe('CompaniesRail', () => {
  beforeEach(() => state.navigate.mockClear())

  it('marks the companies as open, with the counts of both', async () => {
    renderRail()
    expect(await screen.findByText('1,001')).toBeInTheDocument()
    expect(await screen.findByText('48')).toBeInTheDocument()
    expect(button('All companies')).toHaveAttribute('aria-current', 'page')
  })

  it.each([
    ['All contacts', { list_id: undefined, segment_id: undefined }],
    ['Newsletter', { list_id: 'news', segment_id: undefined }],
    ['Plan Pro', { list_id: undefined, segment_id: 'pro' }]
  ])('opens the contacts on « %s »', async (name, search) => {
    renderRail()
    await screen.findByText(name)
    fireEvent.click(button(name))
    expect(state.navigate).toHaveBeenCalledWith({ to: CONTACTS, params: { workspaceId: 'ws' }, search })
  })

  it('opens the list it creates', () => {
    renderRail()
    fireEvent.click(screen.getByRole('button', { name: 'New list' }))
    fireEvent.click(screen.getByText('save list'))
    expect(state.navigate).toHaveBeenCalledWith({
      to: CONTACTS,
      params: { workspaceId: 'ws' },
      search: { list_id: 'fresh', segment_id: undefined }
    })
  })

  it('opens the segment drawer', async () => {
    renderRail()
    await screen.findByText('1,001')
    fireEvent.click(screen.getByRole('button', { name: 'New segment' }))
    expect(screen.getByText('segment drawer 1001')).toBeInTheDocument()
  })
})
