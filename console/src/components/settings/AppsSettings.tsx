import { useEffect, useState } from 'react'
import { Alert, Button, Dropdown } from 'antd'
import { Trans, useLingui } from '@lingui/react/macro'
import { Link } from '@tanstack/react-router'
import { Blocks, MoreHorizontal } from 'lucide-react'

import type { Integration, IntegrationType, Workspace } from '../../services/api/types'
import { listsApi } from '../../services/api/list'
import { zapierProvider } from '../integrations/ZapierProviders'
import { supabaseWebhookURL } from '../integrations/supabaseWebhookURL'
import { KeyValueList, Mono, PageHeader, Panel, Pill } from '../layout'
import { IntegrationCard, IntegrationIcon } from './integrations/IntegrationCard'
import { maskedHint } from './integrations/providerDetails'
import { credentialHint } from './integrations/secrets'
import { formatConnectedOn, type DeleteConfirmTexts } from './integrations/useIntegrationActions'
import { useIntegrationDrawers } from './integrations/useIntegrationDrawers'

interface AppsSettingsProps {
  workspace: Workspace
  onSave: (updatedWorkspace: Workspace) => Promise<void>
  loading: boolean
  isOwner: boolean
}

/**
 * Settings › Integrations › Apps: the connected apps (Supabase, Zapier and the other types), then
 * the apps one can connect, each with its own Connect button: two apps need no catalogue. The
 * email providers live in Settings › Email sending, and the AI models and Firecrawl in Settings ›
 * AI › Assistant.
 */
