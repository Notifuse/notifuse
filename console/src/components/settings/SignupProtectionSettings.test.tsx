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

// Settings › Security › Captcha seen from the API client: the client is the only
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
  configured_credentials: ['turnstile.secret_key'],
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

const renderPage = (integrations: Integration[] = [], settings: Record<string, unknown> = {}) => {
  current = workspaceWith(integrations, settings)
  let rerender: (ui: React.ReactElement) => void = () => {}
  const tree = (workspace: Workspace) => (
    <I18nProvider i18n={i18n}>
      <ConfigProvider locale={enUS}>
        <App>
          <SignupProtectionSettings workspace={workspace} onSave={onSave} />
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
const captcha = () => within(block('selection')).getByRole('switch', { name: 'Captcha' })
const drawerTitle = () => document.querySelector('[data-drawer-title]')?.textContent
const type = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } })
const save = () =>
  fireEvent.click(within(document.querySelector('[data-drawer-bar]') as HTMLElement).getByRole('button', { name: 'Save' }))

describe('Captcha: the page', () => {
  it('is called Captcha, and says most visitors have nothing to do', () => {
    renderPage()
    expect(screen.getByRole('heading', { name: 'Captcha' })).toBeInTheDocument()
    expect(
      screen.getByText(
        'Cloudflare Turnstile checks that a person, not a bot, signs up to your public lists. Most visitors have nothing to do.'
      )
    ).toBeInTheDocument()
  })

  it('shows the widget, then the protection, then the forms on other sites', () => {
    renderPage([blogWidget])
    const blocks = [...document.querySelectorAll('[data-signup-protection-block]')].map((element) =>
      element.getAttribute('data-signup-protection-block')
    )
    expect(blocks).toEqual(['integrations', 'selection', 'other-sites'])
  })

  it('tells how the blog is protected under the switch, and how other forms are under their tag', () => {
    renderPage([blogWidget])
    expect(block('selection')).toHaveTextContent('Your blog is protected automatically')
    expect(block('other-sites')).toHaveTextContent('getToken()')
    expect(block('other-sites')).not.toHaveTextContent('Your blog is protected automatically')
  })
})

describe('Captcha: without a widget', () => {
  it('offers Connect, greys the switch, and shows no tag', () => {
    renderPage([firecrawl])
    expect(within(block('integrations')).getByRole('button', { name: /Connect/ })).toBeInTheDocument()
    expect(captcha()).toBeDisabled()
    expect(captcha()).not.toBeChecked()
    expect(block('selection')).toHaveTextContent('Connect a Cloudflare Turnstile widget first')
    expect(block('other-sites')).toBeNull()
    expect(screen.queryByText('Firecrawl')).toBeNull()
  })

  it('connects a widget with its site key and secret key, then no longer offers Connect', async () => {
    renderPage()
    fireEvent.click(within(block('integrations')).getByRole('button', { name: /Connect/ }))
    await waitFor(() => expect(drawerTitle()).toBe('Add Cloudflare Turnstile integration'))
    save()
    expect(await screen.findByText('Please enter the site key')).toBeInTheDocument()
    expect(await screen.findByText('Please enter the secret key')).toBeInTheDocument()

    current = workspaceWith([{ ...blogWidget, id: 'int_new' } as Integration])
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
    await waitFor(() => expect(row('int_new')).not.toBeNull())
    expect(within(block('integrations')).queryByRole('button', { name: /Connect/ })).toBeNull()
    expect(captcha()).toBeEnabled()
  })
})

