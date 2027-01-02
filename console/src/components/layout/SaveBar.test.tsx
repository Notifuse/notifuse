import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { App, ConfigProvider } from 'antd'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { SaveBar } from './SaveBar'

// The bar guards navigation away from unsaved edits; the suite renders it
// outside a router, so the blocker is stubbed. shouldBlockFn is captured so the
// guard's own condition can be asserted.
const shouldBlock = vi.fn()
const here = { pathname: '/settings/general', search: {} }
const leaves = (next: object = { pathname: '/settings/team' }) => shouldBlock({ current: here, next: { ...here, ...next } })
vi.mock('@tanstack/react-router', () => ({
  useBlocker: (opts: { shouldBlockFn: (to: { current: object; next: object }) => boolean }) => {
    shouldBlock.mockImplementation(opts.shouldBlockFn)
    return { status: 'idle', proceed: undefined, reset: undefined }
  }
}))

// Empty messages: the Lingui macro falls back to the source text as the message.
i18n.loadAndActivate({ locale: 'en', messages: {} })

const renderBar = (props: Partial<Parameters<typeof SaveBar>[0]> = {}) => {
  const onSave = vi.fn()
  const onDiscard = vi.fn()
  const result = render(
    <I18nProvider i18n={i18n}>
      <ConfigProvider>
        <App>
          <SaveBar
            dirty
            saving={false}
            onSave={onSave}
            onDiscard={onDiscard}
            leaveWarning="Leaving discards them."
            {...props}
          />
        </App>
      </ConfigProvider>
    </I18nProvider>
  )
  return { ...result, onSave, onDiscard }
}

describe('SaveBar', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('stays out of the way while the form is pristine', () => {
    renderBar({ dirty: false })
    expect(screen.queryByText('Unsaved changes')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
  })

  it('offers Save and Discard once there are edits', () => {
    const { onSave, onDiscard } = renderBar()

    expect(screen.getByText('Unsaved changes')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(onSave).toHaveBeenCalledTimes(1)

    fireEvent.click(screen.getByRole('button', { name: /^Discard$/i }))
    expect(onDiscard).toHaveBeenCalledTimes(1)
  })

  it('stays up through the save with Discard locked out', () => {
    renderBar({ saving: true })
    // The bar owns the spinner, so hiding it mid-request would drop the only
    // feedback that the save is running.
    expect(screen.getByText('Unsaved changes')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /^Discard$/i })).toBeDisabled()
  })

  it('saves on Cmd/Ctrl+S only while there is something to save', () => {
    const { onSave, rerender } = renderBar({ dirty: false })

    fireEvent.keyDown(window, { key: 's', metaKey: true })
    expect(onSave).not.toHaveBeenCalled()

    rerender(
      <I18nProvider i18n={i18n}>
        <ConfigProvider>
          <App>
            <SaveBar
              dirty
              saving={false}
              onSave={onSave}
              onDiscard={vi.fn()}
              leaveWarning="Leaving discards them."
            />
          </App>
        </ConfigProvider>
      </I18nProvider>
    )

    fireEvent.keyDown(window, { key: 's', ctrlKey: true })
    expect(onSave).toHaveBeenCalledTimes(1)
  })

  // A drawer or a modal over the page has its own form: Cmd+S typed there must not save the page.
  it('leaves Cmd/Ctrl+S to a drawer or a modal open over the page', () => {
    const { onSave } = renderBar()
    for (const className of ['ant-drawer', 'ant-modal']) {
      const overlay = document.createElement('div')
      overlay.className = className
      const input = document.createElement('input')
      overlay.appendChild(input)
      document.body.appendChild(overlay)
      fireEvent.keyDown(input, { key: 's', metaKey: true })
      overlay.remove()
    }
    expect(onSave).not.toHaveBeenCalled()

    fireEvent.keyDown(document.body, { key: 's', metaKey: true })
    expect(onSave).toHaveBeenCalledTimes(1)
  })

  it('keeps Cmd/Ctrl+S when the bar itself sits in the drawer', () => {
    const { container, onSave } = renderBar()
    container.className = 'ant-drawer'
    const input = document.createElement('input')
    container.appendChild(input)
    fireEvent.keyDown(input, { key: 's', ctrlKey: true })
    expect(onSave).toHaveBeenCalledTimes(1)
  })

  it('releases the shortcut and the leave guard while the save is in flight', () => {
    // A second Cmd+S mid-request would submit the form twice.
    const { onSave } = renderBar({ saving: true })

    fireEvent.keyDown(window, { key: 's', metaKey: true })

    expect(onSave).not.toHaveBeenCalled()
    expect(leaves()).toBe(false)
  })

  it('blocks navigation while edits are pending', () => {
    renderBar()
    expect(leaves()).toBe(true)
    expect(leaves({ search: { tab: 'logs' } })).toBe(true)
    // A link to a section of the page keeps the edits.
    expect(leaves({ hash: 'dkim' })).toBe(false)
  })

  it('names the shortcut of the platform on the Save button', async () => {
    const platform = vi.spyOn(navigator, 'platform', 'get')
    platform.mockReturnValue('MacIntel')
    const { unmount } = renderBar()
    fireEvent.mouseEnter(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('⌘S')).toBeInTheDocument()
    unmount()

    platform.mockReturnValue('Win32')
    renderBar()
    fireEvent.mouseEnter(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Ctrl+S')).toBeInTheDocument()
    platform.mockRestore()
  })

  it('takes another label for its save button', () => {
    renderBar({ saveLabel: 'Save changes' })
    expect(screen.getByRole('button', { name: 'Save changes' })).toBeInTheDocument()
  })

  it('disables the save, with its reason as tooltip, and leaves the shortcut alone', async () => {
    const { onSave } = renderBar({ saveDisabled: true, saveDisabledReason: 'Choose a list first' })
    const button = screen.getByRole('button', { name: 'Save' })
    expect(button).toBeDisabled()
    fireEvent.keyDown(window, { key: 's', ctrlKey: true })
    expect(onSave).not.toHaveBeenCalled()
    fireEvent.mouseEnter(button.parentElement as HTMLElement)
    expect(await screen.findByText('Choose a list first')).toBeInTheDocument()
  })

  it('leaves navigation to the screen when told to', () => {
    renderBar({ blockNavigation: false })
    expect(leaves()).toBe(false)
  })
})
