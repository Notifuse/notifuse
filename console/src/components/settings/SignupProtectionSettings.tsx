import { useRef, useState } from 'react'
import { Alert, App, Button, Switch, Tooltip } from 'antd'
import { useLingui } from '@lingui/react/macro'
import { Copy, Plus, ShieldCheck } from 'lucide-react'

import type { Integration, Workspace } from '../../services/api/types'
import { workspaceService } from '../../services/api/workspace'
import { copyToClipboard } from '../../lib/copyToClipboard'
import { TurnstileIntegration } from '../integrations/TurnstileIntegration'
import { Mono, Panel, Pill } from '../layout'
import { SettingsSectionHeader } from './SettingsSectionHeader'
import { IntegrationIcon } from './integrations/IntegrationCard'
import { IntegrationDrawer } from './integrations/IntegrationDrawer'
import { refusalMessage, useIntegrationActions } from './integrations/useIntegrationActions'
import { useBrandName } from '../../hooks/useBrandName'

interface SignupProtectionSettingsProps {
  workspace: Workspace | null
  onSave: (updatedWorkspace: Workspace) => Promise<void>
}

type FormRef = { submit: () => void } | null

/** The drawer on screen, and the integration it edits (none to add one). */
type OpenDrawer = { integration?: Integration }

/** The id of "no captcha": integration ids are never empty. */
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
 * Settings › Security › Captcha: the Cloudflare Turnstile widget, and the switch that makes it
 * check the workspace's public sign-ups. Owners only: the page is not offered to other members.
 *
 * The console manages one widget. The API can create more: they are all listed, and the switch
 * uses the current one, the selected widget or else the first.
 */