describe('Captcha: one widget', () => {
  it('shows the widget without Connect, and turns the captcha on with it, then off', async () => {
    const { onSave } = renderPage([blogWidget])
    expect(within(block('integrations')).queryByRole('button', { name: /Connect/ })).toBeNull()
    expect(captcha()).not.toBeChecked()

    fireEvent.click(captcha())
    await waitFor(() => expect(posted('/api/workspaces.setBotProtection')).toHaveLength(1))
    expect(posted('/api/workspaces.setBotProtection')[0]).toEqual({ workspace_id: 'ws1', integration_id: 'int_t1' })
    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(1))
    expect(onSave.mock.calls[0][0].settings.bot_protection_integration_id).toBe('int_t1')
    expect(await screen.findByText('Captcha turned on')).toBeInTheDocument()
    expect(captcha()).toBeChecked()
    expect(within(row('int_t1')).getByText('In use')).toBeInTheDocument()

    fireEvent.click(captcha())
    await waitFor(() => expect(posted('/api/workspaces.setBotProtection')).toHaveLength(2))
    expect(posted('/api/workspaces.setBotProtection')[1]).toEqual({ workspace_id: 'ws1', integration_id: '' })
    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(2))
    expect(onSave.mock.calls[1][0].settings.bot_protection_integration_id).toBeUndefined()
    expect(await screen.findByText('Captcha turned off')).toBeInTheDocument()
    expect(captcha()).not.toBeChecked()
  })

  it("shows the server's reason when the captcha cannot be turned on, and leaves the switch off", async () => {
    const { onSave } = renderPage([blogWidget])
    vi.mocked(api.post).mockRejectedValueOnce(new ApiError('validation error: Cloudflare rejected the secret key', 400))

    fireEvent.click(captcha())
    expect(await screen.findByText('validation error: Cloudflare rejected the secret key')).toBeInTheDocument()
    expect(captcha()).not.toBeChecked()
    expect(onSave).not.toHaveBeenCalled()
  })

  it('shows the switch loading, and holds the other actions, while the change is saved', async () => {
    let answer: (value: unknown) => void = () => {}
    vi.mocked(api.post).mockImplementationOnce((() => new Promise((resolve) => (answer = resolve as (value: unknown) => void))) as typeof api.post)
    renderPage([blogWidget])

    fireEvent.click(captcha())
    await waitFor(() => expect(captcha().className).toContain('ant-switch-loading'))
    expect(captcha()).not.toBeChecked()
    expect(within(row('int_t1')).getByRole('button', { name: 'Edit' })).toBeDisabled()
    expect(within(row('int_t1')).getByRole('button', { name: 'Remove' })).toBeDisabled()

    answer({ bot_protection_integration_id: 'int_t1' })
    await waitFor(() => expect(captcha()).toBeChecked())
    expect(captcha().className).not.toContain('ant-switch-loading')
  })

  it('does not let the widget in use be removed, and says why', async () => {
    renderPage([blogWidget], { bot_protection_integration_id: 'int_t1' })
    const remove = within(row('int_t1')).getByRole('button', { name: 'Remove' })
    expect(remove).toBeDisabled()
    fireEvent.mouseEnter(remove.parentElement as HTMLElement)
    expect(await screen.findByText('Turn the captcha off first')).toBeInTheDocument()
  })

  it('edits the widget without sending the secret key again', async () => {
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

  it('holds the switch while the widget is removed', async () => {
    let answer: (value: unknown) => void = () => {}
    renderPage([blogWidget])
    vi.mocked(api.post).mockImplementationOnce((() => new Promise((resolve) => (answer = resolve as (value: unknown) => void))) as typeof api.post)
    fireEvent.click(within(row('int_t1')).getByRole('button', { name: 'Remove' }))
    const confirm = await screen.findByRole('dialog', { name: 'Delete this integration?' })
    fireEvent.click(within(confirm).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(posted('/api/workspaces.deleteIntegration')).toHaveLength(1))
    expect(captcha()).toBeDisabled()
    current = workspaceWith([])
    answer({})
    await waitFor(() => expect(row('int_t1')).toBeNull())
  })
})

