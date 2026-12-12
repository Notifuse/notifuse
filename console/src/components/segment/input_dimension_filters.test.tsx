import { useState } from 'react'
import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { InputDimensionFilters } from './input_dimension_filters'
import { ContactsTableSchema } from './table_schemas'
import type { DimensionFilter } from '../../services/api/segment'

vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })

describe('InputDimensionFilters', () => {
  it('hands the keyboard to the field of a row it adds', async () => {
    const Wrapper = () => {
      const [value, setValue] = useState<DimensionFilter[]>([
        { field_name: 'email', field_type: 'string', operator: 'is_set' }
      ])
      return <InputDimensionFilters schema={ContactsTableSchema} value={value} onChange={setValue} />
    }
    render(
      <I18nProvider i18n={i18n}>
        <Wrapper />
      </I18nProvider>
    )
    fireEvent.click(screen.getByText('Add a filter'))
    await waitFor(() => {
      const rows = document.querySelectorAll('[data-filter-row]')
      expect(rows).toHaveLength(2)
      expect(rows[1].contains(document.activeElement)).toBe(true)
    })
  })

  const filled = (count: number): DimensionFilter[] =>
    Array.from({ length: count }, () => ({ field_name: 'name', field_type: 'string', operator: 'is_set' }) as DimensionFilter)

  it('replaces the add button by a notice once the condition holds its most filters', () => {
    render(
      <I18nProvider i18n={i18n}>
        <InputDimensionFilters schema={ContactsTableSchema} value={filled(3)} maxFilters={3} />
      </I18nProvider>
    )
    expect(screen.queryByText('Add a filter')).toBeNull()
    expect(screen.getByText('3 filters at most')).toBeTruthy()
  })

  it('keeps the add button below the limit, and without one', () => {
    const { unmount } = render(
      <I18nProvider i18n={i18n}>
        <InputDimensionFilters schema={ContactsTableSchema} value={filled(2)} maxFilters={3} />
      </I18nProvider>
    )
    expect(screen.getByText('Add a filter')).toBeTruthy()
    unmount()
    render(
      <I18nProvider i18n={i18n}>
        <InputDimensionFilters schema={ContactsTableSchema} value={filled(25)} />
      </I18nProvider>
    )
    expect(screen.getByText('Add a filter')).toBeTruthy()
  })
})
