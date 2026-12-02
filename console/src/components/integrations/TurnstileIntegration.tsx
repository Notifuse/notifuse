import React, { useEffect } from 'react'
import { App, Form, Input } from 'antd'
import { useLingui } from '@lingui/react/macro'
import { Integration } from '../../services/api/types'
import { Panel } from '../layout'
import { SettingsRow, SettingsRows } from '../settings/SettingsRow'
import { useSecretPlaceholder } from '../settings/integrations/secrets'
import { RequiredLabel } from '../settings/integrations/FieldLabel'
import { useBrandName } from '../../hooks/useBrandName'

interface TurnstileIntegrationProps {
  integration?: Integration
  onSave: (integration: Integration) => Promise<void>
  isOwner: boolean
  formRef?: React.RefObject<{ submit: () => void } | null>
}

/** The rows of a Cloudflare Turnstile integration: its name, its site key and its secret key. */
export const TurnstileIntegration: React.FC<TurnstileIntegrationProps> = ({ integration, onSave, isOwner, formRef }) => {
  const { t } = useLingui()
  const { message } = App.useApp()
  const brand = useBrandName()
  const [form] = Form.useForm()
  const secretPlaceholder = useSecretPlaceholder(integration)

  // Expose form instance to parent via ref
  useEffect(() => {
    if (formRef) {
      ;(formRef as React.MutableRefObject<{ submit: () => void } | null>).current = form
    }
  }, [form, formRef])

  useEffect(() => {
    form.setFieldsValue({
      name: integration?.name ?? 'Cloudflare Turnstile',
      site_key: integration?.turnstile_settings?.site_key ?? ''
    })
  }, [integration, form])

  const handleSave = async (values: Record<string, unknown>) => {
    if (!isOwner) {
      message.error(t`Only workspace owners can modify integrations`)
      return
    }
    const text = (value: unknown): string => (typeof value === 'string' ? value.trim() : '')
    const secret = text(values.secret_key)
    try {
      await onSave({
        id: integration?.id || `int_${Date.now()}`,
        name: text(values.name) || 'Cloudflare Turnstile',
        type: 'turnstile',
        turnstile_settings: {
          site_key: text(values.site_key),
          // Left out when not typed again: the server keeps the stored one.
          secret_key: secret !== '' ? secret : undefined
        },
        created_at: integration?.created_at || new Date().toISOString(),
        updated_at: new Date().toISOString()
      })
    } catch (error) {
      // The page reports a failed save itself, and a field that does not validate shows under
      // the field: a toast here would be the second one.
      console.error('Failed to save Turnstile integration:', error)
    }
  }

  const secretStored = Boolean(
    integration?.credential_hints?.['turnstile.secret_key'] || integration?.turnstile_settings?.encrypted_secret_key
  )

  return (
    <Form form={form} layout="vertical" component={false} onFinish={handleSave} disabled={!isOwner}>
      <Panel title={t`Integration`}>
        <SettingsRows>
          <SettingsRow label={<RequiredLabel>{t`Name`}</RequiredLabel>} help={t`On the card`} htmlFor="name">
            <Form.Item name="name" rules={[{ required: true, message: t`Please enter integration name` }]}>
              <Input placeholder={t`e.g., Blog sign-ups`} />
            </Form.Item>
          </SettingsRow>
        </SettingsRows>
      </Panel>

      <Panel title={t`Widget`}>
        <SettingsRows>
          <SettingsRow
            label={<RequiredLabel>{t`Site key`}</RequiredLabel>}
            help={t`From Cloudflare › Turnstile. Public: it is added to your pages`}
            htmlFor="site_key"
          >
            <Form.Item
              name="site_key"
              rules={[{ required: true, whitespace: true, message: t`Please enter the site key` }]}
            >
              <Input placeholder="0x4AAAAAAA…" />
            </Form.Item>
          </SettingsRow>
          <SettingsRow
            label={integration ? t`Secret key` : <RequiredLabel>{t`Secret key`}</RequiredLabel>}
            help={t`From the same widget. ${brand} checks each sign-up with it`}
            htmlFor="secret_key"
          >
            <Form.Item
              name="secret_key"
              extra={integration && secretStored ? t`Leave blank to keep the existing secret key` : undefined}
              rules={integration ? [] : [{ required: true, whitespace: true, message: t`Please enter the secret key` }]}
            >
              <Input.Password
                autoComplete="new-password"
                placeholder={secretPlaceholder('turnstile.secret_key', secretStored, '0x4AAAAAAA…')}
              />
            </Form.Item>
          </SettingsRow>
        </SettingsRows>
      </Panel>
    </Form>
  )
}
