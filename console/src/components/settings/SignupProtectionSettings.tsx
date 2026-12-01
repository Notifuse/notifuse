import { useRef, useState } from 'react'
import { Alert, App, Button, Tooltip } from 'antd'
import { useLingui } from '@lingui/react/macro'
import { Copy, Plus, ShieldCheck } from 'lucide-react'

import type { Integration, Workspace } from '../../services/api/types'
import { workspaceService } from '../../services/api/workspace'
import { copyToClipboard } from '../../lib/copyToClipboard'
import { TurnstileIntegration } from '../integrations/TurnstileIntegration'
import { Mono, Panel, Pill, RadioCards } from '../layout'
import { SettingsSectionHeader } from './SettingsSectionHeader'
import { IntegrationIcon } from './integrations/IntegrationCard'
import { IntegrationDrawer } from './integrations/IntegrationDrawer'
import { refusalMessage, useIntegrationActions } from './integrations/useIntegrationActions'
import { useBrandName } from '../../hooks/useBrandName'

interface SignupProtectionSettingsProps {
  workspace: Workspace | null
  onSave: (updatedWorkspace: Workspace) => Promise<void>
  isOwner: boolean
}

type FormRef = { submit: () => void } | null

/** The drawer on screen, and the integration it edits (none to add one). */
type OpenDrawer = { integration?: Integration }

/** The radio value of "no protection": integration ids are never empty. */
const OFF = ''

/** The script path the notification center serves (notification_center/vite.protection.config.ts). */
const SCRIPT_PATH = '/notification-center/subscribe-protection.js'

const trimSlash = (url: string) => url.replace(/\/+$/, '')

/** Escapes a value for a double-quoted HTML attribute. */
const attribute = (value: string) =>
  value.replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;').replace(/>/g, '&gt;')

/**
 * The tag a form on another site adds to send a token with its sign-ups: the script from the API
 * endpoint, protecting the sign-ups sent to the API endpoint and to the custom endpoint.
 */
// eslint-disable-next-line react-refresh/only-export-components -- shared with its test
export function protectionTag(workspace: Workspace, siteKey: string, apiEndpoint: string): string {
  const api = trimSlash(apiEndpoint || window.location.origin)
  const origins = [api]
  const custom = workspace.settings.custom_endpoint_url ? trimSlash(workspace.settings.custom_endpoint_url) : ''
  if (custom && custom !== api) origins.push(custom)
  return `<script src="${attribute(api + SCRIPT_PATH)}" data-workspace-id="${attribute(workspace.id)}" data-site-key="${attribute(siteKey)}" data-endpoint="${attribute(origins.join(' '))}" defer></script>`
}

/**
 * Settings › Security › Sign-up protection: the Cloudflare Turnstile integrations, and the one
 * that protects the workspace's public sign-ups. Owners only.
 */
