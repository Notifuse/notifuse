import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { App, ConfigProvider } from 'antd'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { EmailTrackingSettings } from './EmailTrackingSettings'
import type { Workspace } from '../../services/api/types'
import { workspaceService } from '../../services/api/workspace'

// The save bar guards navigation away from unsaved edits; the suite renders the
// section outside a router, so the blocker is stubbed idle.
vi.mock('@tanstack/react-router', () => ({
  useBlocker: () => ({ status: 'idle', proceed: undefined, reset: undefined })
}))

vi.mock('../../services/api/workspace', () => ({
  workspaceService: {
    update: vi.fn().mockResolvedValue({ status: 'success' }),
    get: vi.fn().mockResolvedValue({ workspace: { id: 'ws1', settings: {} } })
  }
}))

// Empty messages: the Lingui macro falls back to the source text as the message.
i18n.loadAndActivate({ locale: 'en', messages: {} })

const makeWorkspace = (settingsOverrides: Record<string, unknown> = {}): Workspace =>
  ({
    id: 'ws1',
    name: 'My WS',
    settings: {
      website_url: 'https://example.com',
      timezone: 'UTC',
      custom_endpoint_url: 'https://links.acme.io',
      email_tracking_enabled: false,
      languages: ['en'],
      default_language: 'en',
      ...settingsOverrides
    }
  }) as unknown as Workspace

const renderComponent = (isOwner: boolean, workspace: Workspace = makeWorkspace()) => {
  const onWorkspaceUpdate = vi.fn()
  const tree = (current: Workspace) => (
    <I18nProvider i18n={i18n}>
      <ConfigProvider>
        <App>
          <EmailTrackingSettings
            id="email-tracking"
            workspace={current}
            onWorkspaceUpdate={onWorkspaceUpdate}
            isOwner={isOwner}
          />
        </App>
      </ConfigProvider>
    </I18nProvider>
  )
  const { rerender } = render(tree(workspace))
  return { onWorkspaceUpdate, rerender: (next: Workspace) => rerender(tree(next)) }
}

/** The settings object the save sent, as the API reads it. */
const sentSettings = (): Record<string, unknown> =>
  JSON.parse(JSON.stringify(vi.mocked(workspaceService.update).mock.calls[0][0].settings))

