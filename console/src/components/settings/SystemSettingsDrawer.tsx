import { useState, useEffect, useCallback, useRef } from 'react'
import {
  Drawer,
  Form,
  Input,
  InputNumber,
  Switch,
  Button,
  Row,
  Col,
  Typography,
  Divider,
  App,
  Tooltip,
  Space,
  Spin,
  Select
} from 'antd'
import {
  SettingOutlined,
  ThunderboltOutlined,
  InfoCircleOutlined
} from '@ant-design/icons'
import { useLingui } from '@lingui/react/macro'
import { useBrandName } from '../../hooks/useBrandName'
import { settingsApi } from '../../services/api/settings'
import { SsoLicenceNotice } from '../license/SsoLicenceNotice'
import {
  RetentionDefaultsSection,
  type RetentionDefaultsHandle,
  type RetentionDefaultsState
} from './data_retention/RetentionDefaultsSection'
import { SettingsSaveBar } from './SettingsSaveBar'
import { parseRootEmails } from '../../services/api/auth'
import {
  AUDIT_LOG_DEFAULT_RETENTION_DAYS,
  AUDIT_LOG_MAX_RETENTION_DAYS,
  AUDIT_LOG_MIN_RETENTION_DAYS
} from '../../services/api/audit_log'
import type { SystemSettingsData, SystemTwoFactorSettings } from '../../types/settings'
import { SystemSecuritySettings } from './SystemSecuritySettings'
import { RootSessionRefused } from '../two_factor/RootSessionRefused'
import { twoFactorErrorCode } from '../../services/api/twoFactor'
import { useTwoFactorErrorMessage } from '../two_factor/useTwoFactorErrorMessage'
import { BrandingSettings, type StoredBranding } from './BrandingSettings'
import { licenseRefusal } from '../../services/api/licenseErrors'
import { useLicense } from '../../hooks/useLicense'
import { waitForRestart } from './waitForRestart'

const { Text, Title } = Typography

const NO_RETENTION_EDIT: RetentionDefaultsState = { dirty: false, tooShort: false }

// A field left empty, or a switch left off, reads the same whether the server sent it or not.
const comparable = (value: unknown) => JSON.stringify(value === undefined || value === '' || value === false ? null : value)

