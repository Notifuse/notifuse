import { useId, type ReactNode } from 'react'
import { Form, Input } from 'antd'
import { useLingui } from '@lingui/react/macro'
import type {
  StoredPermissions,
  UserPermissions
} from '../../services/api/permissions'
import {
  API_KEY_PREFIX_MAX_LENGTH,
  apiKeyDomain,
  toApiKeyPrefix
} from './apiKeyPrefix'
import { AccessEditor } from './AccessEditor'

export interface ApiKeyFormProps {
  name: string
  onNameChange: (name: string) => void
  permissions: StoredPermissions | null | undefined
  onPermissionsChange: (permissions: UserPermissions) => void
  /** Validation error displayed under the key name field. */
  nameError?: string | null
  /** Helper text displayed under the key name field when there is no error. */
  nameHelp?: ReactNode
  /** Field label (defaults to "Key name"). */
  nameLabel?: string
  /** HTML id for the key name input (defaults to a generated id). */
  fieldId?: string
  /** Short help shown under the Access heading. */
  accessHelp?: ReactNode
  /** Optional extra notice inside AccessEditor (e.g. OAuth full-access warning). */
  accessNotice?: ReactNode
  disabled?: boolean
  fullAccessOnly?: boolean
  /** 3 columns for full-width drawers, 1 column for compact hosts (OAuth authorize card). */
  columns?: 1 | 3
}

/**
 * Shared API key form (key name prefix + @apiHost suffix + AccessEditor), used by the Create API
 * Key drawer in Settings › Team & API keys and by the owner shortcut on /console/oauth/authorize.
 */
export function ApiKeyForm({
  name,
  onNameChange,
  permissions,
  onPermissionsChange,
  nameError,
  nameHelp,
  nameLabel,
  fieldId,
  accessHelp,
  accessNotice,
  disabled = false,
  fullAccessOnly = false,
  columns = 1
}: ApiKeyFormProps) {
  const { t } = useLingui()
  const generatedId = useId()
  const inputId = fieldId ?? generatedId
  // The server mints the address as `prefix@{apiHost}` — host without port or workspace id.
  const domainName = apiKeyDomain(window.API_ENDPOINT)

  return (
    <div className="flex flex-col">
      <div className={columns === 3 ? 'max-w-[480px]' : undefined}>
        <Form.Item
          label={nameLabel ?? t`Key name`}
          htmlFor={inputId}
          required
          validateStatus={nameError ? 'error' : undefined}
          help={
            nameError ??
            nameHelp ??
            t`The key's address in the team list and the audit log. Lowercase letters, digits, hyphens and underscores.`
          }
        >
          <Input
            id={inputId}
            value={name}
            onChange={(event) => onNameChange(toApiKeyPrefix(event.target.value))}
            maxLength={API_KEY_PREFIX_MAX_LENGTH}
            spellCheck={false}
            disabled={disabled}
            suffix={<span className="font-mono text-xs text-ink-3">{'@' + domainName}</span>}
          />
        </Form.Item>
      </div>

      <AccessEditor
        value={permissions}
        onChange={onPermissionsChange}
        help={accessHelp}
        notice={accessNotice}
        disabled={disabled}
        fullAccessOnly={fullAccessOnly}
        columns={columns}
      />
    </div>
  )
}
