import { describe, it, expect } from 'vitest'
import { render, screen } from '@testing-library/react'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { PERMISSION_DESCRIPTORS } from '../../services/api/permissions'
import { PermissionDetailsContent } from './PermissionDetails'

i18n.loadAndActivate({ locale: 'en', messages: {} })

describe('PermissionDetailsContent', () => {
  it('renders scope, Read/Write endpoints as selectable code, and the caveat', () => {
    const { container } = render(
      <I18nProvider i18n={i18n}>
        <PermissionDetailsContent descriptor={PERMISSION_DESCRIPTORS.lists} />
      </I18nProvider>
    )

    expect(container.textContent).toContain('Mailing lists, their settings and statistics')
    expect(screen.getByText('Read')).toBeInTheDocument()
    expect(screen.getByText('Write')).toBeInTheDocument()

    const endpoint = screen.getByText('/api/lists.subscribe')
    expect(endpoint.tagName).toBe('CODE')
    expect(endpoint.className).toContain('font-mono')
    expect(endpoint.className).toContain('break-words')
    expect(endpoint.className).toContain('select-text')
    expect(endpoint.closest('button')).toBeNull()
    expect(endpoint.closest('[aria-hidden="true"]')).toBeNull()
    expect(endpoint.parentElement?.textContent).toContain('—')

    expect(screen.getByText('Watch out')).toBeInTheDocument()
    expect(container.textContent).toContain('Lists write also grants contact writing')
  })

  it('shows the descriptor note for an unenforced verb with no endpoints', () => {
    const { container } = render(
      <I18nProvider i18n={i18n}>
        <PermissionDetailsContent descriptor={PERMISSION_DESCRIPTORS.webhook_events} />
      </I18nProvider>
    )

    expect(container.textContent).toContain('This verb gates nothing today')
    expect(container.textContent).toContain('granted and locked for the same reason')
    expect(container.textContent).not.toContain('still yours to switch')
  })

  it('falls back to a default line when a verb has neither endpoints nor a note', () => {
    render(
      <I18nProvider i18n={i18n}>
        <PermissionDetailsContent
          descriptor={{
            scope: { id: 'Example scope.', message: 'Example scope.' },
            read: { endpoints: [] },
            write: { endpoints: [] }
          }}
        />
      </I18nProvider>
    )

    expect(screen.getAllByText('This permission gates no endpoint today.')).toHaveLength(2)
  })
})
