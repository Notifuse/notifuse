import { describe, it, expect, vi } from 'vitest'
import { act, render, screen, fireEvent, within } from '@testing-library/react'
import { App } from 'antd'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { PermissionsMatrix } from '../PermissionsMatrix'
import {
  ALL_PERMISSION_RESOURCES,
  OPT_IN_PERMISSION_RESOURCES,
  PERMISSION_DESCRIPTORS,
  PERMISSION_GROUPS,
  completePermissions
} from '../../../services/api/permissions'
import type { PermissionResource, UserPermissions } from '../../../services/api/permissions'

i18n.loadAndActivate({ locale: 'en', messages: {} })

const renderMatrix = (options: { columns?: 1 | 3; disabled?: boolean } = {}) => {
  const onChange = vi.fn<(permissions: UserPermissions) => void>()
  const utils = render(
    <I18nProvider i18n={i18n}>
      <App>
        <PermissionsMatrix
          value={completePermissions()}
          onChange={onChange}
          columns={options.columns ?? 3}
          disabled={options.disabled ?? false}
        />
      </App>
    </I18nProvider>
  )
  return { ...utils, onChange }
}

const triggerFor = (label: string) =>
  screen.getByRole('button', { name: `Endpoints gated by ${label}` })

const rowFor = (resource: PermissionResource) => {
  const row = document.querySelector(`tr[data-row-key="${resource}"]`)
  expect(row).not.toBeNull()
  return row as HTMLElement
}

const resourceName = (resource: PermissionResource, label: string) =>
  within(rowFor(resource)).getByText(label)

const openPopover = async (label: string) => {
  fireEvent.click(triggerFor(label))
  const popovers = Array.from(document.querySelectorAll<HTMLElement>('.ant-popover')).filter(
    (el) => !el.className.includes('ant-popover-hidden')
  )
  expect(popovers.length).toBeGreaterThan(0)
  return popovers[popovers.length - 1]
}

// The Read switch is the first of the row, the Write switch the second.
const switchesFor = (resource: PermissionResource) => {
  const [read, write] = Array.from(
    rowFor(resource).querySelectorAll<HTMLButtonElement>('button[role="switch"]')
  )
  return { read, write }
}

describe('permission descriptors', () => {
  it('describes every resource the matrix renders a row for', () => {
    expect(Object.keys(PERMISSION_DESCRIPTORS).sort()).toEqual(
      [...ALL_PERMISSION_RESOURCES, ...OPT_IN_PERMISSION_RESOURCES].sort()
    )
  })
})

