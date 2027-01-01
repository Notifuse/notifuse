import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { App, Modal } from 'antd'
import { SystemSettingsDrawer } from './SystemSettingsDrawer'
import { settingsApi } from '../../services/api/settings'
import { waitForRestart } from './waitForRestart'
import { dataRetentionApi, type RetentionDefaultsView } from '../../services/api/dataRetention'
import type { SystemSettingsData, SystemSettingsResponse } from '../../types/settings'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

// antd's TextArea always mounts a ResizeObserver; jsdom doesn't provide one.
class ResizeObserverStub {
  observe() {}
  unobserve() {}
  disconnect() {}
}
vi.stubGlobal('ResizeObserver', ResizeObserverStub)

// Lingui macro falls back to the source string when no catalog is loaded.
vi.mock('../../services/api/dataRetention', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../services/api/dataRetention')>()
  return {
    ...actual,
    dataRetentionApi: { ...actual.dataRetentionApi, getDefaults: vi.fn().mockResolvedValue({ defaults: {}, stored: null, categories: [] }), setDefaults: vi.fn() }
  }
})

// The save bar guards navigation away from unsaved edits; the suite renders the drawer outside
// a router, so the blocker is stubbed.
vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useBlocker: () => ({ status: 'idle', proceed: undefined, reset: undefined })
}))

// A restart that never ends, unless a test says otherwise.
vi.mock('./waitForRestart', () => ({ waitForRestart: vi.fn(() => new Promise(() => {})) }))

i18n.loadAndActivate({ locale: 'en', messages: {} })

vi.mock('../../services/api/settings', () => ({
  settingsApi: { get: vi.fn(), update: vi.fn(), testSmtp: vi.fn() }
}))

// A complete settings payload; individual tests override the OIDC bits.
function makeSettings(oidc: Partial<SystemSettingsData> = {}): SystemSettingsData {
  return {
    root_email: 'root@example.com',
    api_endpoint: 'https://app.example.com',
    smtp_host: 'smtp.example.com',
    smtp_port: 587,
    smtp_username: 'u',
    smtp_password: '••••••••',
    smtp_from_email: 'from@example.com',
    smtp_from_name: 'Notifuse',
    smtp_use_tls: true,
    smtp_ehlo_hostname: '',
    telemetry_enabled: false,
    check_for_updates: false,
    smtp_bridge_enabled: false,
    smtp_bridge_domain: '',
    smtp_bridge_port: 0,
    smtp_bridge_tls_cert_base64: '',
    smtp_bridge_tls_key_base64: '',
    oidc_enabled: true,
    oidc_issuer_url: 'https://idp.example.com',
    oidc_client_id: 'client-abc',
    oidc_client_secret: '••••••••',
    oidc_redirect_uri: 'https://app.example.com/api/user.oidc.callback',
    oidc_scopes: 'openid email profile',
    oidc_button_label: 'Sign in with SSO',
    oidc_auto_create_users: false,
    oidc_allowed_domains: '',
    ...oidc
  }
}

function mockGet(env_overrides: Record<string, boolean> = {}, oidc: Partial<SystemSettingsData> = {}) {
  const resp: SystemSettingsResponse = { settings: makeSettings(oidc), env_overrides }
  vi.mocked(settingsApi.get).mockResolvedValue(resp)
}

const renderDrawer = () =>
  render(
    <I18nProvider i18n={i18n}>
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <App>
          <SystemSettingsDrawer />
        </App>
      </QueryClientProvider>
    </I18nProvider>
  )

// Opens the drawer. The trigger is icon-only, so it is addressed by position —
// scoped to the render container, because the drawer and any confirmation dialog
// portal onto document.body where a stray one would come first.
async function openDrawer(view: ReturnType<typeof renderDrawer>) {
  fireEvent.click(within(view.container).getAllByRole('button')[0])
  await waitFor(() => expect(settingsApi.get).toHaveBeenCalled())
}