describe('Captcha: several widgets created through the API', () => {
  it('lists them all without Connect, names the widget in use, and asks to remove the others', () => {
    renderPage([blogWidget, shopWidget], { bot_protection_integration_id: 'int_t2' })
    expect(row('int_t1')).not.toBeNull()
    expect(row('int_t2')).not.toBeNull()
    expect(within(block('integrations')).queryByRole('button', { name: /Connect/ })).toBeNull()
    expect(within(row('int_t2')).getByText('In use')).toBeInTheDocument()
    expect(within(row('int_t1')).queryByText('In use')).toBeNull()
    expect(block('integrations')).toHaveTextContent('The captcha uses Shop widget. Remove the other widgets.')
    expect(captcha()).toBeChecked()
  })

  it('lets a widget that is not in use be removed', () => {
    renderPage([blogWidget, shopWidget], { bot_protection_integration_id: 'int_t2' })
    expect(within(row('int_t1')).getByRole('button', { name: 'Remove' })).toBeEnabled()
    expect(within(row('int_t2')).getByRole('button', { name: 'Remove' })).toBeDisabled()
  })

  it('shows, once turned off, that turning it on again uses the first widget, and does so', async () => {
    renderPage([blogWidget, shopWidget], { bot_protection_integration_id: 'int_t2' })

    fireEvent.click(captcha())
    await waitFor(() => expect(captcha()).not.toBeChecked())
    expect(within(row('int_t1')).getByText('Will be used')).toBeInTheDocument()
    expect(within(row('int_t2')).queryByText('In use')).toBeNull()
    expect(block('integrations')).toHaveTextContent('The captcha will use Blog widget. Remove the other widgets.')
    expect([...block('other-sites').querySelectorAll('[data-protection-tag]')].map((tag) => tag.getAttribute('data-protection-tag'))).toEqual(['int_t1'])

    fireEvent.click(captcha())
    await waitFor(() => expect(posted('/api/workspaces.setBotProtection')).toHaveLength(2))
    expect(posted('/api/workspaces.setBotProtection')).toEqual([
      { workspace_id: 'ws1', integration_id: '' },
      { workspace_id: 'ws1', integration_id: 'int_t1' }
    ])
  })

  it("shows the server's reason when a removal is refused", async () => {
    renderPage([blogWidget, shopWidget])
    vi.mocked(api.post).mockRejectedValueOnce(
      new ApiError('cannot delete integration int_t2: its status is in use. Turn the captcha off first', 409)
    )
    fireEvent.click(within(row('int_t2')).getByRole('button', { name: 'Remove' }))
    const confirm = await screen.findByRole('dialog', { name: 'Delete this integration?' })
    fireEvent.click(within(confirm).getByRole('button', { name: 'Delete' }))
    expect(await screen.findByText(/Turn the captcha off first/)).toBeInTheDocument()
  })
})

describe('Captcha: the selected widget no longer exists', () => {
  it.each([
    ['with no other widget', [] as Integration[]],
    ['with another widget', [blogWidget]]
  ])('%s, warns, greys the switch, shows no tag, and turns the captcha off', async (_, integrations) => {
    renderPage(integrations, { bot_protection_integration_id: 'int_gone' })
    const warning = screen.getByRole('alert')
    expect(warning).toHaveTextContent('no longer exists')
    expect(captcha()).not.toBeChecked()
    expect(captcha()).toBeDisabled()
    expect(block('other-sites')).toBeNull()
    expect(Boolean(within(block('integrations')).queryByRole('button', { name: /Connect/ }))).toBe(integrations.length === 0)

    fireEvent.click(within(warning).getByRole('button', { name: 'Turn off' }))
    await waitFor(() => expect(posted('/api/workspaces.setBotProtection')).toHaveLength(1))
    expect(posted('/api/workspaces.setBotProtection')[0]).toEqual({ workspace_id: 'ws1', integration_id: '' })
    await waitFor(() => expect(screen.queryByText(/no longer exists/)).toBeNull())
    expect(captcha().hasAttribute('disabled')).toBe(integrations.length === 0)
  })
})

describe('Captcha: forms on other sites', () => {
  it('shows the tag of the widget in use, with the API and custom endpoints', () => {
    renderPage([blogWidget], { bot_protection_integration_id: 'int_t1', custom_endpoint_url: 'https://news.acme.com/' })
    expect(block('other-sites')).toHaveTextContent('Add this tag to every page with a sign-up form that posts to Notifuse:')
    expect(document.querySelector('[data-protection-tag]')?.textContent).toBe(
      '<script src="https://api.acme.com/notification-center/subscribe-protection.js" data-workspace-id="ws1" data-site-key="0x4AAA-blog" data-endpoint="https://api.acme.com https://news.acme.com" defer></script>'
    )
  })

  it('shows the tag of the widget before the captcha is on, so other sites can add it first', () => {
    renderPage([blogWidget])
    expect(block('other-sites')).toHaveTextContent(
      'Before turning the captcha on, add this tag to every page with a sign-up form that posts to Notifuse:'
    )
    const tags = [...block('other-sites').querySelectorAll('[data-protection-tag]')]
    expect(tags.map((tag) => tag.getAttribute('data-protection-tag'))).toEqual(['int_t1'])
    expect(tags[0].textContent).toContain('data-site-key="0x4AAA-blog"')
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
