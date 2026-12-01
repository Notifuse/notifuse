import type React from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App, ConfigProvider } from 'antd'
import enUS from 'antd/locale/en_US'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { SignupProtectionSettings, protectionTag } from './SignupProtectionSettings'
import type { Integration, Workspace } from '../../services/api/types'
import { api } from '../../services/api/client'
import { ApiError } from '../../services/api/errors'

// Settings › Security › Sign-up protection seen from the API client: the client is the only
// service mocked, so workspaceService and the forms run for real and the tests read the bodies.
vi.mock('../../services/api/client', () => ({
  api: { get: vi.fn(), post: vi.fn() }
}))

i18n.loadAndActivate({ locale: 'en', messages: {} })

const blogWidget = {
  id: 'int_t1',
  name: 'Blog widget',
  type: 'turnstile',
  turnstile_settings: { site_key: '0x4AAA-blog' },
  credential_hints: { 'turnstile.secret_key': 'k9Zx' },
  created_at: '2026-11-12T10:00:00Z',
  updated_at: '2026-11-12T10:00:00Z'
} as unknown as Integration

const shopWidget = {
  id: 'int_t2',
  name: 'Shop widget',
  type: 'turnstile',
  turnstile_settings: { site_key: '0x4AAA-shop' },
  created_at: '2026-11-12T10:00:00Z',
  updated_at: '2026-11-12T10:00:00Z'
} as unknown as Integration

const firecrawl = {
  id: 'int_fc',
  name: 'Firecrawl',
  type: 'firecrawl',
  firecrawl_settings: { base_url: 'https://crawl.acme.com' },
  created_at: '2026-08-01T10:00:00Z',
  updated_at: '2026-08-01T10:00:00Z'
} as unknown as Integration

const workspaceWith = (integrations: Integration[], settings: Record<string, unknown> = {}) =>
  ({ id: 'ws1', name: 'Acme', settings, integrations }) as unknown as Workspace

let current: Workspace
const apiEndpoint = window.API_ENDPOINT

beforeEach(() => {
  vi.clearAllMocks()
  window.API_ENDPOINT = 'https://api.acme.com'
  vi.mocked(api.get).mockImplementation((async (path: string) =>
    path.startsWith('/api/workspaces.get') ? { workspace: current } : {}) as typeof api.get)
  vi.mocked(api.post).mockImplementation((async (path: string, body: Record<string, unknown>) => {
    if (path === '/api/workspaces.createIntegration') return { integration_id: 'int_new' }
    if (path === '/api/workspaces.setBotProtection') return { bot_protection_integration_id: body.integration_id }
    return {}
  }) as typeof api.post)
})

afterEach(() => {
  window.API_ENDPOINT = apiEndpoint
})

const renderPage = (integrations: Integration[] = [], settings: Record<string, unknown> = {}, isOwner = true) => {
  current = workspaceWith(integrations, settings)
  let rerender: (ui: React.ReactElement) => void = () => {}
  const tree = (workspace: Workspace) => (
    <I18nProvider i18n={i18n}>
      <ConfigProvider locale={enUS}>
        <App>
          <SignupProtectionSettings workspace={workspace} onSave={onSave} isOwner={isOwner} />
        </App>
      </ConfigProvider>
    </I18nProvider>
  )
  // Mirrors WorkspaceSettingsPage: onSave swaps the workspace prop.
  const onSave = vi.fn(async (workspace: Workspace) => {
    current = workspace
    rerender(tree(workspace))
  })
  const utils = render(tree(current))
  rerender = utils.rerender
  return { ...utils, onSave }
}

/** The bodies posted to one endpoint, in order. */
const posted = (path: string) =>
  vi
    .mocked(api.post)
    .mock.calls.filter(([p]) => p === path)
    .map(([, body]) => body as Record<string, unknown>)

const block = (name: string) => document.querySelector(`[data-signup-protection-block="${name}"]`) as HTMLElement
const row = (id: string) => document.querySelector(`[data-turnstile-row="${id}"]`) as HTMLElement
const drawerTitle = () => document.querySelector('[data-drawer-title]')?.textContent
const type = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } })
const save = () =>
  fireEvent.click(within(document.querySelector('[data-drawer-bar]') as HTMLElement).getByRole('button', { name: 'Save' }))

