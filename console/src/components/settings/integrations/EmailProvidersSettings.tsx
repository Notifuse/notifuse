import { useEffect } from 'react'
import { App, Button, Empty } from 'antd'
import { useLocation } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { Plus } from 'lucide-react'

import type { Integration, Workspace } from '../../../services/api/types'
import { workspaceService } from '../../../services/api/workspace'
import { roleChainIds } from '../../../lib/emailRoles'
import { PageHeader } from '../../layout'
import { EmailProviderCard, type EmailIntegration } from './EmailProviderCard'
import { EmailRoles, type EmailRole } from './EmailRoles'
import { chainSettings } from './sendChain'
import { refusalMessage } from './useIntegrationActions'
import { useIntegrationDrawers } from './useIntegrationDrawers'

interface EmailProvidersSettingsProps {
  workspace: Workspace
  onSave: (updatedWorkspace: Workspace) => Promise<void>
  isOwner: boolean
}

/**
 * The top of Settings › Email sending: which provider sends each kind of email, then the email
 * providers themselves. "Add provider" opens the catalogue of email providers.
 */
export function EmailProvidersSettings({ workspace, onSave, isOwner }: EmailProvidersSettingsProps) {
  const { t } = useLingui()
  const { message } = App.useApp()
  const { refreshWorkspace, deleteIntegration, openCatalogue, openDrawer, setTestTarget, modals } =
    useIntegrationDrawers(workspace, onSave, isOwner, false)

  // A link inside a drawer to a section of this page (Manage domains, to #dkim) stays on the page:
  // the drawer closes, as it did when the link led to another page.
  const navigation = useLocation({ select: (location) => location.state.__TSR_key })
  useEffect(() => {
    openDrawer(null)
  }, [navigation, openDrawer])

  const integrations = workspace.integrations ?? []
  const getIntegrationById = (id: string): Integration | undefined => integrations.find((i) => i.id === id)

  const saveSettings = async (changes: Partial<Workspace['settings']>) => {
    // Tracking is set below on the same page: left out, the server keeps the stored policy
    // (PreserveOmitted) rather than the one this page loaded.
    const settings: Partial<Workspace['settings']> = { ...workspace.settings }
    delete settings.email_tracking
    delete settings.email_tracking_enabled
    // So is the order of the providers, which may have changed in another tab: only what changes is sent.
    delete settings.marketing_email_provider_id
    delete settings.marketing_fallback_ids
    delete settings.transactional_email_provider_id
    delete settings.transactional_fallback_ids
    // The server reads the body key by key: a key left out keeps its stored value.
    await workspaceService.update({
      ...workspace,
      settings: { ...(settings as Workspace['settings']), ...changes }
    })
  }

  // Set integration as default for a purpose
  const setIntegrationAsDefault = async (id: string, purpose: EmailRole) => {
    try {
      // A backup that becomes the main provider leaves the backups.
      const backups = roleChainIds(workspace, purpose).fallbacks.filter((backup) => backup !== id)
      await saveSettings(chainSettings(purpose, [id, ...backups]))
      await refreshWorkspace()
      message.success(
        purpose === 'marketing'
          ? t`Set as default marketing email provider`
          : t`Set as default transactional email provider`
      )
    } catch (error) {
      console.error('Error setting default provider', error)
      message.error(refusalMessage(error) ?? t`Failed to set default provider`)
    }
  }

  const startTestEmailProvider = (integrationId: string) => {
    const integration = getIntegrationById(integrationId)
    if (!integration || integration.type !== 'email' || !integration.email_provider) {
      message.error(t`Integration not found or not an email provider`)
      return
    }
    setTestTarget({ provider: integration.email_provider, integrationId })
  }

  const editEmailProvider = (integration: Integration, addSender = false) => {
    if (integration.type !== 'email' || !integration.email_provider) return
    openDrawer({
      type: 'email',
      kind: integration.email_provider.kind,
      integration: integration as EmailIntegration,
      addSender
    })
  }

  const emailIntegrations = integrations.filter(
    (integration): integration is EmailIntegration => integration.type === 'email' && Boolean(integration.email_provider)
  )

  const addProvider = (ghost: boolean) =>
    isOwner ? (
      <Button
        type="primary"
        ghost={ghost}
        size={ghost ? 'small' : undefined}
        icon={<Plus size={14} aria-hidden="true" />}
        onClick={openCatalogue}
      >
        {t`Add provider`}
      </Button>
    ) : null

  return (
    <>
      <section id="who-sends-what" className="flex flex-col gap-3">
        <PageHeader level="section" title={t`Who sends what`} />
        <EmailRoles
          workspace={workspace}
          emailIntegrations={emailIntegrations}
          isOwner={isOwner}
          onSetDefault={setIntegrationAsDefault}
          onSaveSettings={saveSettings}
          onSaved={refreshWorkspace}
        />
      </section>

      <section id="providers" data-integrations-block="email" className="flex flex-col gap-3">
        <PageHeader
          level="section"
          title={t`Providers`}
          actions={emailIntegrations.length > 0 ? addProvider(true) : null}
        />
        {emailIntegrations.length === 0 ? (
          <div className="rounded-lg border border-line bg-surface py-8 shadow-card">
            <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t`No email provider yet`}>
              {addProvider(false)}
            </Empty>
          </div>
        ) : (
          emailIntegrations.map((integration) => (
            <EmailProviderCard
              key={integration.id}
              integration={integration}
              workspace={workspace}
              isOwner={isOwner}
              onEdit={(target) => editEmailProvider(target)}
              onAddSender={(target) => editEmailProvider(target, true)}
              onTest={startTestEmailProvider}
              onSetDefault={setIntegrationAsDefault}
              onDelete={deleteIntegration}
              onWebhooksRegistered={refreshWorkspace}
            />
          ))
        )}
      </section>

      {modals}
    </>
  )
}
