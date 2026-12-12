import { describe, it, expect, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { TriggerConfigForm } from './TriggerConfigForm'
import type { TreeNode } from '../../../services/api/segment'

// antd's Select and Cascader mount a ResizeObserver; jsdom doesn't provide one.
class ResizeObserverStub {
  observe() {}
  unobserve() {}
  disconnect() {}
}
vi.stubGlobal('ResizeObserver', ResizeObserverStub)

vi.mock('../context', () => ({
  useAutomation: () => ({
    lists: [{ id: 'list123', name: 'My List' }],
    workspace: { id: 'ws1' }
  })
}))

// The tree editor is exercised by its own tests; here it only needs to be identifiable and
// able to report a change back, so the panel's wiring is what gets asserted.
vi.mock('../../segment/input', () => ({
  TreeNodeInput: ({
    onChange
  }: {
    onChange: (tree: TreeNode) => void
  }) => (
    <button
      data-testid="tree-editor"
      onClick={() => onChange(contactsTree)}
    >
      tree editor
    </button>
  )
}))

// The selectors query the API; here they only need to show their value and report a choice.
vi.mock('../../segment/BroadcastSelectorInput', () => ({
  default: ({ value, onChange }: { value?: string | null; onChange?: (v: string | null) => void }) => (
    <button data-testid="broadcast-selector" onClick={() => onChange?.('bc-1')}>
      broadcast:{value ?? 'any'}
    </button>
  )
}))
vi.mock('../../templates/TemplateSelectorInput', () => ({
  default: ({
    value,
    onChange,
    canReadTemplates,
    disabled,
    anyLabel,
    subtitle,
    sendsWith
  }: {
    value?: string | null
    onChange?: (v: string | null) => void
    canReadTemplates?: boolean
    disabled?: boolean
    anyLabel?: string
    subtitle?: string
    sendsWith?: unknown
  }) => (
    <button
      data-testid="template-selector"
      data-sends-with={JSON.stringify(sendsWith ?? null)}
      data-any-label={anyLabel}
      data-subtitle={subtitle}
      data-can-read-templates={String(canReadTemplates)}
      data-disabled={String(!!disabled)}
      onClick={() => onChange?.('tpl-1')}
    >
      template:{value ?? 'any'}
    </button>
  )
}))

// The company selector reads companies; here it shows what the form hands it and reports a choice.
vi.mock('./TriggerCompanySelect', () => ({
  TriggerCompanySelect: ({
    value,
    onChange,
    canRead,
    disabled
  }: {
    value?: string
    onChange: (id: string | undefined) => void
    canRead: boolean
    disabled?: boolean
  }) => (
    <div data-testid="company-select" data-can-read={String(canRead)} data-disabled={String(!!disabled)}>
      company:{value ?? 'any'}
      <button onClick={() => onChange('co-2')}>pick co-2</button>
      <button onClick={() => onChange(undefined)}>clear company</button>
    </div>
  )
}))

vi.mock('@tanstack/react-query', () => ({
  useQuery: () => ({ data: { lists: [] } })
}))

const contactsTree: TreeNode = {
  kind: 'branch',
  branch: {
    operator: 'and',
    leaves: [
      {
        kind: 'leaf',
        leaf: {
          source: 'contacts',
          contact: {
            filters: [
              { field_name: 'country', field_type: 'string', operator: 'equals', string_values: ['US'] }
            ]
          }
        }
      }
    ]
  }
}

const timelineTree: TreeNode = {
  kind: 'branch',
  branch: {
    operator: 'and',
    leaves: [
      {
        kind: 'leaf',
        leaf: {
          source: 'contact_timeline',
          contact_timeline: { kind: 'email.opened', count_operator: 'at_least', count_value: 3 }
        }
      }
    ]
  }
}

interface TriggerConfigLike {
  event_kind?: string
  frequency?: 'once' | 'every_time'
  conditions?: TreeNode
  link_url?: string
  broadcast_id?: string
  template_id?: string
  company_id?: string
}

const renderForm = (
  config: TriggerConfigLike,
  onChange = vi.fn(),
  canReadTemplates?: boolean,
  readOnly?: boolean,
  canReadContacts?: boolean
) => {
  render(
    <I18nProvider i18n={i18n}>
      <TriggerConfigForm
        config={config}
        onChange={onChange}
        workspaceId="ws1"
        canReadTemplates={canReadTemplates}
        canReadContacts={canReadContacts}
        readOnly={readOnly}
      />
    </I18nProvider>
  )
  return onChange
}

describe('TriggerConfigForm entry conditions', () => {
  it('offers to add conditions when the automation has none', () => {
    renderForm({ event_kind: 'contact.created', frequency: 'once' })

    expect(screen.getByText('Add entry conditions')).toBeInTheDocument()
    expect(screen.queryByTestId('tree-editor')).not.toBeInTheDocument()
  })

  // An automation created through the API carries conditions the console has no other way to
  // show. The panel has to say they exist even though the editor itself is behind a drawer.
  it('summarises the conditions an automation already carries', () => {
    renderForm({ event_kind: 'contact.created', frequency: 'once', conditions: contactsTree })

    expect(screen.getByText('1 condition')).toBeInTheDocument()
    expect(screen.queryByText('Add entry conditions')).not.toBeInTheDocument()
  })

  // A tree with no leaves is not "empty conditions", it is a payload the backend rejects —
  // TreeNodeBranch.Validate refuses a branch with zero leaves and the whole save 400s. So
  // opening the editor must not write anything into the config.
  it('writes nothing to the config when the editor is merely opened', async () => {
    const onChange = renderForm({ event_kind: 'contact.created', frequency: 'once' })

    await userEvent.click(screen.getByText('Add entry conditions'))

    expect(screen.getByTestId('tree-editor')).toBeInTheDocument()
    expect(onChange).not.toHaveBeenCalled()
  })

  it('emits the tree the editor reports', async () => {
    const onChange = renderForm({ event_kind: 'contact.created', frequency: 'once' })

    await userEvent.click(screen.getByText('Add entry conditions'))
    await userEvent.click(screen.getByTestId('tree-editor'))

    expect(onChange).toHaveBeenCalledWith(expect.objectContaining({ conditions: contactsTree }))
  })

  it('clears the conditions when they are removed', async () => {
    const onChange = renderForm({
      event_kind: 'contact.created',
      frequency: 'once',
      conditions: contactsTree
    })

    // Removal is behind a Popconfirm whose OK button repeats the trigger's label, so confirm
    // inside the popup rather than by text alone.
    await userEvent.click(screen.getByText('Remove'))
    const popup = await screen.findByRole('tooltip')
    await userEvent.click(within(popup).getByText('Remove'))

    expect(onChange).toHaveBeenCalledWith(expect.objectContaining({ conditions: undefined }))
  })
})

describe('TriggerConfigForm guidance', () => {
  const inclusiveNote = /includes the event that fires the automation/
  const frequencyNote = /evaluated for every matching event/

  const openEditor = async () => userEvent.click(screen.getByText('Edit'))

  it('explains inclusive counting only when the tree reads the timeline', async () => {
    renderForm({ event_kind: 'contact.created', frequency: 'once', conditions: timelineTree })
    await openEditor()
    expect(screen.getByText(inclusiveNote)).toBeInTheDocument()
  })

  it('says nothing about counting for a condition that reads no timeline', async () => {
    renderForm({ event_kind: 'contact.created', frequency: 'once', conditions: contactsTree })
    await openEditor()
    expect(screen.queryByText(inclusiveNote)).not.toBeInTheDocument()
  })

  it('warns about cost on a frequent event', async () => {
    renderForm({ event_kind: 'email.opened', frequency: 'once', conditions: contactsTree })
    await openEditor()
    expect(screen.getByText(frequencyNote)).toBeInTheDocument()
  })

  it('says nothing about cost on an infrequent event', async () => {
    renderForm({ event_kind: 'contact.created', frequency: 'once', conditions: contactsTree })
    await openEditor()
    expect(screen.queryByText(frequencyNote)).not.toBeInTheDocument()
  })
})

describe('TriggerConfigForm existing controls', () => {
  // The frequency moved to the editor's settings column (EditorSettings).
  it('renders the trigger event, and no frequency control', () => {
    renderForm({ event_kind: 'contact.created', frequency: 'once' })

    expect(screen.getByText('Trigger Event')).toBeInTheDocument()
    expect(screen.queryByText('Frequency')).not.toBeInTheDocument()
  })

  // The field filter and the entry conditions are different things, and the panel shows both
  // for contact.updated. Their labels have to stay distinguishable.
  it('keeps the field filter distinct from the entry conditions', () => {
    renderForm({ event_kind: 'contact.updated', frequency: 'once', conditions: contactsTree })

    expect(screen.getByText('Trigger on specific field changes')).toBeInTheDocument()
    expect(screen.getByText('Entry conditions')).toBeInTheDocument()
  })
})

describe('TriggerConfigForm tracking consent fields', () => {
  it('offers the tracking consents as fields a contact update can trigger on', async () => {
    renderForm({ event_kind: 'contact.updated', frequency: 'once' })

    const fieldFilter = screen.getByText('Trigger on specific field changes').closest('.ant-form-item') as HTMLElement
    // The option list is virtualised: narrow it so the consent group is rendered.
    await userEvent.type(within(fieldFilter).getByRole('combobox'), 'Tracking')

    expect(await screen.findByText('Opens Tracking Consent')).toBeInTheDocument()
    expect(screen.getByText('Clicks Tracking Consent')).toBeInTheDocument()
  })
})

describe('TriggerConfigForm link click filters', () => {
  it('shows the link, broadcast and template filters for a link click', () => {
    renderForm({ event_kind: 'email.link_clicked', frequency: 'every_time', link_url: '/pricing', broadcast_id: 'bc-9' })

    expect(screen.getByText('Clicked link contains')).toBeInTheDocument()
    expect(screen.getByDisplayValue('/pricing')).toBeInTheDocument()
    expect(screen.getByTestId('broadcast-selector')).toHaveTextContent('broadcast:bc-9')
    expect(screen.getByTestId('template-selector')).toHaveTextContent('template:any')
    // An empty template filter means every template: the window offers it as a row.
    expect(screen.getByTestId('template-selector').dataset.anyLabel).toBe('Any template')
    expect(screen.getByTestId('template-selector').dataset.subtitle).toBe('Only links in emails sent with this template.')
    // A filter sends nothing: the window names no sender.
    expect(screen.getByTestId('template-selector').dataset.sendsWith).toBe('null')
    expect(screen.getByText(/does not start it again/)).toBeInTheDocument()
  })

  // Without Templates read the template filter shows the stored ID, locked.
  it.each([
    { given: false, passed: 'false' },
    { given: true, passed: 'true' },
    { given: undefined, passed: 'true' }
  ])('gives the template filter Templates read $given', ({ given, passed }) => {
    renderForm({ event_kind: 'email.link_clicked', frequency: 'every_time', template_id: 'tpl-9' }, vi.fn(), given)

    expect(screen.getByTestId('template-selector').getAttribute('data-can-read-templates')).toBe(passed)
  })

  it('shows none of them for a plain email click', () => {
    renderForm({ event_kind: 'email.clicked', frequency: 'once' })

    expect(screen.queryByText('Clicked link contains')).not.toBeInTheDocument()
    expect(screen.queryByTestId('broadcast-selector')).not.toBeInTheDocument()
  })

  it('emits each filter it is given', async () => {
    const onChange = renderForm({ event_kind: 'email.link_clicked', frequency: 'every_time' })

    await userEvent.type(screen.getByPlaceholderText('e.g. /pricing'), 'p')
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ link_url: 'p' }))

    await userEvent.click(screen.getByTestId('broadcast-selector'))
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ broadcast_id: 'bc-1' }))

    await userEvent.click(screen.getByTestId('template-selector'))
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ template_id: 'tpl-1' }))
  })

  it('warns that a link click fires often', async () => {
    renderForm({ event_kind: 'email.link_clicked', frequency: 'once', conditions: contactsTree })
    await userEvent.click(screen.getByText('Edit'))
    expect(screen.getByText(/evaluated for every matching event/)).toBeInTheDocument()
  })
})