describe('permission matrix layout, groups and unenforced verbs', () => {
  it('splits the 7 groups into 3 balanced columns of 5 resources each when columns=3', () => {
    const { container } = renderMatrix({ columns: 3 })

    const tables = Array.from(container.querySelectorAll('table'))
    expect(tables).toHaveLength(3)
    expect(
      tables.map(
        (table) =>
          table.querySelectorAll('tbody tr[data-row-key]:not([data-row-key^="group:"])').length
      )
    ).toEqual([5, 5, 5])

    const groupRows = Array.from(container.querySelectorAll('tbody tr[data-row-key^="group:"]'))
    expect(groupRows).toHaveLength(PERMISSION_GROUPS.length)
    for (const row of groupRows) {
      expect(row.className).toContain('app-permissions-group-row')
      expect(row.className).not.toContain('bg-subtle')
    }
    expect(groupRows.map((row) => row.textContent?.trim())).toEqual([
      'Audience',
      'Content',
      'Sending',
      'Reporting',
      'Integrations',
      'Workspace',
      'Opt-in, never part of full access'
    ])

    const resourceRows = Array.from(
      container.querySelectorAll('tbody tr[data-row-key]:not([data-row-key^="group:"])')
    )
    expect(resourceRows).toHaveLength(
      ALL_PERMISSION_RESOURCES.length + OPT_IN_PERMISSION_RESOURCES.length
    )
  })

  it('keeps a single grouped table when columns=1', () => {
    const { container } = renderMatrix({ columns: 1 })

    expect(container.querySelectorAll('table')).toHaveLength(1)
    expect(
      container.querySelectorAll('tbody tr[data-row-key]:not([data-row-key^="group:"])')
    ).toHaveLength(ALL_PERMISSION_RESOURCES.length + OPT_IN_PERMISSION_RESOURCES.length)
  })

  it('locks all four unenforced verbs on with an explanatory tooltip in editable mode', async () => {
    renderMatrix()

    const pairs: Array<[PermissionResource, 'read' | 'write']> = [
      ['llm', 'read'],
      ['message_history', 'write'],
      ['webhook_events', 'write'],
      ['audit_logs', 'write']
    ]

    for (const [resource, verb] of pairs) {
      const control = switchesFor(resource)[verb]
      expect(control).toBeDisabled()
      expect(control).toHaveAttribute('aria-checked', 'true')
      // Wrapped in a span so hover events reach AntD Tooltip even though the switch is disabled.
      expect(control.parentElement?.tagName).toBe('SPAN')
    }

    fireEvent.mouseEnter(switchesFor('webhook_events').write.parentElement as HTMLElement)
    expect(
      await screen.findByText(
        'This permission is not enforced yet, so it is always granted. It cannot be turned off.'
      )
    ).toBeInTheDocument()
  })

  it('locks every switch while keeping the grant visible when disabled is true', () => {
    renderMatrix({ disabled: true })

    for (const resource of [...ALL_PERMISSION_RESOURCES, ...OPT_IN_PERMISSION_RESOURCES]) {
      const { read, write } = switchesFor(resource)
      expect(read).toBeDisabled()
      expect(write).toBeDisabled()
    }
  })

  it('leaves the read-only matrix flat without group headers, buttons, or forced unenforced verbs', () => {
    const { container } = render(
      <I18nProvider i18n={i18n}>
        <App>
          <PermissionsMatrix value={{ contacts: { read: true, write: false } }} />
        </App>
      </I18nProvider>
    )

    expect(screen.queryByRole('button')).toBeNull()
    expect(container.querySelector('tbody tr[data-row-key^="group:"]')).toBeNull()
    expect(container.querySelectorAll('tbody tr[data-row-key]')).toHaveLength(
      ALL_PERMISSION_RESOURCES.length + OPT_IN_PERMISSION_RESOURCES.length
    )
    // Read-only mode must not force unenforced verbs (e.g. llm.read, webhook_events.write) to granted.
    expect(rowFor('llm').textContent).not.toContain('Read')
    expect(rowFor('webhook_events').textContent).not.toContain('Write')
  })
})

