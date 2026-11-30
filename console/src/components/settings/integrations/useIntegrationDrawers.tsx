import { useRef, useState, type ReactNode } from 'react'
import { App, Button } from 'antd'
import { useLingui } from '@lingui/react/macro'

import type { EmailProviderKind, Integration, Workspace } from '../../../services/api/types'
import { workspaceService } from '../../../services/api/workspace'
import { getProviderName } from '../../integrations/EmailProviders'
import { SupabaseIntegration } from '../../integrations/SupabaseIntegration'
import { ZapierSettings } from '../ZapierSettings'
import type { EmailIntegration } from './EmailProviderCard'
import { EmailProviderDrawer } from './EmailProviderDrawer'
import { IntegrationCatalogue, type CatalogueSelection } from './IntegrationCatalogue'
import { IntegrationDrawer } from './IntegrationDrawer'
import { TestEmailModal, type TestEmailTarget } from './TestEmailModal'
import { useIntegrationActions } from './useIntegrationActions'

type FormRef = { submit: () => void } | null

/** The drawer on screen, and the integration it edits (none to add one). */
export type OpenDrawer =
  | { type: 'email'; kind: EmailProviderKind; integration?: EmailIntegration; addSender?: boolean }
  | { type: 'supabase'; integration?: Integration }
  | { type: 'zapier'; integration?: Integration }

/**
 * The drawer of each integration type, the "Add provider" catalogue (opened from Settings › Email
 * sending) and the test email modal, shared by Settings › Email sending and Settings › Apps. The
 * page renders `modals` once.
 */
export function useIntegrationDrawers(
  workspace: Workspace,
  onSave: (updatedWorkspace: Workspace) => Promise<void>,
  isOwner: boolean,
  loading: boolean
) {
  const { t } = useLingui()
  const { message } = App.useApp()
  const [catalogueOpen, setCatalogueOpen] = useState(false)
  const [drawer, setDrawer] = useState<OpenDrawer | null>(null)
  const actions = useIntegrationActions(workspace, onSave)
  const { saving, setSaving, refreshWorkspace, saveIntegration } = actions
  const [testTarget, setTestTarget] = useState<TestEmailTarget | null>(null)
  const formRef = useRef<FormRef>(null)

  const closeDrawer = () => setDrawer(null)

  const selectFromCatalogue = (selection: CatalogueSelection) => {
    setCatalogueOpen(false)
    setDrawer({ type: 'email', kind: selection.kind })
  }

  // Connecting writes the card server-side, so all this does is pull the new list. It must not
  // close the drawer: the token comes back in exactly one response and nothing can reissue it, so
  // the panel showing it stands until the user dismisses it. Failures are swallowed on purpose —
  // the connection succeeded whatever the refetch did, and rethrowing would reach the drawer body
  // as a failed connect.
  const refreshAfterZapierConnect = async () => {
    try {
      await refreshWorkspace()
    } catch (error) {
      console.error('Error refreshing workspace after connecting Zapier:', error)
      message.error(t`Zapier is connected, but the integration list could not be refreshed`)
    }
  }

  // Renames only. The minted address is server-owned and the update request carries no settings
  // field, so a rename cannot disturb it — which is why a renamed card and its key address can
  // read differently, and why the card shows both.
  const saveZapierIntegration = async (integration: Integration) => {
    setSaving(true)
    try {
      await workspaceService.updateIntegration({
        workspace_id: workspace.id,
        integration_id: integration.id,
        name: integration.name
      })
      await refreshWorkspace()
      closeDrawer()
      message.success(t`Zapier integration saved successfully`)
    } catch (error) {
      console.error('Error saving Zapier integration:', error)
      message.error(t`Failed to save Zapier integration`)
      throw error
    } finally {
      setSaving(false)
    }
  }

  const drawerTitle = (editing: boolean, name: string) =>
    editing ? t`Edit ${name} integration` : t`Add ${name} integration`

  const saveButton = (
    <Button type="primary" onClick={() => formRef.current?.submit()} loading={saving} disabled={!isOwner}>
      {t`Save`}
    </Button>
  )

  const renderDrawer = () => {
    if (!drawer) return null
    switch (drawer.type) {
      case 'email':
        return (
          <EmailProviderDrawer
            workspace={workspace}
            kind={drawer.kind}
            integration={drawer.integration}
            addSenderOnOpen={drawer.addSender}
            isOwner={isOwner}
            loading={loading}
            onClose={closeDrawer}
            onSaved={refreshWorkspace}
            onTest={setTestTarget}
          />
        )
      case 'supabase':
        return (
          <IntegrationDrawer
            onClose={closeDrawer}
            title={drawerTitle(Boolean(drawer.integration), getProviderName('supabase'))}
            topActions={saveButton}
          >
            <SupabaseIntegration
              integration={drawer.integration}
              workspace={workspace}
              onSave={(integration) =>
                saveIntegration('supabase', integration, {
                  editing: Boolean(drawer.integration),
                  success: t`Supabase integration saved successfully`,
                  failure: t`Failed to save Supabase integration`,
                  onSaved: closeDrawer
                })
              }
              isOwner={isOwner}
              formRef={formRef}
            />
          </IntegrationDrawer>
        )
      case 'zapier':
        return (
          <IntegrationDrawer
            onClose={closeDrawer}
            title={drawer.integration ? t`Edit Zapier connection` : t`Connect Zapier`}
            // Edit mode only. The connect action stays in the body, where it can disable itself
            // while in flight; a bar Save submitting the same form would be a second, always
            // enabled way to mint a key, and nothing server-side refuses the second one.
            topActions={drawer.integration ? saveButton : undefined}
          >
            <ZapierSettings
              workspaceId={workspace.id}
              integration={drawer.integration}
              onSave={saveZapierIntegration}
              onConnected={refreshAfterZapierConnect}
              onDone={closeDrawer}
              isOwner={isOwner}
              formRef={formRef}
            />
          </IntegrationDrawer>
        )
    }
  }

  const modals: ReactNode = (
    <>
      <IntegrationCatalogue
        open={catalogueOpen}
        onClose={() => setCatalogueOpen(false)}
        onSelect={selectFromCatalogue}
      />

      {renderDrawer()}

      <TestEmailModal workspaceId={workspace.id} target={testTarget} onClose={() => setTestTarget(null)} />
    </>
  )

  return {
    ...actions,
    openCatalogue: () => setCatalogueOpen(true),
    openDrawer: setDrawer,
    setTestTarget,
    modals
  }
}
