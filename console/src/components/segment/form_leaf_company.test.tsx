import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { LeafCompanyForm } from './form_leaf'
import { CompaniesTableSchema } from './table_schemas'
import type { CompanyCondition, DimensionFilter, EditingNodeLeaf, TreeNode } from '../../services/api/segment'

vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })

const renderForm = (company: Partial<CompanyCondition>, customFieldLabels?: Record<string, string>) => {
  const onChange = vi.fn()
  const node: TreeNode = {
    kind: 'leaf',
    leaf: { source: 'companies', company: { operator: 'in', scope: 'any', role_operator: 'any', filters: [], ...company } }
  }
  const editingNodeLeaf: EditingNodeLeaf = { ...node, path: '', key: 0 }
  render(
    <QueryClientProvider client={new QueryClient()}>
      <I18nProvider i18n={i18n}>
        <LeafCompanyForm
          value={node}
          onChange={onChange}
          source="companies"
          schema={CompaniesTableSchema}
          editingNodeLeaf={editingNodeLeaf}
          setEditingNodeLeaf={vi.fn()}
          cancelOrDeleteNode={vi.fn()}
          customFieldLabels={customFieldLabels}
        />
      </I18nProvider>
    </QueryClientProvider>
  )
  return onChange
}

const confirm = () => fireEvent.click(screen.getByText('Confirm'))
const saved = (onChange: ReturnType<typeof vi.fn>) => onChange.mock.calls[0][0].leaf.company as CompanyCondition
// Opens the antd select labelled `label` and picks the option `option`.
const pick = async (label: string, option: string) => {
  fireEvent.mouseDown(screen.getByLabelText(label))
  const options = await screen.findAllByText(option, { selector: '.ant-select-item-option-content' })
  fireEvent.click(options[options.length - 1])
}
const industry: DimensionFilter = { field_name: 'industry', field_type: 'string', operator: 'equals', string_values: ['Health'] }

describe('LeafCompanyForm', () => {
  it('opens on « has one of its companies », any role, and saves it as it is', async () => {
    const onChange = renderForm({})
    expect(document.querySelector('.ant-segmented-item-selected')?.textContent).toBe('has')
    expect(screen.getByText('(at least one linked company)')).toBeTruthy()
    confirm()
    await waitFor(() => expect(onChange).toHaveBeenCalled())
    expect(saved(onChange)).toEqual({ operator: 'in', scope: 'any', role_operator: 'any', filters: [] })
  })

  it('says what the condition matches without filters', async () => {
    renderForm({ operator: 'not_in' })
    expect(screen.getByText('(no linked company)')).toBeTruthy()
    await pick('Which companies', 'its main company')
    expect(await screen.findByText('(no main company, so no company)')).toBeTruthy()
  })

  it("saves « doesn't have its main company » with its filters", async () => {
    const onChange = renderForm({ filters: [industry] })
    expect(screen.getByText('that meets:')).toBeTruthy()
    fireEvent.click(screen.getByTitle("doesn't have"))
    await pick('Which companies', 'its main company')
    confirm()
    await waitFor(() => expect(onChange).toHaveBeenCalled())
    expect(saved(onChange)).toEqual({ operator: 'not_in', scope: 'primary', role_operator: 'any', filters: [industry] })
  })

  it('adds a filter row, and refuses to confirm it unfinished', async () => {
    const onChange = renderForm({})
    fireEvent.click(screen.getByText('Filter on a company field'))
    await waitFor(() => expect(document.querySelectorAll('[data-filter-row]')).toHaveLength(1))
    confirm()
    expect(await screen.findByText('Complete or remove the unfinished filters')).toBeTruthy()
    expect(onChange).not.toHaveBeenCalled()
  })

  it('asks the path of a JSON field before confirming', async () => {
    const onChange = renderForm({
      filters: [{ field_name: 'custom_json_1', field_type: 'string', operator: 'equals', string_values: ['x'] }]
    })
    confirm()
    expect(await screen.findByText('Complete or remove the unfinished filters')).toBeTruthy()
    expect(onChange).not.toHaveBeenCalled()
  })

  it('stops offering filters at 20', () => {
    renderForm({ filters: Array.from({ length: 20 }, () => industry) })
    expect(screen.queryByText('Filter on a company field')).toBeNull()
    expect(screen.getByText('20 filters at most')).toBeTruthy()
  })

  it('shows the role value for contains and is, and asks for it', async () => {
    const onChange = renderForm({})
    expect(screen.queryByLabelText('Role value')).toBeNull()
    await pick('Role', 'contains')
    expect(await screen.findByLabelText('Role value')).toBeTruthy()
    confirm()
    expect(await screen.findByText('Enter a role of 100 characters at most')).toBeTruthy()
    expect(onChange).not.toHaveBeenCalled()
    fireEvent.change(screen.getByLabelText('Role value'), { target: { value: 'purchasing' } })
    confirm()
    await waitFor(() => expect(onChange).toHaveBeenCalled())
    expect(saved(onChange)).toMatchObject({ role_operator: 'contains', role_value: 'purchasing' })
  })

  it('drops the role value when the role stops taking one', async () => {
    const onChange = renderForm({ role_operator: 'equals', role_value: 'buyer' })
    expect((screen.getByLabelText('Role value') as HTMLInputElement).value).toBe('buyer')
    await pick('Role', 'is not set')
    await waitFor(() => expect(screen.queryByLabelText('Role value')).toBeNull())
    confirm()
    await waitFor(() => expect(onChange).toHaveBeenCalled())
    expect(saved(onChange).role_operator).toBe('is_not_set')
    expect(saved(onChange).role_value).toBeUndefined()
  })

  it('names the custom fields with the workspace labels of the companies', () => {
    renderForm({ filters: [{ field_name: 'custom_string_1', field_type: 'string', operator: 'is_set' }] }, { custom_string_1: 'Plan' })
    const row = document.querySelector('[data-filter-row]') as HTMLElement
    expect(within(row).getByText('Plan')).toBeTruthy()
  })

  it('marks an exact domain without a dot as unfinished, and confirms it once it has one', async () => {
    const onChange = renderForm({
      filters: [{ field_name: 'domain', field_type: 'string', operator: 'equals', string_values: ['acme'] }]
    })
    confirm()
    expect(await screen.findByText('Complete or remove the unfinished filters')).toBeTruthy()
    expect(onChange).not.toHaveBeenCalled()
    const value = screen.getByPlaceholderText('Enter a value')
    expect(value.closest('.ant-input-status-error, .ant-input-outlined.ant-input-status-error')).toBeTruthy()
    fireEvent.change(value, { target: { value: 'acme.com' } })
    expect(screen.queryByText('Complete or remove the unfinished filters')).toBeNull()
    confirm()
    await waitFor(() => expect(onChange).toHaveBeenCalled())
    expect(saved(onChange).filters).toEqual([
      { field_name: 'domain', field_type: 'string', operator: 'equals', string_values: ['acme.com'] }
    ])
  })

  it('takes a domain without a dot in « contains »', async () => {
    const onChange = renderForm({
      filters: [{ field_name: 'domain', field_type: 'string', operator: 'contains', string_values: ['acme'] }]
    })
    confirm()
    await waitFor(() => expect(onChange).toHaveBeenCalled())
  })
})