describe('EmailTrackingSettings', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('is the Email tracking section, with the custom domain in the tooltip of its title', async () => {
    renderComponent(true)

    const section = document.getElementById('email-tracking') as HTMLElement
    expect(section.tagName).toBe('SECTION')
    expect(screen.getByRole('heading', { name: /Email tracking/ })).toBeInTheDocument()
    expect(screen.queryByText(/custom domain set in General/)).toBeNull()

    fireEvent.mouseEnter(screen.getByRole('button', { name: 'About email tracking' }))
    expect(await screen.findByText('Tracked links use the custom domain set in General.')).toBeInTheDocument()
  })

  it('saves opens and clicks separately with the unknown-consent choice', async () => {
    const { onWorkspaceUpdate } = renderComponent(
      true,
      makeWorkspace({
        email_tracking_enabled: true,
        email_tracking: { opens_enabled: true, clicks_enabled: true, unknown_consent: 'track' }
      })
    )

    fireEvent.click(screen.getByLabelText('Opens'))
    fireEvent.click(screen.getByLabelText("Don't track"))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(workspaceService.update).toHaveBeenCalled())
    expect(sentSettings().email_tracking).toEqual({
      opens_enabled: false,
      clicks_enabled: true,
      unknown_consent: 'no_track'
    })
    expect(sentSettings().email_tracking_enabled).toBe(true)
    await waitFor(() => expect(onWorkspaceUpdate).toHaveBeenCalled())
  })

  // The body carries the whole settings object: a tracking save must not touch the rest.
  it('sends the other settings back as they are stored', async () => {
    renderComponent(true, makeWorkspace({ email_tracking_enabled: true }))

    fireEvent.click(screen.getByLabelText('Clicks'))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(workspaceService.update).toHaveBeenCalled())
    const sent = sentSettings()
    expect(sent.custom_endpoint_url).toBe('https://links.acme.io')
    expect(sent.website_url).toBe('https://example.com')
    expect(sent.languages).toEqual(['en'])
    expect(vi.mocked(workspaceService.update).mock.calls[0][0].name).toBe('My WS')
  })

  it('reads a workspace saved with the single switch as both on, unknown tracked', () => {
    renderComponent(true, makeWorkspace({ email_tracking_enabled: true }))

    expect(screen.getByLabelText('Opens')).toBeChecked()
    expect(screen.getByLabelText('Clicks')).toBeChecked()
    expect(screen.getByLabelText(/^Track$/i)).toBeChecked()
  })

  it('turns the single switch off when neither is tracked', async () => {
    renderComponent(true, makeWorkspace({ email_tracking_enabled: true }))

    fireEvent.click(screen.getByLabelText('Opens'))
    fireEvent.click(screen.getByLabelText('Clicks'))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(workspaceService.update).toHaveBeenCalled())
    expect(sentSettings().email_tracking_enabled).toBe(false)
  })

  it('holds the save bar back until a setting changes', () => {
    renderComponent(true)

    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    fireEvent.click(screen.getByLabelText('Opens'))
    expect(screen.getByRole('button', { name: 'Save' })).toBeInTheDocument()
  })

  it('restores the stored values on Discard', () => {
    renderComponent(true, makeWorkspace({ email_tracking_enabled: true }))

    fireEvent.click(screen.getByLabelText('Opens'))
    expect(screen.getByLabelText('Opens')).not.toBeChecked()
    fireEvent.click(screen.getByRole('button', { name: 'Discard' }))

    expect(screen.getByLabelText('Opens')).toBeChecked()
    expect(workspaceService.update).not.toHaveBeenCalled()
  })

  it('keeps the long consent text in the tooltip of its label', async () => {
    renderComponent(true)

    expect(screen.queryByText(/Italian Garante/)).toBeNull()
    fireEvent.mouseEnter(screen.getByLabelText('About consent'))

    expect(await screen.findByText(/Italian Garante/)).toBeInTheDocument()
  })

  it('lists the values without a switch nor a save bar for a member who is not the owner', () => {
    renderComponent(
      false,
      makeWorkspace({
        email_tracking_enabled: true,
        email_tracking: { opens_enabled: true, clicks_enabled: false, unknown_consent: 'no_track' }
      })
    )

    expect(screen.queryByRole('switch')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    const row = (label: string) => screen.getByText(label).closest('[data-settings-row]') as HTMLElement
    expect(row('Opens').textContent).toContain('On')
    expect(row('Clicks').textContent).toContain('Off')
    expect(screen.getByText('Not tracked')).toBeInTheDocument()
  })

  // The providers above on the same page save the workspace too: their refresh brings a new
  // workspace object, which must not wipe a tracking edit not saved yet.
  it('keeps an unsaved edit when the workspace is refreshed with the same tracking policy', () => {
    const { rerender } = renderComponent(true, makeWorkspace({ email_tracking_enabled: true }))

    fireEvent.click(screen.getByLabelText('Opens'))
    rerender(makeWorkspace({ email_tracking_enabled: true, marketing_email_provider_id: 'int_b' }))

    expect(screen.getByLabelText('Opens')).not.toBeChecked()
    expect(screen.getByRole('button', { name: 'Save' })).toBeInTheDocument()
  })

  it('takes the stored policy when another save changed it', () => {
    const { rerender } = renderComponent(true, makeWorkspace({ email_tracking_enabled: true }))

    rerender(
      makeWorkspace({
        email_tracking_enabled: true,
        email_tracking: { opens_enabled: false, clicks_enabled: true, unknown_consent: 'track' }
      })
    )

    expect(screen.getByLabelText('Opens')).not.toBeChecked()
  })

  // The provider roles are set on the same page: the save leaves them out so the server keeps the
  // stored ones, not the ones this page loaded before a role changed.
  it('leaves the provider roles out of its save', async () => {
    renderComponent(
      true,
      makeWorkspace({
        email_tracking_enabled: true,
        marketing_email_provider_id: 'int_a',
        transactional_email_provider_id: 'int_t'
      })
    )

    fireEvent.click(screen.getByLabelText('Clicks'))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(workspaceService.update).toHaveBeenCalled())
    const sent = sentSettings()
    expect(sent).not.toHaveProperty('marketing_email_provider_id')
    expect(sent).not.toHaveProperty('transactional_email_provider_id')
  })
})