export function SignupProtectionSettings({ workspace, onSave }: SignupProtectionSettingsProps) {
  const { t } = useLingui()
  const { message } = App.useApp()
  const brand = useBrandName()
  const [drawer, setDrawer] = useState<OpenDrawer | null>(null)
  const [selecting, setSelecting] = useState(false)
  const { saving, deleting, saveIntegration, confirmDelete } = useIntegrationActions(workspace, onSave)
  const formRef = useRef<FormRef>(null)

  if (!workspace) return null

  const turnstiles = (workspace.integrations ?? []).filter((integration) => integration.type === 'turnstile')
  const selectedId = workspace.settings.bot_protection_integration_id ?? OFF
  const selected = turnstiles.find((integration) => integration.id === selectedId)
  // The selected integration was removed by a request that raced the selection.
  const selectedMissing = selectedId !== OFF && !selected
  // The widget the switch turns on, and whose tag other sites add.
  const current = selectedMissing ? undefined : (selected ?? turnstiles[0])
  const on = Boolean(selected)

  const select = async (integrationId: string) => {
    setSelecting(true)
    try {
      const response = await workspaceService.setBotProtection({
        workspace_id: workspace.id,
        integration_id: integrationId
      })
      const id = response.bot_protection_integration_id
      await onSave({ ...workspace, settings: { ...workspace.settings, bot_protection_integration_id: id || undefined } })
      message.success(id ? t`Captcha turned on` : t`Captcha turned off`)
    } catch (error) {
      message.error(refusalMessage(error) ?? t`Failed to change the captcha`)
    } finally {
      setSelecting(false)
    }
  }

  const copy = async (text: string) => {
    if (await copyToClipboard(text)) message.success(t`Copied to clipboard`)
    else message.error(t`Failed to copy to clipboard`)
  }

  const row = (integration: Integration) => {
    const inUse = integration.id === selectedId
    const remove = (
      <Button size="small" danger disabled={inUse || selecting} onClick={() => confirmDelete(integration.id)}>
        {t`Remove`}
      </Button>
    )
    const pill =
      integration.id !== current?.id ? null : on ? (
        <Pill tone="success">{t`In use`}</Pill>
      ) : turnstiles.length > 1 ? (
        <Pill tone="neutral">{t`Will be used`}</Pill>
      ) : null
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
              {pill}
            </span>
            <span className="text-xs text-ink-3">
              <Mono>{integration.turnstile_settings?.site_key}</Mono>
            </span>
          </span>
        </span>
        <span className="inline-flex gap-2">
          <Button size="small" disabled={selecting} onClick={() => setDrawer({ integration })}>
            {t`Edit`}
          </Button>
          {inUse ? (
            // A disabled button fires no mouse events: the span carries the tooltip.
            <Tooltip title={t`Turn the captcha off first`}>
              <span className="inline-flex">{remove}</span>
            </Tooltip>
          ) : (
            remove
          )}
        </span>
      </div>
    )
  }

  // The tag other sites add: the current widget's, shown before the captcha is on so that a form
  // can carry it before sign-ups without a token are refused.
  const siteKey = current?.turnstile_settings?.site_key
  const tag = current && siteKey ? protectionTag(workspace, siteKey, window.API_ENDPOINT) : ''
  const currentName = current?.name ?? ''

  return (
    <>
      <SettingsSectionHeader
        title={t`Captcha`}
        description={t`Cloudflare Turnstile checks that a person, not a bot, signs up to your public lists. Most visitors have nothing to do.`}
      />

      {selectedMissing ? (
        <Alert
          type="warning"
          showIcon
          title={t`The widget selected for the captcha no longer exists: every public sign-up is refused.`}
          action={
            <Button size="small" onClick={() => select(OFF)} loading={selecting}>
              {t`Turn off`}
            </Button>
          }
        />
      ) : null}

      <section data-signup-protection-block="integrations">
        <Panel
          title={t`Cloudflare Turnstile`}
          extra={
            turnstiles.length === 0 ? (
              <Button icon={<Plus size={14} aria-hidden="true" />} disabled={selecting} onClick={() => setDrawer({})}>
                {t`Connect`}
              </Button>
            ) : null
          }
        >
          <div className="flex flex-col gap-2.5">
            {turnstiles.length === 0 ? (
              <p className="m-0 text-xs text-ink-3">
                {t`Create a widget in your Cloudflare dashboard, allow your blog's domain and the domains of your other forms, then add its keys here.`}
              </p>
            ) : (
              turnstiles.map(row)
            )}
            {turnstiles.length > 1 && current ? (
              <Alert
                type="info"
                showIcon
                title={
                  on
                    ? t`The captcha uses ${currentName}. Remove the other widgets.`
                    : t`The captcha will use ${currentName}. Remove the other widgets.`
                }
              />
            ) : null}
          </div>
        </Panel>
      </section>

      <section data-signup-protection-block="selection">
        <Panel
          title={t`Protection`}
          footer={t`Your blog is protected automatically, with no theme change, within 5 minutes. After turning the captcha on, sign up once on your blog: a wrong site key, or a domain Cloudflare does not allow, refuses everyone.`}
        >
          <div className="flex flex-col gap-2">
            <span className="inline-flex items-center gap-3">
              <Switch
                aria-label={t`Captcha`}
                checked={on}
                loading={selecting}
                disabled={!current || saving || deleting}
                onChange={(checked) => select(checked && current ? current.id : OFF)}
              />
              <span className="text-sm text-ink">{on ? t`On` : t`Off`}</span>
            </span>
            {turnstiles.length === 0 ? (
              <span className="text-xs text-ink-3">{t`Connect a Cloudflare Turnstile widget first`}</span>
            ) : null}
          </div>
        </Panel>
      </section>

      {tag ? (
        <section data-signup-protection-block="other-sites">
          <Panel
            title={t`Forms on other sites`}
            footer={t`A form that posts with fetch and a JSON body needs nothing else. A form that posts another way calls window.NotifuseSubscribeProtection.getToken() and sends the token as bot_protection_token. Once the captcha is on, sign-ups without a token are refused.`}
          >
            <div className="flex flex-col gap-2.5">
              <p className="m-0 text-xs text-ink-3">
                {on
                  ? t`Add this tag to every page with a sign-up form that posts to ${brand}:`
                  : t`Before turning the captcha on, add this tag to every page with a sign-up form that posts to ${brand}:`}
              </p>
              <pre
                data-protection-tag={current?.id}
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
          </Panel>
        </section>
      ) : null}

      {drawer ? (
        <IntegrationDrawer
          onClose={() => setDrawer(null)}
          title={drawer.integration ? t`Edit Cloudflare Turnstile integration` : t`Add Cloudflare Turnstile integration`}
          topActions={
            <Button type="primary" onClick={() => formRef.current?.submit()} loading={saving}>
              {t`Save`}
            </Button>
          }
          backLabel={t`Captcha`}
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
            isOwner
            formRef={formRef}
          />
        </IntegrationDrawer>
      ) : null}
    </>
  )
}
