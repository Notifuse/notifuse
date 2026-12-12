import '../../__tests__/resizeObserverMock'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { App } from 'antd'

vi.mock('../../services/api/companies', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../services/api/companies')>()),
  companiesApi: { link: vi.fn() }
}))

import { companiesApi } from '../../services/api/companies'
import { LinkContactsModal } from './LinkContactsModal'

function renderModal() {
  const onClose = vi.fn()
  render(
    <QueryClientProvider client={new QueryClient()}>
      <App>
        <LinkContactsModal open workspaceId="ws" companyId="cp" companyName="Clinique du Parc" onClose={onClose} />
      </App>
    </QueryClientProvider>
  )
  return { onClose }
}

describe('LinkContactsModal', () => {
  beforeEach(() => vi.clearAllMocks())

  it('says that a contact with no company gets this one as its primary company', () => {
    renderModal()
    expect(
      screen.getByText(
        'One per line, or separated by commas. The contacts must already exist. A contact with no company gets this one as its primary company; the others keep theirs.'
      )
    ).toBeTruthy()
  })

  it('links the contacts by email without choosing a primary company', async () => {
    vi.mocked(companiesApi.link).mockResolvedValue({
      results: [
        { email: 'ana@cdp.fr', status: 'linked' },
        { email: 'leo@cdp.fr', status: 'linked' }
      ]
    } as Awaited<ReturnType<typeof companiesApi.link>>)
    const { onClose } = renderModal()
    fireEvent.change(screen.getByLabelText('Emails of the contacts'), { target: { value: 'ana@cdp.fr, leo@cdp.fr' } })
    fireEvent.click(screen.getByRole('button', { name: 'Link' }))
    await waitFor(() => expect(companiesApi.link).toHaveBeenCalled())
    const request = vi.mocked(companiesApi.link).mock.calls[0][0]
    expect(request).toEqual({
      workspace_id: 'ws',
      company_id: 'cp',
      contacts: [{ email: 'ana@cdp.fr' }, { email: 'leo@cdp.fr' }]
    })
    expect(request).not.toHaveProperty('set_primary')
    await waitFor(() => expect(onClose).toHaveBeenCalled())
  })
})