describe('SystemSettingsDrawer — SSO section', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    window.ROOT_EMAIL = 'root@example.com'
  })

  it('renders the SSO fields populated from the loaded settings', async () => {
    mockGet()
    await openDrawer(renderDrawer())

    expect(await screen.findByText('SSO (OpenID Connect)')).toBeInTheDocument()
    // antd links Form.Item name -> input id -> label htmlFor, so getByLabelText works.
    expect(screen.getByLabelText('Issuer URL')).toHaveValue('https://idp.example.com')
    expect(screen.getByLabelText('Client ID')).toHaveValue('client-abc')
    expect(screen.getByLabelText('Allowed email domains')).toBeInTheDocument()
  })

  it('disables OIDC fields and shows an env hint when they are env-overridden', async () => {
    mockGet({ oidc_issuer_url: true, oidc_client_secret: true })
    await openDrawer(renderDrawer())

    await screen.findByText('SSO (OpenID Connect)')
    // The env-overridden issuer field must be read-only in the UI.
    expect(screen.getByLabelText('Issuer URL')).toBeDisabled()
    // A non-overridden field stays editable (proves the disable is per-field, not blanket).
    expect(screen.getByLabelText('Client ID')).not.toBeDisabled()
    // The "set by env var" hint is surfaced (one per overridden field).
    expect(screen.getAllByText('Set by environment variable').length).toBeGreaterThan(0)
  })

  it('locks the telemetry and update check switches when the environment sets them', async () => {
    mockGet({ check_for_updates: true })
    await openDrawer(renderDrawer())

    const updates = await screen.findByLabelText('Check for Updates')
    expect(updates).toBeDisabled()
    expect(screen.getByLabelText('Telemetry')).not.toBeDisabled()
  })

  it('leaves the telemetry and update check switches editable without environment variables', async () => {
    mockGet()
    await openDrawer(renderDrawer())

    expect(await screen.findByLabelText('Check for Updates')).not.toBeDisabled()
    expect(screen.getByLabelText('Telemetry')).not.toBeDisabled()
  })

  it('renders the client secret as a masked password input', async () => {
    mockGet()
    await openDrawer(renderDrawer())

    await screen.findByText('SSO (OpenID Connect)')
    const secret = screen.getByLabelText('Client Secret') as HTMLInputElement
    // antd Input.Password renders type=password (masked) and round-trips the mask value.
    expect(secret).toHaveAttribute('type', 'password')
    expect(secret).toHaveValue('••••••••')
  })

  it('carries a redirect URI typed in the SSO section into the saved payload', async () => {
    mockGet()
    // A resolved save runs on into a server-restart poll that outlives the test;
    // a pending promise stops the flow right where the payload is handed over.
    // Once, not for the file: the describe clears call history with vi.clearAllMocks(), which
    // leaves implementations in place, so a permanent stub here would hang the next test that
    // saves.
    vi.mocked(settingsApi.update).mockImplementationOnce(() => new Promise(() => {}))
    await openDrawer(renderDrawer())

    await screen.findByText('SSO (OpenID Connect)')
    fireEvent.change(screen.getByLabelText('Redirect URI'), {
      target: { value: 'https://sso.acme.com/oidc/callback' }
    })

    fireEvent.click(await screen.findByRole('button', { name: 'Save' }))
    // The save is gated behind a restart confirmation.
    fireEvent.click(await screen.findByRole('button', { name: /Save & Restart/ }))

    await waitFor(() =>
      expect(settingsApi.update).toHaveBeenCalledWith(
        expect.objectContaining({ oidc_redirect_uri: 'https://sso.acme.com/oidc/callback' })
      )
    )
  })

  it('marks allowed-domains required only when auto-create is on', async () => {
    mockGet({}, { oidc_auto_create_users: true, oidc_allowed_domains: 'corp.com' })
    await openDrawer(renderDrawer())

    await screen.findByText('SSO (OpenID Connect)')
    const domains = screen.getByLabelText(/Allowed email domains/)
    expect(domains).toHaveValue('corp.com')
    // The field carries the required marker (aria-required) when auto-create is enabled.
    expect(domains).toBeRequired()
  })
})

