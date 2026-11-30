import { useEffect } from 'react'
import { useLocation } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import type { Workspace } from '../../services/api/types'
import { SettingsSectionHeader } from './SettingsSectionHeader'
import { EmailProvidersSettings } from './integrations/EmailProvidersSettings'
import { DomainsSettings } from './DomainsSettings'
import { EmailTrackingSettings } from './EmailTrackingSettings'

interface EmailSendingSettingsProps {
  workspace: Workspace
  onWorkspaceUpdate: (workspace: Workspace) => Promise<void>
  isOwner: boolean
}

/**
 * Settings › Integrations › Email sending: everything that decides how email goes out, on one
 * page. Who sends what and the providers, the DKIM keys of SMTP sends, then open and click
 * tracking, last because its save bar rides the whole page. The sections have the ids
 * who-sends-what, providers, dkim and email-tracking: a link opens the page at one with `#<id>`.
 */
export function EmailSendingSettings({ workspace, onWorkspaceUpdate, isOwner }: EmailSendingSettingsProps) {
  const { t } = useLingui()
  // The hash and the navigation it came with: a second click on Manage domains reaches #dkim again
  // with the same hash, and must scroll again.
  const target = useLocation({ select: (location) => `${location.hash}|${location.state.__TSR_key ?? ''}` })

  // A link to a section (#dkim from Manage domains or the old Domains page) opens the page there.
  useEffect(() => {
    const hash = target.slice(0, target.indexOf('|'))
    if (!hash) return
    document.getElementById(hash)?.scrollIntoView({ block: 'start' })
  }, [target])

  return (
    <div className="flex flex-col gap-6">
      <SettingsSectionHeader
        title={t`Email sending`}
        description={t`Email providers, DKIM domains and tracking`}
      />
      <EmailProvidersSettings workspace={workspace} onSave={onWorkspaceUpdate} isOwner={isOwner} />
      <DomainsSettings id="dkim" workspaceId={workspace.id} isOwner={isOwner} />
      <EmailTrackingSettings
        id="email-tracking"
        workspace={workspace}
        onWorkspaceUpdate={onWorkspaceUpdate}
        isOwner={isOwner}
      />
    </div>
  )
}