describe('permission details popover', () => {
  it('opens a popover with the resource scope, selectable Read/Write endpoints, ARIA attributes, and caveat', async () => {
    renderMatrix()

    const trigger = triggerFor('Lists')
    expect(trigger).toHaveAttribute('aria-expanded', 'false')
    expect(trigger).toHaveAttribute('aria-haspopup', 'dialog')

    const details = await openPopover('Lists')
    expect(trigger).toHaveAttribute('aria-expanded', 'true')
    const controlsId = trigger.getAttribute('aria-controls')
    expect(controlsId).toBeTruthy()
    const scrollContainer = document.getElementById(controlsId as string)
    expect(scrollContainer).not.toBeNull()
    expect(scrollContainer).toHaveAttribute('tabindex', '0')

    expect(within(details).getByText('Lists')).toBeInTheDocument()
    expect(details.textContent).toContain('Mailing lists, their settings and statistics')
    expect(within(details).getByText('Read')).toBeInTheDocument()
    expect(within(details).getByText('Write')).toBeInTheDocument()

    const endpoint = within(details).getByText('/api/lists.subscribe')
    expect(endpoint.tagName).toBe('CODE')
    expect(endpoint.className).toContain('font-mono')
    expect(endpoint.className).toContain('break-words')
    expect(endpoint.closest('button')).toBeNull()
    expect(endpoint.closest('[aria-hidden="true"]')).toBeNull()

    expect(within(details).getByText('Watch out')).toBeInTheDocument()
    expect(details.textContent).toContain('Lists write also grants contact writing')

    // Second click unpins and closes the popover.
    fireEvent.click(trigger)
    expect(trigger).toHaveAttribute('aria-expanded', 'false')
  })

  it('switches cleanly between resource popovers and dismisses on Escape or outside click', async () => {
    renderMatrix()

    await openPopover('Contacts')
    expect(triggerFor('Contacts')).toHaveAttribute('aria-expanded', 'true')

    await openPopover('Lists')
    expect(triggerFor('Contacts')).toHaveAttribute('aria-expanded', 'false')
    expect(triggerFor('Lists')).toHaveAttribute('aria-expanded', 'true')

    // Escape closes the popover and stops propagation before a host drawer can see it.
    const parentEsc = vi.fn()
    window.addEventListener('keydown', parentEsc)
    try {
      fireEvent.keyDown(window, { key: 'Escape' })
      expect(triggerFor('Lists')).toHaveAttribute('aria-expanded', 'false')
      expect(parentEsc).not.toHaveBeenCalled()
    } finally {
      window.removeEventListener('keydown', parentEsc)
    }

    // Re-open and close via click outside.
    await openPopover('Templates')
    expect(triggerFor('Templates')).toHaveAttribute('aria-expanded', 'true')
    fireEvent.mouseDown(document.body)
    expect(triggerFor('Templates')).toHaveAttribute('aria-expanded', 'false')
  })

  it('previews on hover, keeps open while hovering the popover content, and closes after leaving', () => {
    vi.useFakeTimers()
    try {
      renderMatrix()
      const trigger = triggerFor('Contacts')

      fireEvent.mouseEnter(trigger)
      act(() => {
        vi.advanceTimersByTime(150)
      })
      expect(trigger).toHaveAttribute('aria-expanded', 'true')

      // Moving pointer from trigger into the popover cancels closing.
      fireEvent.mouseLeave(trigger)
      const content = document.getElementById(trigger.getAttribute('aria-controls') as string)
      expect(content).not.toBeNull()
      fireEvent.mouseEnter(content as HTMLElement)
      act(() => {
        vi.advanceTimersByTime(250)
      })
      expect(trigger).toHaveAttribute('aria-expanded', 'true')

      // Leaving the popover closes it after the delay.
      fireEvent.mouseLeave(content as HTMLElement)
      act(() => {
        vi.advanceTimersByTime(250)
      })
      expect(trigger).toHaveAttribute('aria-expanded', 'false')
    } finally {
      vi.useRealTimers()
    }
  })

  it('explains webhook_events write as granted and locked, matching the matrix', async () => {
    renderMatrix()

    const details = await openPopover('Webhook Events')
    expect(details.textContent).toContain('This verb gates nothing today')
    expect(details.textContent).toContain(
      'Exactly one inbound webhook event call is permission-checked and it is a read'
    )
    expect(details.textContent).toContain('granted and locked')
    expect(details.textContent).not.toContain('still yours to switch')
  })

  it('keeps one button per resource row and lets switches toggle without opening a popover', () => {
    const { onChange } = renderMatrix()

    expect(resourceName('templates', 'Templates').closest('button')).toBe(triggerFor('Templates'))
    expect(within(rowFor('templates')).getAllByRole('button')).toHaveLength(1)

    fireEvent.click(switchesFor('contacts').read)
    expect(onChange).toHaveBeenCalledTimes(1)
    expect(onChange.mock.calls[0][0].contacts).toEqual({ read: true, write: false })
    expect(document.querySelector('.ant-popover')).toBeNull()
  })
})