describe('TriggerConfigForm event change', () => {
  it('drops the link click filters when the event changes', async () => {
    // email.clicked takes none of them: the server would refuse the trigger.
    const onChange = renderForm({
      event_kind: 'email.link_clicked',
      frequency: 'every_time',
      link_url: '/pricing',
      broadcast_id: 'bc-9',
      template_id: 'tpl-9'
    })

    await userEvent.click(screen.getByRole('combobox'))
    await userEvent.click(await screen.findByRole('menuitemcheckbox', { name: 'Clicked' }))

    const emitted = onChange.mock.calls[onChange.mock.calls.length - 1][0]
    expect(emitted.event_kind).toBe('email.clicked')
    expect(emitted.link_url).toBeUndefined()
    expect(emitted.broadcast_id).toBeUndefined()
    expect(emitted.template_id).toBeUndefined()
  })
})

describe('TriggerConfigForm company event change', () => {
  it.each([
    { pick: 'Linked', kind: 'company.linked' },
    { pick: 'Unlinked', kind: 'company.unlinked' }
  ])('keeps the company filter when $pick is picked', async ({ pick, kind }) => {
    const onChange = renderForm({ event_kind: 'company.linked', frequency: 'every_time', company_id: 'co-1' })

    await userEvent.click(screen.getByRole('combobox'))
    await userEvent.click(await screen.findByRole('menuitemcheckbox', { name: pick }))

    const emitted = onChange.mock.calls[onChange.mock.calls.length - 1][0]
    expect(emitted.event_kind).toBe(kind)
    expect(emitted.company_id).toBe('co-1')
  })

  it('drops the company filter for an event outside the company group', async () => {
    // The server refuses a company filter on any event but company.*.
    const onChange = renderForm({ event_kind: 'company.linked', frequency: 'every_time', company_id: 'co-1' })

    await userEvent.click(screen.getByRole('combobox'))
    // The group is found by its text.
    const contactGroup = (await screen.findAllByRole('menuitemcheckbox')).find((item) => item.textContent === 'Contact')!
    await userEvent.click(contactGroup)
    await userEvent.click(await screen.findByRole('menuitemcheckbox', { name: 'Created' }))

    const emitted = onChange.mock.calls[onChange.mock.calls.length - 1][0]
    expect(emitted.event_kind).toBe('contact.created')
    expect(emitted.company_id).toBeUndefined()
  })
})

