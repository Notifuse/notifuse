import { describe, it, expect, beforeEach } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import type { Workspace } from '../../services/api/types'
import { COMPANY_COLUMNS_STORAGE_KEY, useCompanyColumns } from './useCompanyColumns'

const workspace = (labels: Record<string, string> = {}) =>
  ({ id: 'ws', settings: { company_custom_field_labels: labels } }) as unknown as Workspace

const shown = (choices: { key: string; visible: boolean }[]) => choices.filter((c) => c.visible).map((c) => c.key)

describe('useCompanyColumns', () => {
  beforeEach(() => localStorage.clear())

  it('shows the columns of the mockup by default', () => {
    const { result } = renderHook(() => useCompanyColumns(workspace()))
    expect(shown(result.current.choices)).toEqual([
      'domains',
      'contacts',
      'industry',
      'employee_count',
      'city',
      'external_id',
      'created_at'
    ])
    expect(result.current.choices.map((c) => c.key)).toContain('annual_revenue')
  })

  it('offers the custom fields the workspace named, shown by default, before the external ID', () => {
    const { result } = renderHook(() => useCompanyColumns(workspace({ custom_string_1: 'Plan' })))
    const keys = result.current.choices.map((c) => c.key)
    expect(keys.indexOf('custom_string_1')).toBe(keys.indexOf('external_id') - 1)
    expect(result.current.choices.find((c) => c.key === 'custom_string_1')).toMatchObject({ title: 'Plan', visible: true })
    expect(keys).not.toContain('custom_string_2')
  })

  it('keeps the choice in local storage', () => {
    const { result, unmount } = renderHook(() => useCompanyColumns(workspace({ custom_string_1: 'Plan' })))
    act(() => result.current.setColumnVisible('custom_string_1', false))
    act(() => result.current.setColumnVisible('phone', true))
    expect(JSON.parse(localStorage.getItem(COMPANY_COLUMNS_STORAGE_KEY)!)).toMatchObject({ custom_string_1: false, phone: true })
    unmount()
    const again = renderHook(() => useCompanyColumns(workspace({ custom_string_1: 'Plan' })))
    expect(again.result.current.visible).toMatchObject({ custom_string_1: false, phone: true, domains: true })
  })
})
