import { useState } from 'react'
import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { App } from 'antd'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { LicenseContext, UNKNOWN_LICENSE } from '../../contexts/licenseState'
import type { Entitlements } from '../../types/license'
import {
  ALL_PERMISSION_RESOURCES,
  OPT_IN_PERMISSION_RESOURCES,
  completePermissions,
  createFullPermissions,
  isPermissionEnforced,
  readOnlyGrant,
  type StoredPermissions,
  type UserPermissions
} from '../../services/api/permissions'
import { AccessEditor } from './AccessEditor'

i18n.loadAndActivate({ locale: 'en', messages: {} })

const ALL_KEYS = [...ALL_PERMISSION_RESOURCES, ...OPT_IN_PERMISSION_RESOURCES].sort()

const entitlements = (features: Entitlements['features']): Entitlements => ({
  tier: 'Studio',
  org: 'ACME SAS',
  sub: 'billing@acme.com',
  max_workspaces: 5,
  features,
  state: 'active',
  expires_at: '2027-01-01T00:00:00Z'
})

function ControlledEditor({
  initial,
  disabled = false,
  fullAccessOnly = false,
  onChangeSpy
}: {
  initial: StoredPermissions
  disabled?: boolean
  fullAccessOnly?: boolean
  onChangeSpy?: (next: UserPermissions) => void
}) {
  const [value, setValue] = useState<StoredPermissions>(initial)
  return (
    <AccessEditor
      value={value}
      onChange={(next) => {
        setValue(next)
        onChangeSpy?.(next)
      }}
      disabled={disabled}
      fullAccessOnly={fullAccessOnly}
    />
  )
}

const renderEditor = (
  initial: StoredPermissions,
  options: { features?: Entitlements['features']; fullAccessOnly?: boolean; disabled?: boolean } = {}
) => {
  const onChangeSpy = vi.fn()
  const utils = render(
    <I18nProvider i18n={i18n}>
      <App>
        <LicenseContext.Provider
          value={{
            ...UNKNOWN_LICENSE,
            entitlements: options.features ? entitlements(options.features) : null
          }}
        >
          <ControlledEditor
            initial={initial}
            disabled={options.disabled}
            fullAccessOnly={options.fullAccessOnly ?? (options.features ? !options.features.includes('rbac') : false)}
            onChangeSpy={onChangeSpy}
          />
        </LicenseContext.Provider>
      </App>
    </I18nProvider>
  )
  return { ...utils, onChangeSpy }
}

const switchFor = (resource: string, verb: 'read' | 'write') => {
  const row = document.querySelector(`tr[data-row-key="${resource}"]`)
  expect(row).not.toBeNull()
  const [read, write] = Array.from(
    (row as HTMLElement).querySelectorAll<HTMLButtonElement>('button[role="switch"]')
  )
  return verb === 'read' ? read : write
}

const expectAll15WithBooleans = (permissions: UserPermissions) => {
  expect(Object.keys(permissions).sort()).toEqual(ALL_KEYS)
  for (const resource of ALL_KEYS) {
    expect(typeof permissions[resource].read).toBe('boolean')
    expect(typeof permissions[resource].write).toBe('boolean')
  }
}