export function SystemSettingsDrawer() {
  const { t } = useLingui()
  const brand = useBrandName()
  const { message, modal } = App.useApp()
  const [open, setOpen] = useState(false)
  const [loading, setLoading] = useState(false)
  const [saving, setSaving] = useState(false)
  const [testingSmtp, setTestingSmtp] = useState(false)
  const [envOverrides, setEnvOverrides] = useState<Record<string, boolean>>({})
  const [originalApiEndpoint, setOriginalApiEndpoint] = useState('')
  const [twoFactorSettings, setTwoFactorSettings] = useState<SystemTwoFactorSettings | undefined>()
  // The root user has two-factor authentication and this session was opened without it.
  const [sessionRefused, setSessionRefused] = useState(false)
  const twoFactorErrorMessage = useTwoFactorErrorMessage()
  const [form] = Form.useForm<SystemSettingsData>()
  const { refresh: refreshLicense } = useLicense()
  const [storedBranding, setStoredBranding] = useState<StoredBranding>({
    name: '',
    logoUrl: '',
    iconUrl: '',
    hideHelpMenu: false,
    backgroundUrl: ''
  })
  const [brandingError, setBrandingError] = useState<string | undefined>()
  // Set when Clear or Reset branding is used: setting a field from code does not mark it touched.
  const [brandingEdited, setBrandingEdited] = useState(false)
  // The settings as the server returned them: what the form is compared with, and goes back to.
  const [stored, setStored] = useState<SystemSettingsData | undefined>()
  const [retentionEdit, setRetentionEdit] = useState<RetentionDefaultsState>(NO_RETENTION_EDIT)
  const retentionRef = useRef<RetentionDefaultsHandle>(null)

  const fetchSettings = useCallback(async () => {
    setLoading(true)
    try {
      const response = await settingsApi.get()
      // Convert 0 port values to undefined so optional port fields appear empty
      const settings = {
        ...response.settings,
        smtp_bridge_port: response.settings.smtp_bridge_port || undefined,
        // Always registered, so a save always carries the five keys, even to a server that
        // has never stored a brand.
        branding_name: response.settings.branding_name ?? '',
        branding_logo_url: response.settings.branding_logo_url ?? '',
        branding_icon_url: response.settings.branding_icon_url ?? '',
        branding_hide_help_menu: response.settings.branding_hide_help_menu ?? false,
        branding_background_url: response.settings.branding_background_url ?? ''
      }
      form.resetFields()
      form.setFieldsValue(settings)
      setStored(settings as SystemSettingsData)
      setRetentionEdit(NO_RETENTION_EDIT)
      setStoredBranding({
        name: settings.branding_name,
        logoUrl: settings.branding_logo_url,
        iconUrl: settings.branding_icon_url,
        hideHelpMenu: settings.branding_hide_help_menu,
        backgroundUrl: settings.branding_background_url
      })
      setBrandingError(response.branding_error || undefined)
      setBrandingEdited(false)
      setEnvOverrides(response.env_overrides || {})
      setOriginalApiEndpoint(response.settings.api_endpoint || '')
      setTwoFactorSettings(response.two_factor)
      setSessionRefused(false)
    } catch (err) {
      if (twoFactorErrorCode(err) === 'two_factor_required') {
        setSessionRefused(true)
      } else {
        message.error(err instanceof Error ? err.message : t`Failed to load settings`)
      }
    } finally {
      setLoading(false)
    }
  }, [form, message, t])

  useEffect(() => {
    if (open) {
      fetchSettings()
    }
  }, [open, fetchSettings])

  const bridgeEnabled = Form.useWatch('smtp_bridge_enabled', form)
  const oidcEnabled = Form.useWatch('oidc_enabled', form)
  const oidcAutoCreate = Form.useWatch('oidc_auto_create_users', form)

  const values = Form.useWatch([], form) as Partial<SystemSettingsData> | undefined
  const settingsDirty =
    !loading &&
    stored !== undefined &&
    // Clearing a stored brand that cannot be read changes no field, and is still an edit.
    ((!!brandingError && brandingEdited) ||
      Object.entries(values ?? {}).some(
        ([field, value]) => comparable(value) !== comparable(stored[field as keyof SystemSettingsData])
      ))
  const dirty = !loading && !sessionRefused && (settingsDirty || retentionEdit.dirty)

  const isOverridden = (field: string) => envOverrides[field] === true

  // The server runs a bridge without a domain, and one set by the environment cannot be
  // completed here: asking for its fields would only block every other setting.
  const requiredWithBridge = !!bridgeEnabled && !isOverridden('smtp_bridge_enabled')
  // A bridge that has its certificate and key keeps both: without one of them, the server may
  // not start again.
  const requiredBridgeTLS =
    requiredWithBridge ||
    (!!bridgeEnabled && !!stored?.smtp_bridge_tls_cert_base64 && !!stored?.smtp_bridge_tls_key_base64)

  // Validates the root_email field, which may hold one or more emails. The form
  // store value is a comma-joined string (post-normalize), but accept an array
  // too in case validation runs before normalize.
  const validateRootEmails = (_rule: unknown, value: unknown): Promise<void> => {
    const emails = Array.isArray(value)
      ? value.map((email) => String(email).trim()).filter(Boolean)
      : parseRootEmails(typeof value === 'string' ? value : '')
    if (emails.length === 0) {
      return Promise.reject(new Error(t`At least one root email is required`))
    }
    const emailRegex = /^[^\s@]+@[^\s@]+\.[^\s@]+$/
    const invalid = emails.filter((email) => !emailRegex.test(email))
    if (invalid.length > 0) {
      return Promise.reject(new Error(t`Invalid email: ${invalid.join(', ')}`))
    }
    return Promise.resolve()
  }

  const renderEnvHint = (field: string) => {
    if (!isOverridden(field)) return null
    return (
      <Text type="secondary" style={{ fontSize: 11 }}>
        {t`Set by environment variable`}
      </Text>
    )
  }

  const handleTestSmtp = async () => {
    setTestingSmtp(true)
    try {
      const values = form.getFieldsValue()
      await settingsApi.testSmtp({
        smtp_host: values.smtp_host,
        smtp_port: values.smtp_port,
        smtp_username: values.smtp_username,
        smtp_password: values.smtp_password,
        smtp_use_tls: values.smtp_use_tls,
        smtp_ehlo_hostname: values.smtp_ehlo_hostname
      })
      message.success(t`SMTP connection test successful`)
    } catch (err) {
      message.error(err instanceof Error ? err.message : t`SMTP connection test failed`)
    } finally {
      setTestingSmtp(false)
    }
  }

  // The retention defaults have their own route. A refusal is shown by their section.
  const saveRetention = async () => {
    if (!retentionEdit.dirty) return true
    try {
      await retentionRef.current?.save()
      return true
    } catch {
      return false
    }
  }

  const discard = () => {
    form.resetFields()
    if (stored) form.setFieldsValue(stored)
    setBrandingEdited(false)
    retentionRef.current?.discard()
  }

  const close = () => {
    if (!dirty || saving) {
      setOpen(false)
      return
    }
    modal.confirm({
      title: t`Discard your changes?`,
      content: t`Your changes to the system settings will be lost.`,
      okText: t`Discard`,
      cancelText: t`Keep editing`,
      okButtonProps: { danger: true },
      onOk: () => {
        discard()
        setOpen(false)
      }
    })
  }

  const handleSave = async () => {
    // Only the retention defaults changed: they apply without a restart.
    if (!settingsDirty) {
      setSaving(true)
      await saveRetention()
      setSaving(false)
      return
    }
    form
      .validateFields()
      .then((validated) => {
        // An unreadable stored brand is left as it is unless the administrator acted on the
        // branding fields: the server keeps the row only when the body carries no branding key.
        const values = { ...validated }
        const brandingKeys = [
          'branding_name',
          'branding_logo_url',
          'branding_icon_url',
          'branding_hide_help_menu',
          'branding_background_url'
        ] as const
        if (brandingError && !brandingEdited && !form.isFieldsTouched([...brandingKeys])) {
          for (const key of brandingKeys) delete values[key]
        }
        const newApiEndpoint = values.api_endpoint || ''
        const apiEndpointChanged =
          newApiEndpoint !== originalApiEndpoint && newApiEndpoint !== ''

        const modalContent: string[] = []
        modalContent.push(t`Saving settings will restart the server. You will need to sign in again.`)

        if (apiEndpointChanged) {
          modalContent.push(
            t`The API endpoint has changed. After restart, the console will be available at:` +
              ` ${newApiEndpoint}/console/`
          )
        }

        modal.confirm({
          title: t`Restart Server?`,
          content: (
            <div>
              {modalContent.map((line, i) => (
                <p key={i}>{line}</p>
              ))}
            </div>
          ),
          okText: t`Save & Restart`,
          cancelText: t`Cancel`,
          onOk: async () => {
            setSaving(true)
            // First: the restart ends this session.
            if (!(await saveRetention())) {
              setSaving(false)
              return
            }
            try {
              const saved = await settingsApi.update(values)

              const hideMsg = message.loading({
                content: t`Server is restarting...`,
                duration: 0,
                key: 'server-restart'
              })

              const endpointToCheck = apiEndpointChanged
                ? newApiEndpoint
                : originalApiEndpoint || window.location.origin

              try {
                await waitForRestart({
                  endpoint: endpointToCheck,
                  bootId: saved?.boot_id,
                  brandingRevision: saved?.branding_revision
                })
                message.success({
                  content: t`Server restarted successfully!`,
                  key: 'server-restart',
                  duration: 3
                })

                if (apiEndpointChanged) {
                  window.location.href = `${newApiEndpoint}/console/signin`
                } else {
                  window.location.href = '/console/signin'
                }
              } catch {
                hideMsg()
                message.error({
                  content: t`Server restart timeout. Please refresh the page manually.`,
                  key: 'server-restart',
                  duration: 0
                })
                // The settings are saved: refreshing the page loses nothing.
                setStored((current) => current && { ...current, ...values })
                setBrandingEdited(false)
                setSaving(false)
              }
            } catch (err) {
              // A licence refusal means the console's view of the licence is out of date (a key
              // that lapsed after the page loaded): read it again, so the branding section shows
              // its licence notice and locks what cannot be saved.
              const refusal = licenseRefusal(err)
              if (refusal) {
                void refreshLicense()
                message.error(refusal.message)
              } else {
                message.error(twoFactorErrorMessage(err, t`Failed to save settings`))
              }
              setSaving(false)
            }
          }
        })
      })
      // The field in error may be far from the Save button: say so, and go to it.
      .catch((err: { errorFields?: { name: (string | number)[] }[] }) => {
        const field = err.errorFields?.[0]
        if (!field) return
        message.error(t`Nothing was saved. Check the field marked in red.`)
        form.scrollToField(field.name, { block: 'center' })
      })
  }

  return (
    <>
      <Tooltip title={t`System Settings`}>
        <Button
          type="primary"
          ghost
          icon={<SettingOutlined />}
          onClick={() => setOpen(true)}
          style={{ padding: '4px', lineHeight: 1 }}
        />
      </Tooltip>

      <Drawer
        title={t`System Settings`}
        placement="right"
        size={900}
        onClose={close}
        open={open}
      >
        {sessionRefused ? (
          <RootSessionRefused title={t`Sign in again to change system settings`} />
        ) : loading ? (
          <div style={{ textAlign: 'center', padding: '60px 0' }}>
            <Spin size="large" />
          </div>
        ) : (
          <Form form={form} layout="vertical" disabled={saving}>
            {/* General */}
            <Title level={5}>{t`General`}</Title>
            <Row gutter={16}>
              <Col span={12}>
                <Form.Item
                  label={t`Root Email`}
                  name="root_email"
                  // Store value stays a comma-joined string; the tags Select edits
                  // it as a list. Decode string -> string[] for the control and
                  // encode string[] -> string back into the form store.
                  getValueProps={(value) => ({ value: parseRootEmails(value) })}
                  normalize={(value) =>
                    Array.isArray(value) ? value.join(',') : value ?? ''
                  }
                  rules={[{ validator: validateRootEmails }]}
                  extra={renderEnvHint('root_email')}
                >
                  <Select
                    mode="tags"
                    open={false}
                    tokenSeparators={[',', ';', ' ']}
                    disabled={isOverridden('root_email')}
                    placeholder="admin@example.com"
                  />
                </Form.Item>
              </Col>
              <Col span={12}>
                <Form.Item
                  label={t`API Endpoint`}
                  name="api_endpoint"
                  rules={[{ required: true, message: t`Required` }]}
                  extra={renderEnvHint('api_endpoint')}
                >
                  <Input
                    disabled={isOverridden('api_endpoint')}
                    placeholder="https://your-domain.com"
                  />
                </Form.Item>
              </Col>
            </Row>

            <Divider />

            <BrandingSettings
              form={form}
              stored={storedBranding}
              brandingError={brandingError}
              onBrandingEdited={() => setBrandingEdited(true)}
            />

            <Divider />

            <SystemSecuritySettings twoFactor={twoFactorSettings} />

            <Divider />

            {/* SMTP Configuration */}
            <div
              style={{
                display: 'flex',
                justifyContent: 'space-between',
                alignItems: 'center',
                marginBottom: 16
              }}
            >
              <Title level={5} style={{ margin: 0 }}>
                {t`System SMTP`}
              </Title>
              <Button
                icon={<ThunderboltOutlined />}
                onClick={handleTestSmtp}
                loading={testingSmtp}
                size="small"
              >
                {t`Test Connection`}
              </Button>
            </div>
            <Row gutter={16}>
              <Col span={12}>
                <Form.Item
                  label={t`SMTP Host`}
                  name="smtp_host"
                  rules={[{ required: true, message: t`Required` }]}
                  extra={renderEnvHint('smtp_host')}
                >
                  <Input
                    disabled={isOverridden('smtp_host')}
                    placeholder="smtp.example.com"
                  />
                </Form.Item>
              </Col>
              <Col span={6}>
                <Form.Item
                  label={t`SMTP Port`}
                  name="smtp_port"
                  rules={[
                    { required: true, message: t`Required` },
                    {
                      type: 'number',
                      min: 1,
                      max: 65535,
                      message: t`Port must be 1-65535`
                    }
                  ]}
                  extra={renderEnvHint('smtp_port')}
                  tooltip={t`Common ports: 587 (TLS), 465 (SSL), 25 (unencrypted)`}
                >
                  <InputNumber
                    disabled={isOverridden('smtp_port')}
                    style={{ width: '100%' }}
                    placeholder="587"
                  />
                </Form.Item>
              </Col>
              <Col span={6}>
                <Form.Item
                  label={
                    <Space>
                      {t`Use TLS`}
                      <Tooltip title={t`Enable TLS encryption for SMTP connection`}>
                        <InfoCircleOutlined style={{ color: '#999' }} />
                      </Tooltip>
                    </Space>
                  }
                  name="smtp_use_tls"
                  valuePropName="checked"
                  extra={renderEnvHint('smtp_use_tls')}
                >
                  <Switch disabled={isOverridden('smtp_use_tls')} />
                </Form.Item>
              </Col>
            </Row>
            <Row gutter={16}>
              <Col span={12}>
                <Form.Item
                  label={t`SMTP Username`}
                  name="smtp_username"
                  extra={renderEnvHint('smtp_username')}
                >
                  <Input
                    disabled={isOverridden('smtp_username')}
                    placeholder={t`Optional`}
                    allowClear
                  />
                </Form.Item>
              </Col>
              <Col span={12}>
                <Form.Item
                  label={t`SMTP Password`}
                  name="smtp_password"
                  extra={renderEnvHint('smtp_password')}
                >
                  <Input.Password
                    disabled={isOverridden('smtp_password')}
                    placeholder={t`Optional`}
                    allowClear
                  />
                </Form.Item>
              </Col>
            </Row>
            <Row gutter={16}>
              <Col span={12}>
                <Form.Item
                  label={t`From Email`}
                  name="smtp_from_email"
                  rules={[
                    { required: true, message: t`Required` },
                    { type: 'email', message: t`Invalid email` }
                  ]}
                  extra={renderEnvHint('smtp_from_email')}
                >
                  <Input
                    disabled={isOverridden('smtp_from_email')}
                    placeholder="noreply@example.com"
                  />
                </Form.Item>
              </Col>
              <Col span={12}>
                <Form.Item
                  label={t`From Name`}
                  name="smtp_from_name"
                  extra={renderEnvHint('smtp_from_name')}
                >
                  <Input
                    disabled={isOverridden('smtp_from_name')}
                    placeholder={brand}
                    allowClear
                  />
                </Form.Item>
              </Col>
            </Row>
            <Row gutter={16}>
              <Col span={12}>
                <Form.Item
                  label={
                    <Space>
                      {t`EHLO Hostname`}
                      <Tooltip
                        title={t`Custom hostname used in SMTP EHLO/HELO command. Leave empty to use default.`}
                      >
                        <InfoCircleOutlined style={{ color: '#999' }} />
                      </Tooltip>
                    </Space>
                  }
                  name="smtp_ehlo_hostname"
                  extra={renderEnvHint('smtp_ehlo_hostname')}
                >
                  <Input
                    disabled={isOverridden('smtp_ehlo_hostname')}
                    placeholder={t`Optional`}
                    allowClear
                  />
                </Form.Item>
              </Col>
            </Row>

            <Divider />

            {/* SMTP Bridge */}
            <Title level={5}>{t`SMTP Bridge`}</Title>
            <Row gutter={16}>
              <Col span={6}>
                <Form.Item
                  label={t`Enabled`}
                  name="smtp_bridge_enabled"
                  valuePropName="checked"
                  extra={renderEnvHint('smtp_bridge_enabled')}
                >
                  <Switch disabled={isOverridden('smtp_bridge_enabled')} />
                </Form.Item>
              </Col>
              <Col span={12}>
                <Form.Item
                  label={t`Bridge Domain`}
                  name="smtp_bridge_domain"
                  rules={[{ required: requiredWithBridge, message: t`Required when bridge is enabled` }]}
                  extra={renderEnvHint('smtp_bridge_domain')}
                >
                  <Input
                    disabled={isOverridden('smtp_bridge_domain')}
                    placeholder="bridge.example.com"
                    allowClear
                  />
                </Form.Item>
              </Col>
              <Col span={6}>
                <Form.Item
                  label={t`Bridge Port`}
                  name="smtp_bridge_port"
                  rules={[
                    {
                      type: 'number',
                      min: 1,
                      max: 65535,
                      message: t`Port must be 1-65535`
                    }
                  ]}
                  extra={renderEnvHint('smtp_bridge_port')}
                >
                  <InputNumber
                    disabled={isOverridden('smtp_bridge_port')}
                    style={{ width: '100%' }}
                    placeholder="587"
                  />
                </Form.Item>
              </Col>
            </Row>
            <Row gutter={16}>
              <Col span={12}>
                <Form.Item
                  label={t`TLS Certificate (Base64)`}
                  name="smtp_bridge_tls_cert_base64"
                  rules={[{ required: requiredBridgeTLS, message: t`Required when bridge is enabled` }]}
                  extra={renderEnvHint('smtp_bridge_tls_cert_base64')}
                >
                  <Input.TextArea
                    disabled={isOverridden('smtp_bridge_tls_cert_base64')}
                    rows={3}
                    placeholder={t`Base64 encoded TLS certificate`}
                    allowClear
                  />
                </Form.Item>
              </Col>
              <Col span={12}>
                <Form.Item
                  label={t`TLS Key (Base64)`}
                  name="smtp_bridge_tls_key_base64"
                  rules={[{ required: requiredBridgeTLS, message: t`Required when bridge is enabled` }]}
                  extra={renderEnvHint('smtp_bridge_tls_key_base64')}
                >
                  <Input.TextArea
                    disabled={isOverridden('smtp_bridge_tls_key_base64')}
                    rows={3}
                    placeholder={t`Base64 encoded TLS private key`}
                    allowClear
                  />
                </Form.Item>
              </Col>
            </Row>

            <Divider />

            {/* SSO (OIDC) */}
            <Title level={5}>{t`SSO (OpenID Connect)`}</Title>
            <SsoLicenceNotice oidcEnabled={!!oidcEnabled} />
            <Row gutter={16}>
              <Col span={6}>
                <Form.Item
                  label={t`Enabled`}
                  name="oidc_enabled"
                  valuePropName="checked"
                  extra={renderEnvHint('oidc_enabled')}
                >
                  <Switch disabled={isOverridden('oidc_enabled')} />
                </Form.Item>
              </Col>
              <Col span={18}>
                <Form.Item
                  label={t`Issuer URL`}
                  name="oidc_issuer_url"
                  rules={[
                    { required: !!oidcEnabled, message: t`Required when SSO is enabled` },
                    { type: 'url', message: t`Must be a valid https URL` }
                  ]}
                  extra={renderEnvHint('oidc_issuer_url')}
                >
                  <Input
                    disabled={isOverridden('oidc_issuer_url')}
                    placeholder="https://accounts.google.com"
                    allowClear
                  />
                </Form.Item>
              </Col>
            </Row>
            <Row gutter={16}>
              <Col span={12}>
                <Form.Item
                  label={t`Client ID`}
                  name="oidc_client_id"
                  rules={[{ required: !!oidcEnabled, message: t`Required when SSO is enabled` }]}
                  extra={renderEnvHint('oidc_client_id')}
                >
                  <Input disabled={isOverridden('oidc_client_id')} allowClear />
                </Form.Item>
              </Col>
              <Col span={12}>
                <Form.Item
                  label={t`Client Secret`}
                  name="oidc_client_secret"
                  rules={[{ required: !!oidcEnabled, message: t`Required when SSO is enabled` }]}
                  extra={renderEnvHint('oidc_client_secret')}
                >
                  <Input.Password
                    disabled={isOverridden('oidc_client_secret')}
                    autoComplete="new-password"
                  />
                </Form.Item>
              </Col>
            </Row>
            <Row gutter={16}>
              <Col span={24}>
                <Form.Item
                  label={t`Redirect URI`}
                  name="oidc_redirect_uri"
                  rules={[{ type: 'url', message: t`Must be a valid https URL` }]}
                  extra={
                    renderEnvHint('oidc_redirect_uri') || (
                      <Text type="secondary" style={{ fontSize: 11 }}>
                        {t`Leave empty to derive it from the API endpoint. Set it when the callback is reached through a proxy or a vanity domain.`}
                      </Text>
                    )
                  }
                >
                  <Input
                    disabled={isOverridden('oidc_redirect_uri')}
                    placeholder="https://your-domain.com/api/user.oidc.callback"
                    allowClear
                  />
                </Form.Item>
              </Col>
            </Row>
            <Row gutter={16}>
              <Col span={12}>
                <Form.Item
                  label={t`Button Label`}
                  name="oidc_button_label"
                  extra={renderEnvHint('oidc_button_label')}
                >
                  <Input
                    disabled={isOverridden('oidc_button_label')}
                    placeholder={t`Sign in with SSO`}
                    allowClear
                  />
                </Form.Item>
              </Col>
              <Col span={12}>
                <Form.Item
                  label={t`Scopes`}
                  name="oidc_scopes"
                  extra={renderEnvHint('oidc_scopes')}
                >
                  <Input
                    disabled={isOverridden('oidc_scopes')}
                    placeholder="openid email profile"
                    allowClear
                  />
                </Form.Item>
              </Col>
            </Row>
            <Row gutter={16}>
              <Col span={6}>
                <Form.Item
                  label={t`Auto-create users`}
                  name="oidc_auto_create_users"
                  valuePropName="checked"
                  extra={renderEnvHint('oidc_auto_create_users')}
                >
                  <Switch disabled={isOverridden('oidc_auto_create_users')} />
                </Form.Item>
              </Col>
              <Col span={18}>
                <Form.Item
                  label={t`Allowed email domains`}
                  name="oidc_allowed_domains"
                  rules={[
                    {
                      required: !!oidcAutoCreate,
                      message: t`Required when auto-create is enabled`
                    }
                  ]}
                  extra={
                    renderEnvHint('oidc_allowed_domains') || (
                      <Text type="secondary" style={{ fontSize: 11 }}>
                        {t`Comma-separated. Only these domains may auto-create accounts.`}
                      </Text>
                    )
                  }
                >
                  <Input
                    disabled={isOverridden('oidc_allowed_domains')}
                    placeholder="example.com, sub.example.com"
                    allowClear
                  />
                </Form.Item>
              </Col>
            </Row>

            <Divider />

            {/* Features */}
            <Title level={5}>{t`Features`}</Title>
            <Row gutter={16}>
              <Col span={12}>
                <Form.Item
                  label={t`Telemetry`}
                  name="telemetry_enabled"
                  valuePropName="checked"
                  extra={renderEnvHint('telemetry_enabled')}
                >
                  <Switch disabled={isOverridden('telemetry_enabled')} />
                </Form.Item>
              </Col>
              <Col span={12}>
                <Form.Item
                  label={t`Check for Updates`}
                  name="check_for_updates"
                  valuePropName="checked"
                  extra={renderEnvHint('check_for_updates')}
                >
                  <Switch disabled={isOverridden('check_for_updates')} />
                </Form.Item>
              </Col>
            </Row>

            <Divider />

            {/* Audit log */}
            <Title level={5}>{t`Audit log`}</Title>
            <Row gutter={16}>
              <Col span={12}>
                <Form.Item
                  label={t`Default retention (days)`}
                  name="audit_logs_retention_days"
                  tooltip={t`Applies to every workspace that has not set its own retention, and to deployment-level entries such as sign-ins. 0 keeps every entry forever.`}
                  rules={[
                    {
                      validator: (_, value: number | null | undefined) => {
                        if (value === null || value === undefined || value === 0) return Promise.resolve()
                        if (value < AUDIT_LOG_MIN_RETENTION_DAYS || value > AUDIT_LOG_MAX_RETENTION_DAYS) {
                          return Promise.reject(
                            new Error(
                              t`Use 0 to keep forever, or a value between ${AUDIT_LOG_MIN_RETENTION_DAYS} and ${AUDIT_LOG_MAX_RETENTION_DAYS}`
                            )
                          )
                        }
                        return Promise.resolve()
                      }
                    }
                  ]}
                >
                  <InputNumber
                    min={0}
                    max={AUDIT_LOG_MAX_RETENTION_DAYS}
                    style={{ width: '100%' }}
                    placeholder={String(AUDIT_LOG_DEFAULT_RETENTION_DAYS)}
                  />
                </Form.Item>
              </Col>
            </Row>

            {/* Data retention defaults: stored on their own route, without a restart */}
            <Divider />
            <RetentionDefaultsSection handleRef={retentionRef} onStateChange={setRetentionEdit} saving={saving} />
          </Form>
        )}
        {/* Last child of the drawer on purpose, see SettingsSaveBar for why. Outside the form,
            which disables every button it holds during the save. */}
        <SettingsSaveBar
          dirty={dirty}
          saving={saving}
          saveDisabled={retentionEdit.tooShort}
          saveDisabledReason={t`A period is shorter than its category allows`}
          onSave={() => void handleSave()}
          onDiscard={discard}
          leaveWarning={t`Your changes to the system settings will be lost.`}
        />
      </Drawer>
    </>
  )
}
