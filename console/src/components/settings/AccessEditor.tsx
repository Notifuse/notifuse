import type { ReactNode } from 'react'
import { Button } from 'antd'
import { Lock } from 'lucide-react'
import { useLingui } from '@lingui/react/macro'
import {
  completePermissions,
  fullAccessGrant,
  grantsFullPermissions,
  isReadOnlyGrant,
  readOnlyGrant,
  type StoredPermissions,
  type UserPermissions
} from '../../services/api/permissions'
import { LicenceGateNotice } from '../license/LicenceGateNotice'
import { PermissionsMatrix } from './PermissionsMatrix'

export interface AccessEditorProps {
  value: StoredPermissions | null | undefined
  onChange: (permissions: UserPermissions) => void
  /** Optional short line shown under the "Access" heading. */
  help?: ReactNode
  /** Optional extra notice rendered below the licence notice (e.g. OAuth full-access warning). */
  notice?: ReactNode
  disabled?: boolean
  /** Without the rbac licence only full access can be saved; narrower choices are disabled. */
  fullAccessOnly?: boolean
  /** 3 columns for full-width drawers, 1 column for compact hosts (e.g. OAuth authorize card). */
  columns?: 1 | 3
}

/**
 * Shared permission editor: Full access / Read only presets with a Custom status indicator,
 * Clear all, the rbac licence notice (with a lapsed-grant hint when the stored grant is narrower
 * than full access), and the grouped PermissionsMatrix. Controlled via value / onChange.
 */
export function AccessEditor({
  value,
  onChange,
  help,
  notice,
  disabled = false,
  fullAccessOnly = false,
  columns = 1
}: AccessEditorProps) {
  const { t } = useLingui()

  // Normalise through completePermissions so legacy stored maps with an unenforced verb saved as
  // false still read as Full access (matching accessSummary and PermissionsMatrix).
  const full = grantsFullPermissions(completePermissions(value))
  const readOnly = !full && isReadOnlyGrant(value)
  const mode: 'full' | 'read' | 'custom' = full ? 'full' : readOnly ? 'read' : 'custom'
  const lapsed = fullAccessOnly && !full

  const presetButtonClass = (active: boolean, isDisabled: boolean) =>
    [
      'inline-flex items-center gap-1 rounded-sm border-0 px-2.5 py-1 text-sm transition-colors',
      active ? 'bg-surface font-medium shadow-card' : 'bg-transparent',
      isDisabled
        ? 'cursor-not-allowed text-ink-4'
        : active
          ? 'cursor-pointer text-ink'
          : 'cursor-pointer text-ink-2 hover:text-ink'
    ].join(' ')

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div className="flex flex-col gap-0.5">
          <span className="text-sm font-semibold text-ink">{t`Access`}</span>
          {help ? <span className="text-xs text-ink-3">{help}</span> : null}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <div className="inline-flex items-center gap-0.5 rounded-md border border-line bg-subtle p-0.5">
            <button
              type="button"
              data-unreset
              aria-pressed={mode === 'full'}
              disabled={disabled}
              onClick={() => onChange(fullAccessGrant(value))}
              className={presetButtonClass(mode === 'full', disabled)}
            >
              {t`Full access`}
            </button>
            <button
              type="button"
              data-unreset
              aria-pressed={mode === 'read'}
              disabled={disabled || fullAccessOnly}
              onClick={() => onChange(readOnlyGrant(value))}
              className={presetButtonClass(mode === 'read', disabled || fullAccessOnly)}
            >
              {fullAccessOnly ? <Lock size={11} aria-hidden="true" /> : null}
              {t`Read only`}
            </button>
            {/* Status label only, never a button: a set becomes Custom when the owner flips switches. */}
            <span
              data-access-mode="custom"
              data-active={mode === 'custom' ? 'true' : 'false'}
              className={
                mode === 'custom'
                  ? `inline-flex items-center rounded-sm bg-surface px-2.5 py-1 text-sm font-medium shadow-card ${
                      disabled ? 'text-ink-4' : 'text-ink'
                    }`
                  : 'inline-flex items-center px-2.5 py-1 text-sm text-ink-4'
              }
            >
              {t`Custom`}
            </span>
          </div>
          <Button
            size="small"
            type="link"
            className="app-link-flush"
            disabled={disabled || fullAccessOnly}
            onClick={() => onChange(completePermissions())}
          >
            {t`Clear all`}
          </Button>
        </div>
      </div>

      <LicenceGateNotice
        feature="rbac"
        className=""
        extra={
          lapsed
            ? t`This grant is narrower than full access. Choose Full access to save it.`
            : undefined
        }
      />

      {notice}

      <PermissionsMatrix
        value={value}
        onChange={onChange}
        disabled={disabled}
        fullAccessOnly={fullAccessOnly}
        columns={columns}
      />

      <p data-unreset className="m-0 text-2xs text-ink-3">
        {t`Write includes deleting. A greyed switch that stays on is not enforced yet, so it is always granted.`}
      </p>
    </div>
  )
}