export function AppsSettings({ workspace, onSave, loading, isOwner }: AppsSettingsProps) {
  const { t } = useLingui()
  const { confirmDelete, openDrawer, modals } = useIntegrationDrawers(
    workspace,
    onSave,
    isOwner,
    loading
  )

  // Lists state for the Supabase card
  const [lists, setLists] = useState<{ id: string; name: string }[]>([])

  useEffect(() => {
    const fetchLists = async () => {
      try {
        const listsResponse = await listsApi.list({ workspace_id: workspace.id })
        setLists(listsResponse.lists || [])
      } catch (error) {
        console.error('Failed to fetch lists:', error)
        setLists([])
      }
    }
    fetchLists()
  }, [workspace.id])

  const integrations = workspace.integrations ?? []
  // Edit and the menu of a card, for the owner.
  const cardActions = (
    integration: Integration,
    onEdit: () => void,
    remove: { label: string; confirm: DeleteConfirmTexts }
  ) =>
    isOwner ? (
      <>
        <Dropdown
          trigger={['click']}
          placement="bottomRight"
          menu={{
            items: [
              { key: 'edit', label: t`Edit`, onClick: onEdit },
              { type: 'divider' as const },
              {
                key: 'delete',
                label: remove.label,
                danger: true,
                onClick: () => confirmDelete(integration.id, remove.confirm)
              }
            ]
          }}
        >
          <Button
            type="text"
            aria-label={t`More actions`}
            icon={<MoreHorizontal size={16} aria-hidden="true" />}
          />
        </Dropdown>
      </>
    ) : null

  const configured = (
    <Pill tone="success" dot={false}>
      {t`Configured`}
    </Pill>
  )

  // A hook of Supabase: configured, with the end of its secret and the endpoint to paste into
  // Supabase, or not.
  const supabaseHook = (configuredHook: boolean, hint: string | undefined, url: string) =>
    configuredHook ? (
      <div className="flex min-w-0 flex-col items-start gap-1">
        <span className="flex items-center gap-2">
          {configured}
          {hint ? (
            <span className="text-xs text-ink-3">
              {t`secret`} <Mono>{maskedHint(hint)}</Mono>
            </span>
          ) : null}
        </span>
        <Mono copy>{url}</Mono>
      </div>
    ) : (
      <Pill tone="neutral" dot={false}>
        {t`Not configured`}
      </Pill>
    )

  const renderOtherIntegration = (integration: Integration) => {
    if (integration.type === 'supabase') {
      // The encrypted form, not the plaintext: credentials are no longer
      // served to clients, so keying off signature_key would show every
      // configured hook as unconfigured.
      const hasAuthEmailHook =
        !!integration.supabase_settings?.auth_email_hook?.encrypted_signature_key ||
        !!integration.supabase_settings?.auth_email_hook?.signature_key
      const hasBeforeUserCreatedHook =
        !!integration.supabase_settings?.before_user_created_hook?.encrypted_signature_key ||
        !!integration.supabase_settings?.before_user_created_hook?.signature_key
      const addToLists = integration.supabase_settings?.before_user_created_hook?.add_user_to_lists || []
      const customJsonField = integration.supabase_settings?.before_user_created_hook?.custom_json_field
      const rejectDisposableEmail = integration.supabase_settings?.before_user_created_hook?.reject_disposable_email

      return (
        <IntegrationCard
          key={integration.id}
          icon={<img src="/console/supabase.png" alt="Supabase" className="h-3.5" />}
          title={integration.name}
          titleTooltip={integration.id}
          subtitle={t`Authentication`}
          actions={cardActions(integration, () => openDrawer({ type: 'supabase', integration }), {
            label: t`Delete`,
            confirm: {
              title: t`Delete this integration?`,
              // Creating the integration created its templates and notifications
              // (supabase_templates.go, supabase_notifications.go); deleting it deletes them.
              content: t`Its 6 templates and 6 transactional notifications are deleted with it, and Supabase's hooks stop working. This cannot be undone.`
            }
          })}
        >
          <KeyValueList
            layout="stacked"
            items={[
              {
                label: t`Auth Email Hook`,
                value: supabaseHook(
                  hasAuthEmailHook,
                  credentialHint(integration, 'supabase.auth_email_hook.signature_key'),
                  supabaseWebhookURL('auth-email', workspace.id, integration.id)
                )
              },
              {
                label: t`Before User Created Hook`,
                value: supabaseHook(
                  hasBeforeUserCreatedHook,
                  credentialHint(integration, 'supabase.before_user_created_hook.signature_key'),
                  supabaseWebhookURL('before-user-created', workspace.id, integration.id)
                )
              },
              ...(hasBeforeUserCreatedHook && addToLists.length > 0
                ? [
                    {
                      label: t`Auto-subscribe to Lists`,
                      value: addToLists.map((listId) => lists.find((l) => l.id === listId)?.name || listId).join(', ')
                    }
                  ]
                : []),
              ...(hasBeforeUserCreatedHook
                ? [
                    {
                      label: t`Reject Disposable Email`,
                      value: rejectDisposableEmail ? t`Enabled` : t`Disabled`
                    }
                  ]
                : []),
              ...(hasBeforeUserCreatedHook && customJsonField
                ? [
                    {
                      label: t`User Metadata Field`,
                      value: workspace.settings?.custom_field_labels?.[customJsonField] || customJsonField
                    }
                  ]
                : [])
            ]}
          />
        </IntegrationCard>
      )
    }

    // Guarded on the settings object, not on the type alone: a record written before this
    // release, or by a build that has been rolled back, has none, and reading
    // api_key_email off it would take the whole screen down. It degrades to the card below.
    if (integration.type === 'zapier' && integration.zapier_settings) {
      return (
        <IntegrationCard
          key={integration.id}
          icon={zapierProvider.getIcon('', 14)}
          title={integration.name}
          titleTooltip={integration.id}
          subtitle={t`Triggers and actions`}
          status={
            <Pill tone="success" dot={false}>
              {t`Connected`}
            </Pill>
          }
          actions={cardActions(integration, () => openDrawer({ type: 'zapier', integration }), {
            label: t`Disconnect`,
            confirm: {
              title: t`Delete this connection?`,
              content: t`Deleting revokes the API key this connection minted, so any Zap still using it stops working. This action cannot be undone.`
            }
          })}
        >
          <KeyValueList
            layout="stacked"
            columns={2}
            items={[
              // Shown alongside the name because the two can disagree: renaming the card
              // never re-mints the key, so the address keeps the label it was created
              // under, and this is where an owner matches it to Settings → Team & API keys.
              {
                label: t`API key address`,
                value: <Mono>{integration.zapier_settings.api_key_email}</Mono>
              },
              { label: t`Connected`, value: formatConnectedOn(integration.created_at) }
            ]}
          />
        </IntegrationCard>
      )
    }

    // Any other type: its readable name (product names stay as they are), else the raw type
    const typeNames: Record<IntegrationType, string> = {
      email: t`Email`,
      sms: t`SMS`,
      whatsapp: 'WhatsApp',
      supabase: 'Supabase',
      llm: t`AI model`,
      firecrawl: 'Firecrawl',
      zapier: 'Zapier',
      turnstile: 'Cloudflare Turnstile'
    }
    const typeName = typeNames[integration.type] ?? integration.type
    return (
      <IntegrationCard
        key={integration.id}
        icon={<Blocks size={14} aria-hidden="true" className="text-ink-3" />}
        title={integration.name}
        titleTooltip={integration.id}
        subtitle={t`Type: ${typeName}`}
      />
    )
  }

  // The email providers are in Settings › Email sending, the AI models and Firecrawl in
  // Settings › AI › Assistant, Turnstile in Settings › Security › Sign-up protection.
  const appIntegrations = integrations.filter(
    (i) =>
      !(i.type === 'email' && i.email_provider) && i.type !== 'llm' && i.type !== 'firecrawl' && i.type !== 'turnstile'
  )

  // Several connections of each are allowed, so Connect stays once one exists.
  const availableApps = [
    {
      type: 'supabase' as const,
      icon: <img src="/console/supabase.png" alt="Supabase" className="h-3.5" />,
      name: 'Supabase',
      description: t`Send auth emails, add new users as contacts`
    },
    {
      type: 'zapier' as const,
      icon: zapierProvider.getIcon('', 14),
      name: zapierProvider.name,
      description: t`Triggers and actions in your Zaps`
    }
  ]

  return (
    <>
      <PageHeader title={t`Apps`} description={t`Connected services`} />

      {/* Old links and the docs of earlier versions still lead here to set up a provider. */}
      <Alert
        type="info"
        showIcon
        title={
          <Trans>
            Email providers are set up in{' '}
            <Link
              to="/console/workspace/$workspaceId/settings/$section"
              params={{ workspaceId: workspace.id, section: 'email-sending' }}
            >
              Email sending
            </Link>
            .
          </Trans>
        }
      />

      {appIntegrations.length > 0 ? (
        <section data-integrations-block="apps">
          <Panel title={t`Connected apps`}>
            <div className="flex flex-col gap-3">{appIntegrations.map(renderOtherIntegration)}</div>
          </Panel>
        </section>
      ) : null}

      <section data-integrations-block="available">
        <Panel flush title={t`Available apps`}>
          <ul data-unreset className="m-0 flex list-none flex-col divide-y divide-line-soft p-0">
            {availableApps.map((app) => (
              <li key={app.type} data-available-app={app.type} className="flex items-center gap-3 px-3.5 py-3">
                <span className="flex w-[88px] shrink-0">
                  <IntegrationIcon>{app.icon}</IntegrationIcon>
                </span>
                <span className="flex min-w-0 flex-1 flex-col">
                  <span className="text-sm font-medium text-ink">{app.name}</span>
                  <span className="text-xs text-ink-3">{app.description}</span>
                </span>
                {isOwner ? (
                  <Button
                    type="primary"
                    ghost
                    size="small"
                    aria-label={t`Connect ${app.name}`}
                    onClick={() => openDrawer({ type: app.type })}
                  >
                    {t`Connect`}
                  </Button>
                ) : null}
              </li>
            ))}
          </ul>
        </Panel>
      </section>

      {modals}
    </>
  )
}