describe('SystemSettingsDrawer, saving with a field in error', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    window.ROOT_EMAIL = 'root@example.com'
  })

  const bridgeWithoutDomain = {
    smtp_bridge_enabled: true,
    smtp_bridge_port: 587,
    smtp_bridge_tls_cert_base64: '[configured]',
    smtp_bridge_tls_key_base64: '[configured]'
  }
  const editAndSave = async () => {
    await screen.findByLabelText('Bridge Domain')
    fireEvent.click(screen.getByRole('switch', { name: 'Telemetry' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Save' }))
  }

  const saveAndRestart = async () => {
    vi.mocked(settingsApi.update).mockImplementationOnce(() => new Promise(() => {}))
    await editAndSave()
    fireEvent.click(await screen.findByRole('button', { name: /Save & Restart/ }))
    await waitFor(() => expect(settingsApi.update).toHaveBeenCalledWith(expect.objectContaining({ telemetry_enabled: true })))
  }

  it('saves when the environment enables the bridge without a domain', async () => {
    mockGet({ smtp_bridge_enabled: true }, bridgeWithoutDomain)
    await openDrawer(renderDrawer())
    await saveAndRestart()
  })

  it('saves when the environment enables the bridge without TLS', async () => {
    mockGet({ smtp_bridge_enabled: true }, { smtp_bridge_enabled: true, smtp_bridge_port: 587 })
    await openDrawer(renderDrawer())
    await saveAndRestart()
  })

  it.each(['TLS Certificate (Base64)', 'TLS Key (Base64)'])(
    'keeps the %s of a bridge enabled by the environment',
    async (label) => {
      mockGet({ smtp_bridge_enabled: true }, bridgeWithoutDomain)
      await openDrawer(renderDrawer())
      fireEvent.change(await screen.findByLabelText(label), { target: { value: '' } })
      fireEvent.click(await screen.findByRole('button', { name: 'Save' }))
      expect(await screen.findByText('Nothing was saved. Check the field marked in red.')).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: /Save & Restart/ })).not.toBeInTheDocument()
      expect(settingsApi.update).not.toHaveBeenCalled()
    }
  )

  it('says why nothing was saved when a field is in error', async () => {
    mockGet({}, bridgeWithoutDomain)
    await openDrawer(renderDrawer())
    await editAndSave()
    expect(await screen.findByText('Nothing was saved. Check the field marked in red.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Save & Restart/ })).not.toBeInTheDocument()
  })
})