export function SignupProtectionSettings({ workspace, onSave, isOwner }: SignupProtectionSettingsProps) {
  const { t } = useLingui()
  const { message } = App.useApp()
  const brand = useBrandName()
  const [drawer, setDrawer] = useState<OpenDrawer | null>(null)
  const [selecting, setSelecting] = useState(false)
  const { saving, saveIntegration, confirmDelete } = useIntegrationActions(workspace, onSave)
  const formRef = useRef<FormRef>(null)

  if (!workspace) return null

  const turnstiles = (workspace.integrations ?? []).filter((integration) => integration.type === 'turnstile')
  const selectedId = workspace.settings.bot_protection_integration_id ?? OFF
  const selected = turnstiles.find((integration) => integration.id === selectedId)
  // The selected integration was removed by a request that raced the selection.
  const selectedMissing = selectedId !== OFF && !selected

  const select = async (integrationId: string) => {
    setSelecting(true)
    try {
      const response = await workspaceService.setBotProtection({
        workspace_id: workspace.id,
        integration_id: integrationId
      })
      const id = response.bot_protection_integration_id
      await onSave({ ...workspace, settings: { ...workspace.settings, bot_protection_integration_id: id || undefined } })
      message.success(id ? t`Sign-up protection turned on` : t`Sign-up protection turned off`)
    } catch (error) {
      message.error(refusalMessage(error) ?? t`Failed to change sign-up protection`)
    } finally {
      setSelecting(false)
    }
  }

  const copy = async (text: string) => {
    if (await copyToClipboard(text)) message.success(t`Copied to clipboard`)
    else message.error(t`Failed to copy to clipboard`)
  }

  const options = [
    { value: OFF, title: t`Off`, description: t`Public sign-ups are not checked` },
    ...turnstiles.map((integration) => ({
      value: integration.id,
      title: integration.name,
      description: <Mono>{integration.turnstile_settings?.site_key}</Mono>
    }))
  ]

  const row = (integration: Integration) => {
    const inUse = integration.id === selectedId
    const remove = (
      <Button size="small" danger disabled={inUse} onClick={() => confirmDelete(integration.id)}>
        {t`Remove`}
      </Button>
    )
    return (
      <div
        key={integration.id}
        data-turnstile-row={integration.id}
        className="flex flex-wrap items-center justify-between gap-3 rounded-md border border-line-soft px-3 py-2.5"
      >
        <span className="flex min-w-0 items-center gap-3">
          <span aria-hidden="true">
            <IntegrationIcon>
              <ShieldCheck size={14} />
            </IntegrationIcon>
          </span>
          <span className="flex min-w-0 flex-col">
            <span className="inline-flex items-center gap-2 text-sm font-medium text-ink">
              {integration.name}
              {inUse ? <Pill tone="success">{t`In use`}</Pill> : null}
            </span>
            <span className="text-xs text-ink-3">
              <Mono>{integration.turnstile_settings?.site_key}</Mono>
            </span>
          </span>
        </span>
        {isOwner ? (
          <span className="inline-flex gap-2">
            <Button size="small" onClick={() => setDrawer({ integration })}>
              {t`Edit`}
            </Button>
            {inUse ? <Tooltip title={t`Turn sign-up protection off, or select another integration, first`}>{remove}</Tooltip> : remove}
          </span>
        ) : null}
      </div>
    )
  }

  // The tags other sites add: the selected widget's once the protection is on, and each widget's
  // before, so that a form can carry its tag before the protection refuses sign-ups without one.
  const tags = (selected ? [selected] : selectedMissing ? [] : turnstiles).flatMap((integration) => {
    const siteKey = integration.turnstile_settings?.site_key
    return siteKey ? [{ integration, tag: protectionTag(workspace, siteKey, window.API_ENDPOINT) }] : []
  })

  return (
    <>
      <SettingsSectionHeader
        title={t`Sign-up protection`}
        description={t`Check with Cloudflare Turnstile that a person, not a bot, signs up to your public lists.`}
      />

      {selectedMissing ? (
        <Alert
          type="warning"
          showIcon
          title={t`The integration selected to protect sign-ups no longer exists: every public sign-up is refused.`}
          action={
            isOwner ? (
              <Button size="small" onClick={() => select(OFF)} loading={selecting}>
                {t`Turn off`}
              </Button>
            ) : undefined
          }
        />
      ) : null}

      <section data-signup-protection-block="selection">
        <Panel
          title={t`Protection`}
          footer={t`Your blog is protected automatically, within 5 minutes. After turning it on, sign up once on your blog: a wrong site key, or a domain Cloudflare does not allow, refuses everyone.`}
        >
          <RadioCards
            name="bot-protection"
            ariaLabel={t`Sign-up protection`}
            options={options}
            value={selectedMissing ? undefined : selectedId}
            onChange={(value) => select(value)}
            disabled={!isOwner || selecting}
          />
        </Panel>
      </section>

      <section data-signup-protection-block="integrations">
        <Panel
          title={t`Cloudflare Turnstile`}
          extra={
            isOwner ? (
              <Button icon={<Plus size={14} aria-hidden="true" />} onClick={() => setDrawer({})}>
                {t`Connect`}
              </Button>
            ) : null
          }
        >
          <div className="flex flex-col gap-2.5">
            <p className="m-0 text-xs text-ink-3">
              {t`Create a widget in your Cloudflare dashboard, allow your blog's domain and the domains of your other forms, then add its keys here.`}
            </p>
            {turnstiles.length === 0 ? (
              <span className="text-sm text-ink-3">{t`No Turnstile widget connected yet`}</span>
            ) : (
              turnstiles.map(row)
            )}
          </div>
        </Panel>
      </section>

      {tags.length > 0 ? (
        <section data-signup-protection-block="other-sites">
          <Panel
            title={t`Forms on other sites`}
            footer={t`A form that posts without fetch calls window.NotifuseSubscribeProtection.getToken() and sends the token as bot_protection_token. Without it, its sign-ups are refused.`}
          >
            <div className="flex flex-col gap-2.5">
              <p className="m-0 text-xs text-ink-3">
                {selected
                  ? t`Add this tag to every page with a sign-up form that posts to ${brand}:`
                  : t`Before turning the protection on, add the tag of the widget you will select to every page with a sign-up form that posts to ${brand}:`}
              </p>
              {tags.map(({ integration, tag }) => (
                <div key={integration.id} className="flex flex-col gap-2">
                  {tags.length > 1 ? <span className="text-sm font-medium text-ink">{integration.name}</span> : null}
                  <pre
                    data-protection-tag={integration.id}
                    className="m-0 rounded-md border border-line-soft bg-subtle px-3.5 py-3 font-mono text-xs break-all whitespace-pre-wrap text-ink-2"
                  >
                    {tag}
                  </pre>
                  <span>
                    <Button size="small" icon={<Copy size={14} aria-hidden="true" />} onClick={() => copy(tag)}>
                      {t`Copy`}
                    </Button>
                  </span>
                </div>
              ))}
            </div>
          </Panel>
        </section>
      ) : null}

      {drawer ? (
        <IntegrationDrawer
          onClose={() => setDrawer(null)}
          title={drawer.integration ? t`Edit Cloudflare Turnstile integration` : t`Add Cloudflare Turnstile integration`}
          topActions={
            <Button type="primary" onClick={() => formRef.current?.submit()} loading={saving} disabled={!isOwner}>
              {t`Save`}
            </Button>
          }
          backLabel={t`Sign-up protection`}
        >
          <TurnstileIntegration
            integration={drawer.integration}
            onSave={(integration) =>
              saveIntegration('turnstile', integration, {
                editing: Boolean(drawer.integration),
                success: t`Turnstile integration saved successfully`,
                failure: t`Failed to save Turnstile integration`,
                onSaved: () => setDrawer(null)
              })
            }
            isOwner={isOwner}
            formRef={formRef}
          />
        </IntegrationDrawer>
      ) : null}
    </>
  )
}