describe('Sign-up protection: the choice', () => {
  it('offers Off and each Turnstile integration, and nothing else', () => {
    renderPage([blogWidget, firecrawl, shopWidget])
    const radios = within(block('selection')).getAllByRole('radio')
    expect(radios.map((radio) => radio.closest('label')?.textContent)).toEqual([
      'OffPublic sign-ups are not checked',
      'Blog widget0x4AAA-blog',
      'Shop widget0x4AAA-shop'
    ])
    expect(radios[0]).toBeChecked()
    expect(screen.queryByText('Firecrawl')).toBeNull()
  })

  it('turns the protection on with one integration, then off', async () => {
    const { onSave } = renderPage([blogWidget, shopWidget])

    fireEvent.click(within(block('selection')).getByRole('radio', { name: /Shop widget/ }))
    await waitFor(() => expect(posted('/api/workspaces.setBotProtection')).toHaveLength(1))
    expect(posted('/api/workspaces.setBotProtection')[0]).toEqual({ workspace_id: 'ws1', integration_id: 'int_t2' })
    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(1))
    expect(onSave.mock.calls[0][0].settings.bot_protection_integration_id).toBe('int_t2')
    expect(await screen.findByText('Sign-up protection turned on')).toBeInTheDocument()

    fireEvent.click(within(block('selection')).getByRole('radio', { name: /^Off/ }))
    await waitFor(() => expect(posted('/api/workspaces.setBotProtection')).toHaveLength(2))
    expect(posted('/api/workspaces.setBotProtection')[1]).toEqual({ workspace_id: 'ws1', integration_id: '' })
    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(2))
    expect(onSave.mock.calls[1][0].settings.bot_protection_integration_id).toBeUndefined()
  })

  it("shows the server's reason when the protection cannot be turned on", async () => {
    renderPage([blogWidget])
    vi.mocked(api.post).mockRejectedValueOnce(
      new ApiError('validation error: Cloudflare rejected the secret key', 400)
    )

    fireEvent.click(within(block('selection')).getByRole('radio', { name: /Blog widget/ }))
    expect(await screen.findByText('validation error: Cloudflare rejected the secret key')).toBeInTheDocument()
  })

  it('warns when the selected integration no longer exists, and turns the protection off', async () => {
    renderPage([blogWidget], { bot_protection_integration_id: 'int_gone' })
    const warning = screen.getByRole('alert')
    expect(warning).toHaveTextContent('no longer exists')
    expect(within(block('selection')).getAllByRole('radio').some((radio) => (radio as HTMLInputElement).checked)).toBe(false)

    fireEvent.click(within(warning).getByRole('button', { name: 'Turn off' }))
    await waitFor(() => expect(posted('/api/workspaces.setBotProtection')).toHaveLength(1))
    expect(posted('/api/workspaces.setBotProtection')[0]).toEqual({ workspace_id: 'ws1', integration_id: '' })
  })

  it('shows a member the choice without a way to change it', () => {
    renderPage([blogWidget], { bot_protection_integration_id: 'int_t1' }, false)
    for (const radio of within(block('selection')).getAllByRole('radio')) expect(radio).toBeDisabled()
    expect(within(block('integrations')).queryByRole('button', { name: /Connect/ })).toBeNull()
    expect(within(row('int_t1')).queryByRole('button', { name: 'Remove' })).toBeNull()
  })
})

describe('Sign-up protection: forms on other sites', () => {
  it('shows the tag of the selected widget, with the API and custom endpoints', () => {
    renderPage([blogWidget], { bot_protection_integration_id: 'int_t1', custom_endpoint_url: 'https://news.acme.com/' })
    expect(document.querySelector('[data-protection-tag]')?.textContent).toBe(
      '<script src="https://api.acme.com/notification-center/subscribe-protection.js" data-workspace-id="ws1" data-site-key="0x4AAA-blog" data-endpoint="https://api.acme.com https://news.acme.com" defer></script>'
    )
  })

  it('shows the tag of the only widget before the protection is on, so other sites can add it first', () => {
    renderPage([blogWidget])
    const tags = [...block('other-sites').querySelectorAll('[data-protection-tag]')]
    expect(tags.map((tag) => tag.getAttribute('data-protection-tag'))).toEqual(['int_t1'])
    expect(tags[0].textContent).toContain('data-site-key="0x4AAA-blog"')
    expect(within(block('other-sites')).queryByText('Blog widget')).toBeNull()
  })

  it('shows the tag of each widget, by name, while none is selected', () => {
    renderPage([blogWidget, shopWidget])
    const tags = [...block('other-sites').querySelectorAll('[data-protection-tag]')]
    expect(tags.map((tag) => tag.getAttribute('data-protection-tag'))).toEqual(['int_t1', 'int_t2'])
    expect(tags[1].textContent).toContain('data-site-key="0x4AAA-shop"')
    expect(within(block('other-sites')).getByText('Shop widget')).toBeInTheDocument()
  })

  it('shows only the tag of the selected widget once the protection is on', () => {
    renderPage([blogWidget, shopWidget], { bot_protection_integration_id: 'int_t2' })
    const tags = [...block('other-sites').querySelectorAll('[data-protection-tag]')]
    expect(tags.map((tag) => tag.getAttribute('data-protection-tag'))).toEqual(['int_t2'])
  })

  it('shows no tag without a widget', () => {
    renderPage([])
    expect(block('other-sites')).toBeNull()
  })

  it('escapes the attributes, so a pasted tag stays one tag', () => {
    const workspace = { ...workspaceWith([]), id: 'ws"1', settings: { custom_endpoint_url: 'https://news.acme.com/?a="&b' } }
    expect(protectionTag(workspace as Workspace, '0x4"><script>&', 'https://api.acme.com/"x')).toBe(
      '<script src="https://api.acme.com/&quot;x/notification-center/subscribe-protection.js" data-workspace-id="ws&quot;1" data-site-key="0x4&quot;&gt;&lt;script&gt;&amp;" data-endpoint="https://api.acme.com/&quot;x https://news.acme.com/?a=&quot;&amp;b" defer></script>'
    )
  })

  it('names the API endpoint alone without a custom endpoint', () => {
    expect(protectionTag(workspaceWith([]), '0x4AAA', 'https://api.acme.com/')).toBe(
      '<script src="https://api.acme.com/notification-center/subscribe-protection.js" data-workspace-id="ws1" data-site-key="0x4AAA" data-endpoint="https://api.acme.com" defer></script>'
    )
  })
})

