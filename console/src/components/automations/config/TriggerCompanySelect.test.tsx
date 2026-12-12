import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, waitFor, fireEvent, act } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { ApiError } from '../../../services/api/errors'
import type { Company } from '../../../services/api/companies'

const api = vi.hoisted(() => ({ list: vi.fn(), get: vi.fn() }))
vi.mock('../../../services/api/companies', async () => {
  const actual = await vi.importActual<typeof import('../../../services/api/companies')>(
    '../../../services/api/companies'
  )
  return { ...actual, companiesApi: { ...actual.companiesApi, list: api.list, get: api.get } }
})

import { TriggerCompanySelect } from './TriggerCompanySelect'
import { companyKeys } from '../../companies/companyQueryKeys'

const company = (id: string, name: string, domain?: string): Company => ({
  id,
  name,
  primary_domain: domain,
  domains: domain ? [domain] : [],
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z'
})

const renderSelect = (
  props: Partial<React.ComponentProps<typeof TriggerCompanySelect>> = {},
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) => {
  const onChange = vi.fn()
  render(
    <QueryClientProvider client={client}>
      <I18nProvider i18n={i18n}>
        <TriggerCompanySelect workspaceId="ws" canRead onChange={onChange} {...props} />
      </I18nProvider>
    </QueryClientProvider>
  )
  return { onChange }
}

const combobox = () => screen.getByRole('combobox', { name: 'Company' })

beforeEach(() => {
  api.list.mockReset().mockResolvedValue({ companies: [company('co1', 'Acme', 'acme.com'), company('co2', 'Globex')] })
  api.get.mockReset().mockResolvedValue({ company: company('co9', 'Initech', 'initech.com') })
})

describe('TriggerCompanySelect', () => {
  it('searches the companies on the server and offers each by its name and main domain', async () => {
    const { onChange } = renderSelect()
    fireEvent.mouseDown(combobox())
    await waitFor(() => expect(api.list).toHaveBeenCalledWith({ workspace_id: 'ws', search: undefined, limit: 20 }))
    expect(await screen.findByText('Acme · acme.com')).toBeInTheDocument()
    expect(screen.getByText('Globex')).toBeInTheDocument()
    fireEvent.click(screen.getByText('Acme · acme.com'))
    expect(onChange).toHaveBeenCalledWith('co1')
  })

  it('sends what is typed once the typing stops', async () => {
    renderSelect()
    fireEvent.mouseDown(combobox())
    await userEvent.type(combobox(), ' acme ')
    await waitFor(() => expect(api.list).toHaveBeenLastCalledWith({ workspace_id: 'ws', search: 'acme', limit: 20 }))
    expect(api.list.mock.calls.every(([params]) => params.search === undefined || params.search === 'acme')).toBe(true)
  })

  it('reads a saved company by its id and shows its name', async () => {
    renderSelect({ value: 'co9' })
    await waitFor(() => expect(api.get).toHaveBeenCalledWith({ workspace_id: 'ws', id: 'co9' }))
    expect(await screen.findByText('Initech · initech.com')).toBeInTheDocument()
    expect(api.list).not.toHaveBeenCalled()
  })

  it('keeps a deleted company on screen by its id until it is cleared', async () => {
    api.get.mockRejectedValue(new ApiError('company not found', 404))
    const { onChange } = renderSelect({ value: 'co_gone' })
    expect(await screen.findByText('(deleted company)')).toBeInTheDocument()
    expect(screen.getByText('co_gone')).toHaveClass('font-mono')
    expect(onChange).not.toHaveBeenCalled()
  })

  it('shows the id alone when the company cannot be read for another reason', async () => {
    api.get.mockRejectedValue(new ApiError('boom', 500))
    renderSelect({ value: 'co7' })
    expect(await screen.findByText('co7')).toBeInTheDocument()
    expect(screen.queryByText('(deleted company)')).toBeNull()
  })

  it('clears to no company', async () => {
    const { onChange } = renderSelect({ value: 'co9' })
    await screen.findByText('Initech · initech.com')
    const clear = document.querySelector('.ant-select-clear') as HTMLElement
    await act(async () => {
      fireEvent.mouseDown(clear)
      fireEvent.click(clear)
    })
    expect(onChange).toHaveBeenCalledWith(undefined)
  })

  it('without contacts read, shows the saved id locked and asks the server nothing', async () => {
    renderSelect({ value: 'co9', canRead: false })
    expect(screen.getByText('co9')).toBeInTheDocument()
    expect(combobox()).toBeDisabled()
    fireEvent.mouseDown(combobox())
    await new Promise((resolve) => setTimeout(resolve, 350))
    expect(api.get).not.toHaveBeenCalled()
    expect(api.list).not.toHaveBeenCalled()
  })

  it('is locked when the form is read-only', async () => {
    renderSelect({ value: 'co9', disabled: true })
    expect(combobox()).toBeDisabled()
    expect(await screen.findByText('Initech · initech.com')).toBeInTheDocument()
  })

  it('shares the saved company with the company sheet: the cache holds the company itself', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    renderSelect({ value: 'co9' }, client)
    expect(await screen.findByText('Initech · initech.com')).toBeInTheDocument()
    // The company sheet reads the same key and expects a company, not the API's envelope.
    expect(client.getQueryData(companyKeys.detail('ws', 'co9'))).toEqual(company('co9', 'Initech', 'initech.com'))
  })

  it('names a company the sheet already read', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
    client.setQueryData(companyKeys.detail('ws', 'co9'), company('co9', 'Initech', 'initech.com'))
    renderSelect({ value: 'co9' }, client)
    expect(await screen.findByText('Initech · initech.com')).toBeInTheDocument()
    expect(api.get).not.toHaveBeenCalled()
  })

  it('shows a company deleted since the sheet read it as deleted, not by its old name', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(companyKeys.detail('ws', 'co9'), company('co9', 'Initech', 'initech.com'))
    api.get.mockRejectedValue(new ApiError('company not found', 404))
    renderSelect({ value: 'co9' }, client)
    expect(await screen.findByText('(deleted company)')).toBeInTheDocument()
    expect(screen.getByText('co9')).toHaveClass('font-mono')
    expect(screen.queryByText('Initech · initech.com')).toBeNull()
  })
})