describe('TriggerConfigForm company filter', () => {
  it.each(['company.linked', 'company.link_updated', 'company.unlinked'])(
    'offers an optional company for %s, empty meaning every company',
    (kind) => {
      renderForm({ event_kind: kind, frequency: 'every_time', company_id: 'co-1' })
      expect(screen.getByText('Company')).toBeInTheDocument()
      expect(screen.getByText('Empty: all companies.')).toBeInTheDocument()
      expect(screen.getByTestId('company-select')).toHaveTextContent('company:co-1')
    }
  )

  it('offers no company filter outside the company events', () => {
    renderForm({ event_kind: 'contact.created', frequency: 'once' })
    expect(screen.queryByTestId('company-select')).toBeNull()
  })

  it('writes the picked company, and removes it once cleared', async () => {
    const onChange = renderForm({ event_kind: 'company.linked', frequency: 'every_time', company_id: 'co-1' })
    await userEvent.click(screen.getByText('pick co-2'))
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ event_kind: 'company.linked', company_id: 'co-2' }))
    await userEvent.click(screen.getByText('clear company'))
    expect(onChange.mock.calls.at(-1)![0].company_id).toBeUndefined()
  })

  it.each([
    { canReadContacts: false, readOnly: false },
    { canReadContacts: true, readOnly: true },
    { canReadContacts: undefined, readOnly: false }
  ])('hands Contacts read $canReadContacts and read-only $readOnly to the selector', ({ canReadContacts, readOnly }) => {
    renderForm({ event_kind: 'company.unlinked', frequency: 'every_time' }, vi.fn(), true, readOnly, canReadContacts)
    const select = screen.getByTestId('company-select')
    expect(select.dataset.canRead).toBe(String(canReadContacts ?? true))
    expect(select.dataset.disabled).toBe(String(readOnly))
  })
})

// The template field sets its own `disabled`, which wins over the read-only ConfigProvider.
describe('TriggerConfigForm read-only', () => {
  it.each([
    { readOnly: true, passed: 'true' },
    { readOnly: false, passed: 'false' }
  ])('locks the link template when read-only is $readOnly', ({ readOnly, passed }) => {
    renderForm({ event_kind: 'email.link_clicked', frequency: 'once' }, vi.fn(), true, readOnly)
    expect(screen.getByTestId('template-selector').dataset.disabled).toBe(passed)
  })
})
