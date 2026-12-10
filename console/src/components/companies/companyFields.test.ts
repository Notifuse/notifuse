import { describe, it, expect } from 'vitest'
import { renderHook } from '@testing-library/react'
import type { Company } from '../../services/api/companies'
import type { Workspace } from '../../services/api/types'
import {
  COMPANY_CUSTOM_FIELDS,
  customFieldKind,
  labeledCompanyCustomFields,
  shownCompanyCustomFields,
  useCompanyFieldLabels
} from './companyFields'

const workspace = { id: 'ws', settings: { company_custom_field_labels: { custom_string_2: 'Plan', custom_number_1: '' } } } as unknown as Workspace
const company = (extra: Partial<Company> = {}) => ({ id: 'c', name: 'C', created_at: '', updated_at: '', ...extra }) as Company

describe('company fields', () => {
  it('lists the twenty custom fields, five of each kind', () => {
    expect(COMPANY_CUSTOM_FIELDS).toHaveLength(20)
    expect(COMPANY_CUSTOM_FIELDS.map(customFieldKind).filter((kind) => kind === 'json')).toHaveLength(5)
    expect(customFieldKind('custom_datetime_3')).toBe('datetime')
  })

  it('takes only the custom fields given a non-empty name', () => {
    expect(labeledCompanyCustomFields(workspace)).toEqual(['custom_string_2'])
    expect(labeledCompanyCustomFields(undefined)).toEqual([])
  })

  it('shows the named fields and any other holding a value, null counting as empty', () => {
    expect(shownCompanyCustomFields(company({ custom_json_1: { a: 1 }, custom_number_3: null }), workspace)).toEqual([
      'custom_string_2',
      'custom_json_1'
    ])
  })

  it('labels a custom field by its name, else by its kind and number', () => {
    const { result } = renderHook(() => useCompanyFieldLabels(workspace))
    expect(result.current.custom('custom_string_2')).toBe('Plan')
    expect(result.current.custom('custom_number_1')).toBe('Custom number 1')
    expect(result.current.custom('custom_datetime_4')).toBe('Custom date 4')
    expect(result.current.custom('custom_json_5')).toBe('Custom JSON 5')
    expect(result.current.fixed.employee_count).toBe('Employees')
  })
})