describe('SystemSettingsDrawer, one save bar', { timeout: 20000 }, () => {
  const periods = {
    inactive_contacts: 0,
    message_history: 1095,
    contact_timeline: 0,
    custom_events: 0,
    automation_history: 0,
    web_analytics: 0,
    inbound_webhook_events: 0,
    webhook_deliveries: 7,
    failed_emails: 7
  }

  beforeEach(() => {
    vi.clearAllMocks()
    window.ROOT_EMAIL = 'root@example.com'
    vi.mocked(dataRetentionApi.getDefaults).mockResolvedValue({ defaults: periods, categories: [] } as unknown as RetentionDefaultsView)
    vi.mocked(dataRetentionApi.setDefaults).mockResolvedValue({ stored: {} } as Awaited<ReturnType<typeof dataRetentionApi.setDefaults>>)
  })

  afterEach(() => Modal.destroyAll())

  const saveButtons = () => screen.queryAllByRole('button', { name: /^Save/ })
  const telemetry = () => screen.findByRole('switch', { name: 'Telemetry' })
  const messageHistory = () => screen.findByRole('switch', { name: /Message history/ })

  it('shows no Save button until something changes, then a single one', async () => {
    mockGet()
    await openDrawer(renderDrawer())
    await messageHistory()
    expect(saveButtons()).toHaveLength(0)

    fireEvent.click(await telemetry())
    fireEvent.click(await messageHistory())
    expect(await screen.findByText('Unsaved changes')).toBeInTheDocument()
    expect(saveButtons()).toHaveLength(1)
  })

  it('goes away when the edit is undone by hand', async () => {
    mockGet()
    await openDrawer(renderDrawer())
    fireEvent.click(await telemetry())
    expect(await screen.findByText('Unsaved changes')).toBeInTheDocument()
    fireEvent.click(await telemetry())
    await waitFor(() => expect(screen.queryByText('Unsaved changes')).toBeNull())
  })

  it('discards the edits of both parts', async () => {
    mockGet()
    await openDrawer(renderDrawer())
    fireEvent.click(await telemetry())
    fireEvent.click(await messageHistory())
    fireEvent.click(await screen.findByRole('button', { name: 'Discard' }))
    await waitFor(() => expect(screen.queryByText('Unsaved changes')).toBeNull())
    expect(await telemetry()).not.toBeChecked()
    expect(await messageHistory()).toBeChecked()
  })

  it('saves the retention defaults alone without asking for a restart', async () => {
    mockGet()
    await openDrawer(renderDrawer())
    fireEvent.click(await messageHistory())
    fireEvent.click(await screen.findByRole('button', { name: 'Save' }))
    await waitFor(() => expect(dataRetentionApi.setDefaults).toHaveBeenCalledWith({ ...periods, message_history: 0 }))
    expect(screen.queryByRole('button', { name: /Save & Restart/ })).toBeNull()
    expect(settingsApi.update).not.toHaveBeenCalled()
  })

  it('stores the retention defaults before the settings that restart the server', async () => {
    mockGet()
    vi.mocked(settingsApi.update).mockImplementationOnce(() => new Promise(() => {}))
    await openDrawer(renderDrawer())
    fireEvent.click(await telemetry())
    fireEvent.click(await messageHistory())
    fireEvent.click(await screen.findByRole('button', { name: 'Save' }))
    expect(dataRetentionApi.setDefaults).not.toHaveBeenCalled()
    fireEvent.click(await screen.findByRole('button', { name: /Save & Restart/ }))
    await waitFor(() => expect(settingsApi.update).toHaveBeenCalledWith(expect.objectContaining({ telemetry_enabled: true })))
    expect(vi.mocked(dataRetentionApi.setDefaults).mock.invocationCallOrder[0]).toBeLessThan(
      vi.mocked(settingsApi.update).mock.invocationCallOrder[0]
    )
  })

  it('has nothing left to save when the server takes too long to restart', async () => {
    mockGet()
    vi.mocked(settingsApi.update).mockResolvedValueOnce({} as Awaited<ReturnType<typeof settingsApi.update>>)
    vi.mocked(waitForRestart).mockRejectedValueOnce(new Error('timeout'))
    await openDrawer(renderDrawer())
    fireEvent.click(await telemetry())
    fireEvent.click(await screen.findByRole('button', { name: 'Save' }))
    fireEvent.click(await screen.findByRole('button', { name: /Save & Restart/ }))
    expect(await screen.findByText(/Server restart timeout/)).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByText('Unsaved changes')).toBeNull())
    expect(await telemetry()).toBeChecked()
  })

  it('does not restart the server when the retention defaults are refused', async () => {
    mockGet()
    vi.mocked(dataRetentionApi.setDefaults).mockRejectedValueOnce(new Error('refused by the server'))
    await openDrawer(renderDrawer())
    fireEvent.click(await telemetry())
    fireEvent.click(await messageHistory())
    fireEvent.click(await screen.findByRole('button', { name: 'Save' }))
    fireEvent.click(await screen.findByRole('button', { name: /Save & Restart/ }))
    expect(await screen.findByText('refused by the server')).toBeInTheDocument()
    expect(settingsApi.update).not.toHaveBeenCalled()
    expect(screen.getByText('Unsaved changes')).toBeInTheDocument()
  })

  it('asks before closing with unsaved edits, and closes at once without any', async () => {
    mockGet()
    await openDrawer(renderDrawer())
    const closeDrawer = () => fireEvent.click(document.querySelector('.ant-drawer-close') as HTMLElement)
    fireEvent.click(await telemetry())
    await screen.findByText('Unsaved changes')
    closeDrawer()
    fireEvent.click(await screen.findByRole('button', { name: 'Keep editing' }))
    expect(screen.getByText('Unsaved changes')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Discard' }))
    await waitFor(() => expect(screen.queryByText('Unsaved changes')).toBeNull())
    vi.mocked(settingsApi.get).mockClear()
    closeDrawer()
    await waitFor(() => expect(document.querySelector('.ant-drawer-open')).toBeNull())
  })
})