describe('AccessEditor', () => {
  it('transitions between Full access, Read only, Custom and Clear all with 15 explicit resources', () => {
    const { onChangeSpy } = renderEditor(completePermissions(createFullPermissions()))

    const fullButton = screen.getByRole('button', { name: 'Full access' })
    const readOnlyButton = screen.getByRole('button', { name: 'Read only' })
    const clearButton = screen.getByRole('button', { name: 'Clear all' })
    // Custom is a status label, never a clickable control.
    expect(screen.queryByRole('button', { name: 'Custom' })).not.toBeInTheDocument()
    expect(screen.queryByRole('radio')).not.toBeInTheDocument()

    expect(fullButton).toHaveAttribute('aria-pressed', 'true')
    expect(readOnlyButton).toHaveAttribute('aria-pressed', 'false')

    // Full access -> Read only
    fireEvent.click(readOnlyButton)
    const roResult = onChangeSpy.mock.calls.at(-1)![0] as UserPermissions
    expectAll15WithBooleans(roResult)
    expect(roResult.contacts).toEqual({ read: true, write: false })
    expect(roResult.message_history).toEqual({ read: true, write: true })
    expect(roResult.llm).toEqual({ read: true, write: false })
    expect(roResult.audit_logs).toEqual({ read: false, write: true })
    expect(readOnlyButton).toHaveAttribute('aria-pressed', 'true')

    // Read only -> Custom when flipping a switch
    fireEvent.click(switchFor('contacts', 'write'))
    expect(fullButton).toHaveAttribute('aria-pressed', 'false')
    expect(readOnlyButton).toHaveAttribute('aria-pressed', 'false')
    expect(document.querySelector('[data-access-mode="custom"]')).toHaveAttribute('data-active', 'true')

    // Custom -> Clear all
    fireEvent.click(clearButton)
    const cleared = onChangeSpy.mock.calls.at(-1)![0] as UserPermissions
    expectAll15WithBooleans(cleared)
    for (const resource of [...ALL_PERMISSION_RESOURCES, ...OPT_IN_PERMISSION_RESOURCES]) {
      expect(cleared[resource].read).toBe(!isPermissionEnforced(resource, 'read'))
      expect(cleared[resource].write).toBe(!isPermissionEnforced(resource, 'write'))
    }

    // Clear all -> Full access
    fireEvent.click(fullButton)
    const restored = onChangeSpy.mock.calls.at(-1)![0] as UserPermissions
    expectAll15WithBooleans(restored)
    expect(fullButton).toHaveAttribute('aria-pressed', 'true')
  })

  it('keeps opt-in grants on Full access and Read only, and clears them on Clear all', () => {
    const initial = {
      ...completePermissions(createFullPermissions()),
      audit_logs: { read: true, write: true }
    }
    const { onChangeSpy } = renderEditor(initial)

    fireEvent.click(screen.getByRole('button', { name: 'Read only' }))
    expect((onChangeSpy.mock.calls.at(-1)![0] as UserPermissions).audit_logs).toEqual({
      read: true,
      write: true
    })

    fireEvent.click(screen.getByRole('button', { name: 'Full access' }))
    expect((onChangeSpy.mock.calls.at(-1)![0] as UserPermissions).audit_logs).toEqual({
      read: true,
      write: true
    })

    fireEvent.click(screen.getByRole('button', { name: 'Clear all' }))
    expect((onChangeSpy.mock.calls.at(-1)![0] as UserPermissions).audit_logs).toEqual({
      read: false,
      write: true
    })
  })

  it('recognises a stored Read only map even when unenforced verbs were saved as false', () => {
    const stored: StoredPermissions = {
      ...readOnlyGrant(),
      message_history: { read: true, write: false },
      webhook_events: { read: true, write: false },
      llm: { read: false, write: false }
    }
    renderEditor(stored)

    expect(screen.getByRole('button', { name: 'Read only' })).toHaveAttribute('aria-pressed', 'true')
  })

  it('locks narrowing choices without rbac, keeps opt-in and completing switch live, and shows the lapsed sentence', () => {
    const almostFull = completePermissions(createFullPermissions())
    almostFull.contacts = { read: true, write: false }
    renderEditor(almostFull, { features: ['template_i18n'] })

    expect(screen.getByText('Custom permissions need a Studio licence.')).toBeInTheDocument()
    expect(
      screen.getByText('This grant is narrower than full access. Choose Full access to save it.')
    ).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Full access' })).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Read only' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Clear all' })).toBeDisabled()

    // The one switch that completes full access stays live.
    expect(switchFor('contacts', 'write')).toBeEnabled()
    expect(switchFor('lists', 'write')).toBeDisabled()

    // Completing full access removes the lapsed sentence and unlocks opt-in both ways.
    fireEvent.click(switchFor('contacts', 'write'))
    expect(
      screen.queryByText('This grant is narrower than full access. Choose Full access to save it.')
    ).not.toBeInTheDocument()
    expect(switchFor('audit_logs', 'read')).toBeEnabled()
    fireEvent.click(switchFor('audit_logs', 'read'))
    expect(switchFor('audit_logs', 'read')).toHaveAttribute('aria-checked', 'true')
    expect(switchFor('audit_logs', 'read')).toBeEnabled()
    fireEvent.click(switchFor('audit_logs', 'read'))
    expect(switchFor('audit_logs', 'read')).toHaveAttribute('aria-checked', 'false')
  })

  it('unlocks everything when the licence is unknown', () => {
    renderEditor(completePermissions(createFullPermissions()))

    expect(screen.queryByText(/licence/i)).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Read only' })).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Clear all' })).toBeEnabled()
    expect(switchFor('contacts', 'write')).toBeEnabled()
  })

  it('recognises a legacy full-access stored map with an unenforced verb saved as false', () => {
    const legacyFull: StoredPermissions = {
      ...createFullPermissions(),
      llm: { read: false, write: true }
    }
    renderEditor(legacyFull, { features: ['template_i18n'] })

    expect(screen.getByRole('button', { name: 'Full access' })).toHaveAttribute('aria-pressed', 'true')
    expect(
      screen.queryByText('This grant is narrower than full access. Choose Full access to save it.')
    ).not.toBeInTheDocument()
  })

  it('keeps the active preset visually highlighted when disabled under a lapsed licence or disabled prop', () => {
    const { unmount } = renderEditor(readOnlyGrant(), { features: ['template_i18n'] })
    const readOnlyButton = screen.getByRole('button', { name: 'Read only' })
    expect(readOnlyButton).toBeDisabled()
    expect(readOnlyButton).toHaveAttribute('aria-pressed', 'true')
    expect(readOnlyButton.className).toContain('bg-surface')
    unmount()

    renderEditor(completePermissions(createFullPermissions()), { disabled: true })
    const fullButton = screen.getByRole('button', { name: 'Full access' })
    expect(fullButton).toBeDisabled()
    expect(fullButton.className).toContain('bg-surface')
    expect(screen.getByRole('button', { name: 'Clear all' })).toBeDisabled()
    expect(switchFor('contacts', 'write')).toBeDisabled()
  })
})
