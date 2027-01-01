import { useCallback, useEffect, useState, type ReactNode } from 'react'
import { App, Form, Segmented, Switch, Tooltip } from 'antd'
import { Info } from 'lucide-react'
import { useLingui } from '@lingui/react/macro'
import type { Workspace } from '../../services/api/types'
import { workspaceService, type UnknownTrackingConsent } from '../../services/api/workspace'
import { getEmailTrackingPolicy, TRACKING_DOCS_URL } from '../../lib/emailTracking'
import { HelpTip, PageHeader, Panel } from '../layout'
import { SettingsRow, SettingsRows } from './SettingsRow'
import { SettingsSaveBar } from './SettingsSaveBar'

interface EmailTrackingSettingsProps {
  workspace: Workspace
  onWorkspaceUpdate: (workspace: Workspace) => void
  isOwner: boolean
  /** The id of the section, the target of a link to it. */
  id?: string
}

interface EmailTrackingFormValues {
  opens_tracking_enabled: boolean
  clicks_tracking_enabled: boolean
  unknown_consent: UnknownTrackingConsent
}

/** The stored policy as the form holds it: the load and Discard both read from here. */
function toFormValues(workspace: Workspace): EmailTrackingFormValues {
  const tracking = getEmailTrackingPolicy(workspace.settings)
  return {
    opens_tracking_enabled: tracking.opens_enabled,
    clicks_tracking_enabled: tracking.clicks_enabled,
    unknown_consent: tracking.unknown_consent
  }
}

/**
 * Settings › Email sending › Email tracking: opens, clicks, and what to do for contacts whose
 * consent is not recorded. Its own form and save bar, rendered last on the page: the bar is a
 * sibling of the section, so it rides the whole page (see SettingsSaveBar).
 */
export function EmailTrackingSettings({
  workspace,
  onWorkspaceUpdate,
  isOwner,
  id
}: EmailTrackingSettingsProps) {
  const { t } = useLingui()
  const { message } = App.useApp()
  const [form] = Form.useForm<EmailTrackingFormValues>()
  const [saving, setSaving] = useState(false)
  const [touched, setTouched] = useState(false)

  // The stored policy, not the workspace object: a provider saved above on the same page brings a
  // new workspace, and must not wipe tracking edits not saved yet.
  const storedKey = JSON.stringify(toFormValues(workspace))
  useEffect(() => {
    if (!isOwner) return
    form.setFieldsValue(JSON.parse(storedKey) as EmailTrackingFormValues)
    setTouched(false)
  }, [storedKey, form, isOwner])

  const handleDiscard = useCallback(() => {
    form.setFieldsValue(JSON.parse(storedKey) as EmailTrackingFormValues)
    setTouched(false)
  }, [form, storedKey])

  const handleSave = async (values: EmailTrackingFormValues) => {
    setSaving(true)
    // The provider roles are set above on the same page: left out, the server keeps the stored
    // ones (PreserveOmitted) rather than a choice this page loaded before it changed.
    const settings = { ...workspace.settings }
    delete settings.marketing_email_provider_id
    delete settings.transactional_email_provider_id
    delete settings.marketing_fallback_ids
    delete settings.transactional_fallback_ids
    try {
      await workspaceService.update({
        ...workspace,
        settings: {
          ...settings,
          // The single switch stays in step for readers that only know it.
          email_tracking_enabled: values.opens_tracking_enabled || values.clicks_tracking_enabled,
          email_tracking: {
            opens_enabled: values.opens_tracking_enabled,
            clicks_enabled: values.clicks_tracking_enabled,
            unknown_consent: values.unknown_consent
          }
        }
      })
      const response = await workspaceService.get(workspace.id)
      onWorkspaceUpdate(response.workspace)
      setTouched(false)
      message.success(t`Email tracking settings saved`)
    } catch (error: unknown) {
      console.error('Failed to update email tracking settings', error)
      message.error((error as Error)?.message || t`Failed to save email tracking settings`)
    } finally {
      setSaving(false)
    }
  }

  const header = (
    <PageHeader
      level="section"
      title={
        <HelpTip
          title={t`Email tracking`}
          label={t`About email tracking`}
          icon="info"
        >
          {t`Tracked links use the custom domain set in General.`}
        </HelpTip>
      }
    />
  )

  const consentLabel = (
    <span className="inline-flex items-center gap-1">
      {t`Contacts without recorded consent`}
      <Tooltip
        title={t`A contact's own consent always wins. This choice applies to contacts whose consent to open and click tracking is not recorded. Some regulators, such as the Italian Garante and the French CNIL, expect tracking to require consent.`}
      >
        <Info size={13} aria-label={t`About consent`} className="text-ink-3" />
      </Tooltip>
    </span>
  )
  const consentHelp = (
    <>
      {t`A contact's own consent always wins.`}{' '}
      <a href={TRACKING_DOCS_URL} target="_blank" rel="noopener noreferrer">
        {t`Learn more`}
      </a>
    </>
  )
  const opensHelp = t`An invisible image in each email records when it is opened`
  const clicksHelp = t`Links go through a redirect that records each click`

  if (!isOwner) {
    const policy = getEmailTrackingPolicy(workspace.settings)
    const onOff = (enabled: boolean) => (enabled ? t`On` : t`Off`)
    const readValue = (value: ReactNode) => <div className="text-sm text-ink">{value}</div>
    return (
      <section id={id} className="flex flex-col gap-3">
        {header}
        <Panel>
          <SettingsRows>
            <SettingsRow label={t`Opens`} help={opensHelp}>
              {readValue(onOff(policy.opens_enabled))}
            </SettingsRow>
            <SettingsRow label={t`Clicks`} help={clicksHelp}>
              {readValue(onOff(policy.clicks_enabled))}
            </SettingsRow>
            <SettingsRow label={consentLabel} help={consentHelp}>
              {readValue(policy.unknown_consent === 'no_track' ? t`Not tracked` : t`Tracked`)}
            </SettingsRow>
          </SettingsRows>
        </Panel>
      </section>
    )
  }

  return (
    <>
      <section id={id} className="flex flex-col gap-3">
        {header}
        <Form form={form} layout="vertical" onFinish={handleSave} onValuesChange={() => setTouched(true)}>
          <Panel>
            <SettingsRows>
              <SettingsRow label={t`Opens`} help={opensHelp} htmlFor="opens_tracking_enabled">
                <Form.Item name="opens_tracking_enabled" valuePropName="checked">
                  <Switch />
                </Form.Item>
              </SettingsRow>
              <SettingsRow label={t`Clicks`} help={clicksHelp} htmlFor="clicks_tracking_enabled">
                <Form.Item name="clicks_tracking_enabled" valuePropName="checked">
                  <Switch />
                </Form.Item>
              </SettingsRow>
              <SettingsRow label={consentLabel} help={consentHelp}>
                <Form.Item name="unknown_consent">
                  <Segmented
                    options={[
                      { label: t`Track`, value: 'track' },
                      { label: t`Don't track`, value: 'no_track' }
                    ]}
                  />
                </Form.Item>
              </SettingsRow>
            </SettingsRows>
          </Panel>
        </Form>
      </section>

      {/* A sibling of the section on purpose — see SettingsSaveBar for why. */}
      <SettingsSaveBar
        dirty={touched}
        saving={saving}
        onSave={() => form.submit()}
        onDiscard={handleDiscard}
        leaveWarning={t`Your email tracking settings have not been saved. Leaving this page discards them.`}
      />
    </>
  )
}