describe('Sign-up protection: the Turnstile integrations', () => {
  it('connects a widget with its site key and secret key', async () => {
    renderPage()
    fireEvent.click(within(block('integrations')).getByRole('button', { name: /Connect/ }))
    await waitFor(() => expect(drawerTitle()).toBe('Add Cloudflare Turnstile integration'))
    save()
    expect(await screen.findByText('Please enter the site key')).toBeInTheDocument()
    expect(await screen.findByText('Please enter the secret key')).toBeInTheDocument()

    type('Site key', ' 0x4AAA-new ')
    type('Secret key', '0x4AAA-secret')
    save()
    await waitFor(() => expect(posted('/api/workspaces.createIntegration')).toHaveLength(1))
    expect(posted('/api/workspaces.createIntegration')[0]).toEqual({
      workspace_id: 'ws1',
      name: 'Cloudflare Turnstile',
      type: 'turnstile',
      turnstile_settings: { site_key: '0x4AAA-new', secret_key: '0x4AAA-secret' }
    })
  })

  it('edits a widget without sending the secret key again', async () => {
    renderPage([blogWidget])
    fireEvent.click(within(row('int_t1')).getByRole('button', { name: 'Edit' }))
    expect(await screen.findByLabelText('Secret key')).toHaveAttribute('placeholder', '••••••••k9Zx')
    expect(screen.getByLabelText('Secret key')).toHaveValue('')
    type('Site key', '0x4AAA-renewed')
    save()
    await waitFor(() => expect(posted('/api/workspaces.updateIntegration')).toHaveLength(1))
    const body = posted('/api/workspaces.updateIntegration')[0]
    expect(body).toEqual({
      workspace_id: 'ws1',
      integration_id: 'int_t1',
      name: 'Blog widget',
      turnstile_settings: { site_key: '0x4AAA-renewed' }
    })
    expect(body.turnstile_settings).not.toHaveProperty('secret_key', expect.anything())
  })

  it('does not let the widget in use be removed', () => {
    renderPage([blogWidget, shopWidget], { bot_protection_integration_id: 'int_t1' })
    expect(within(row('int_t1')).getByText('In use')).toBeInTheDocument()
    expect(within(row('int_t1')).getByRole('button', { name: 'Remove' })).toBeDisabled()
    expect(within(row('int_t2')).getByRole('button', { name: 'Remove' })).toBeEnabled()
  })

  it("shows the server's reason when a removal is refused", async () => {
    renderPage([blogWidget, shopWidget])
    vi.mocked(api.post).mockRejectedValueOnce(
      new ApiError('cannot delete integration int_t2: its status is in use. Disable sign-up protection first', 409)
    )
    fireEvent.click(within(row('int_t2')).getByRole('button', { name: 'Remove' }))
    const confirm = await screen.findByRole('dialog', { name: 'Delete this integration?' })
    fireEvent.click(within(confirm).getByRole('button', { name: 'Delete' }))
    expect(await screen.findByText(/Disable sign-up protection first/)).toBeInTheDocument()
  })
})
