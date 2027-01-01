import { useState } from 'react'
import { Alert, App, Button, Select } from 'antd'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import { hasRoleProvider, isRetiredEmailProvider, roleChainIds, type EmailRole } from '../../../lib/emailRoles'
import type { Workspace } from '../../../services/api/types'
import { getProviderName } from '../../integrations/EmailProviders'
import { Panel } from '../../layout'
import { SettingsRow, SettingsRows } from '../SettingsRow'
import type { EmailIntegration } from './EmailProviderCard'
import { FallbackPanel } from './FallbackPanel'
import { roleChain, usableIntegrations } from './sendChain'

export type { EmailRole }

export interface EmailRolesProps {
  workspace: Workspace
  emailIntegrations: EmailIntegration[]
  isOwner: boolean
  onSetDefault: (id: string, purpose: EmailRole) => Promise<void>
  onSaveSettings: (settings: Partial<Workspace['settings']>) => Promise<void>
  onSaved: () => Promise<void>
}

/**
 * Which provider sends what: the two roles of the workspace settings, each a provider picker and the
 * panel of its backups. A role without a provider shows "Not set" in an orange picker. Changing one asks
 * first, as the card menus do: every email of that kind goes through the new provider from then on.
 */
export function EmailRoles({ workspace, emailIntegrations, isOwner, onSetDefault, onSaveSettings, onSaved }: EmailRolesProps) {
  const { t } = useLingui()
  const { modal } = App.useApp()
  const [fallbackOf, setFallbackOf] = useState<EmailRole | null>(null)

  const confirm = (purpose: EmailRole, id: string) =>
    modal.confirm({
      title: purpose === 'marketing' ? t`Set as marketing email provider?` : t`Set as transactional email provider?`,
      content:
        purpose === 'marketing'
          ? t`All marketing emails (broadcasts, campaigns) will be sent through this provider from now on.`
          : t`All transactional emails (notifications, password resets, etc.) will be sent through this provider from now on.`,
      okText: t`Yes`,
      cancelText: t`No`,
      onOk: () => onSetDefault(id, purpose)
    })

  const row = (purpose: EmailRole) => {
    const options = usableIntegrations(workspace).map((integration) => ({ value: integration.id, label: integration.name }))
    const { primary } = roleChainIds(workspace, purpose)
    const stored = emailIntegrations.find((integration) => integration.id === primary)
    const retired = stored && isRetiredEmailProvider(stored.email_provider.kind) ? getProviderName(stored.email_provider.kind) : undefined
    // An id that names no listed provider shows as not set rather than as a raw id.
    const value = options.some((option) => option.value === primary) ? primary : undefined
    const label = purpose === 'marketing' ? t`Marketing emails` : t`Transactional emails`
    const help = purpose === 'marketing' ? t`Broadcasts and automation emails` : t`Notifications and subscription confirmations`
    const backups = roleChain(workspace, purpose).length - 1

    return (
      <SettingsRow label={label} help={help} htmlFor={`email-role-${purpose}`}>
        <div className="flex gap-2">
          <div className="min-w-0 flex-1">
            <Select
              id={`email-role-${purpose}`}
              aria-label={label}
              style={{ width: '100%' }}
              value={value}
              placeholder={t`Not set`}
              status={value ? undefined : 'warning'}
              options={options}
              disabled={!isOwner || options.length === 0}
              onChange={(id: string) => {
                if (id !== value) confirm(purpose, id)
              }}
              notFoundContent={t`No email provider yet`}
            />
          </div>
          {value ? (
            <Button onClick={() => setFallbackOf(purpose)}>
              {backups > 0 ? plural(backups, { one: 'Fallback · # backup', other: 'Fallback · # backups' }) : t`Add a fallback`}
            </Button>
          ) : null}
        </div>
        {retired ? (
          <div className="mt-1.5 text-xs text-danger-fg">{t`Emails no longer leave through ${retired}. Choose another provider.`}</div>
        ) : null}
      </SettingsRow>
    )
  }

  return (
    <>
      {/* Untitled: the Who sends what section of Settings › Email sending titles it. */}
      <Panel>
        <SettingsRows>
          {row('marketing')}
          {row('transactional')}
        </SettingsRows>
      </Panel>
      {emailIntegrations.length > 0 && !hasRoleProvider(workspace, 'transactional') ? (
        <Alert
          type="warning"
          showIcon
          title={t`Without a transactional provider, subscription confirmations don't leave and broadcasts can't be sent.`}
        />
      ) : null}
      {fallbackOf ? (
        <FallbackPanel
          workspace={workspace}
          role={fallbackOf}
          isOwner={isOwner}
          onClose={() => setFallbackOf(null)}
          onSaveSettings={onSaveSettings}
          onSaved={onSaved}
        />
      ) : null}
    </>
  )
}
