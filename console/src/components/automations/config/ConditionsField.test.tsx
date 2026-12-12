import { useState } from 'react'
import { describe, it, expect, vi, afterEach } from 'vitest'
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { ConditionsField } from './ConditionsField'
import type { TreeNode } from '../../../services/api/segment'

class ResizeObserverStub {
  observe() {}
  unobserve() {}
  disconnect() {}
}
vi.stubGlobal('ResizeObserver', ResizeObserverStub)

const context = vi.hoisted(() => ({ canReadTemplates: true, readOnly: false }))

vi.mock('../context', () => ({
  useAutomation: () => ({
    lists: [{ id: 'list123', name: 'My List' }],
    workspace: {
      id: 'ws1',
      settings: {
        custom_field_labels: { custom_string_1: 'Société' },
        company_custom_field_labels: { custom_string_1: 'Plan' }
      }
    },
    canReadTemplates: context.canReadTemplates,
    readOnly: context.readOnly
  })
}))

// The real TreeNodeInput commits a leaf the instant a source is picked from the cascader,
// before any filter exists. The mock has to be able to do the same, or the abandonment path
// below is untestable.
vi.mock('../../segment/input', () => ({
  TreeNodeInput: ({
    value,
    onChange,
    canReadTemplates,
    schemas,
    customFieldLabels,
    companyCustomFieldLabels,
    onNewConditionChange
  }: {
    value?: TreeNode
    onChange: (tree: TreeNode) => void
    onNewConditionChange?: (location: { path: string; key: number } | undefined) => void
    canReadTemplates?: boolean
    schemas: Record<string, unknown>
    customFieldLabels?: Record<string, string>
    companyCustomFieldLabels?: Record<string, string>
  }) => (
    <>
      <button
        data-testid="tree-editor"
        data-can-read-templates={String(canReadTemplates)}
        data-schemas={Object.keys(schemas).join(',')}
        data-contact-labels={JSON.stringify(customFieldLabels ?? null)}
        data-company-labels={JSON.stringify(companyCustomFieldLabels ?? null)}
        data-root-kind={value?.kind}
        onClick={() => onChange(twoLeafTree)}
      >
        tree editor
      </button>
      <button data-testid="pick-source" onClick={() => onChange(incompleteTree)}>
        pick a source
      </button>
      {/* Like the real editor: a company condition starts complete, and stays new until confirmed. */}
      <button
        data-testid="pick-company"
        onClick={() => {
          const leaves = value?.branch?.leaves ?? []
          onChange({ kind: 'branch', branch: { operator: 'and', ...value?.branch, leaves: [...leaves, companyLeaf] } })
          onNewConditionChange?.({ path: 'branch.leaves', key: leaves.length })
        }}
      >
        pick a company condition
      </button>
      <button data-testid="rewrite-same" onClick={() => value && onChange(JSON.parse(JSON.stringify(value)) as TreeNode)}>
        rewrite the tree unchanged
      </button>
      <button data-testid="confirm-new" onClick={() => onNewConditionChange?.(undefined)}>
        confirm the new condition
      </button>
    </>
  )
}))

// A leaf the server would accept: a source AND a filter carrying everything the query builder
// needs. A leaf with an empty filters array is what the editor commits mid-build, and it is
// exactly what close() must prune — so the two must not be confused in fixtures.
const leaf = (field: string): TreeNode => ({
  kind: 'leaf',
  leaf: {
    source: 'contacts',
    contact: {
      filters: [{ field_name: field, field_type: 'string', operator: 'equals', string_values: ['x'] }]
    }
  }
})

const oneLeafTree: TreeNode = {
  kind: 'branch',
  branch: { operator: 'and', leaves: [leaf('country')] }
}

const twoLeafTree: TreeNode = {
  kind: 'branch',
  branch: {
    operator: 'and',
    leaves: [leaf('country'), { kind: 'branch', branch: { operator: 'or', leaves: [leaf('first_name')] } }]
  }
}

const emptyTree: TreeNode = { kind: 'branch', branch: { operator: 'and', leaves: [] } }

// A source picked, no filter added: what the editor commits mid-build, and what the server
// refuses with "contact condition must have at least one filter".
const incompleteTree: TreeNode = {
  kind: 'branch',
  branch: { operator: 'and', leaves: [{ kind: 'leaf', leaf: { source: 'contacts', contact: { filters: [] } } }] }
}

// A company condition with no filter and no role: complete, it reads « has at least one company ».
const companyLeaf: TreeNode = {
  kind: 'leaf',
  leaf: { source: 'companies', company: { operator: 'in', scope: 'any', role_operator: 'any', filters: [] } }
}
const companyTree: TreeNode = { kind: 'branch', branch: { operator: 'and', leaves: [companyLeaf] } }

// What an API client may save: a JSON company field compared as a string, with no path.
const apiCompanyJsonTree: TreeNode = {
  kind: 'branch',
  branch: {
    operator: 'and',
    leaves: [
      {
        kind: 'leaf',
        leaf: {
          source: 'companies',
          company: {
            operator: 'in',
            scope: 'primary',
            filters: [{ field_name: 'custom_json_1', field_type: 'string', operator: 'equals', string_values: ['x'] }]
          }
        }
      }
    ]
  }
}

// Controlled, like the real panel: what the field reports becomes its next value. Without
// this the component never sees the tree the editor just committed, and the pruning on close
// has nothing to prune.
const Harness = ({
  initial,
  onChange,
  onClear
}: {
  initial?: TreeNode
  onChange: (tree: TreeNode) => void
  onClear: () => void
}) => {
  const [value, setValue] = useState(initial)
  return (
    <ConditionsField
      title="Entry conditions"
      description="Only enroll contacts matching these conditions."
      addLabel="Add entry conditions"
      value={value}
      onChange={(tree) => {
        setValue(tree)
        onChange(tree)
      }}
      onClear={() => {
        setValue(undefined)
        onClear()
      }}
    />
  )
}

const renderField = (value?: TreeNode, handlers: { onChange?: (tree: TreeNode) => void; onClear?: () => void } = {}) => {
  const onChange = handlers.onChange ?? vi.fn()
  const onClear = handlers.onClear ?? vi.fn()
  render(
    <I18nProvider i18n={i18n}>
      <Harness initial={value} onChange={onChange} onClear={onClear} />
    </I18nProvider>
  )
  return { onChange, onClear }
}

// Removing a tree is behind a Popconfirm, whose OK button repeats the trigger's own label — so the
// confirmation has to be clicked inside the popup rather than by text alone.
const confirmRemove = async () => {
  await userEvent.click(screen.getByText('Remove'))
  const popup = await screen.findByRole('tooltip')
  await userEvent.click(within(popup).getByText('Remove'))
}

describe('ConditionsField', () => {
  afterEach(() => {
    context.canReadTemplates = true
    context.readOnly = false
  })

  it('read-only, shows the conditions and nothing to change', () => {
    context.readOnly = true
    renderField(twoLeafTree)
    expect(screen.getByText('2 conditions')).toBeInTheDocument()
    expect(screen.queryByText('Edit')).not.toBeInTheDocument()
    expect(screen.queryByText('Remove')).not.toBeInTheDocument()
    cleanup()
    renderField(undefined)
    expect(screen.getByText('No conditions')).toBeInTheDocument()
    expect(screen.queryByText('Add entry conditions')).not.toBeInTheDocument()
  })

  it('shows the add affordance and no editor when there is nothing configured', () => {
    renderField(undefined)

    expect(screen.getByText('Add entry conditions')).toBeInTheDocument()
    expect(screen.queryByTestId('tree-editor')).not.toBeInTheDocument()
  })

  // A branch with no leaves is what an editor hands back for "nothing configured". Treating it
  // as configured would show a summary of zero conditions and, worse, let it reach the API.
  it('treats a branch with no leaves as nothing configured', () => {
    renderField(emptyTree)

    expect(screen.getByText('Add entry conditions')).toBeInTheDocument()
  })

  it('counts every leaf, including those nested in sub-branches', () => {
    renderField(twoLeafTree)

    expect(screen.getByText('2 conditions')).toBeInTheDocument()
  })

  it('uses the singular for a single condition', () => {
    renderField(oneLeafTree)

    expect(screen.getByText('1 condition')).toBeInTheDocument()
  })

  // Without Templates read an email condition names its template by ID, locked: the editor gets
  // the automation's permission.
  it.each([false, true])('gives the editor Templates read %s', async (canRead) => {
    context.canReadTemplates = canRead
    renderField(oneLeafTree)

    await userEvent.click(screen.getByText('Edit'))
    expect(screen.getByTestId('tree-editor').getAttribute('data-can-read-templates')).toBe(String(canRead))
  })

  // The API accepts a single condition at the root; the editor only draws a group there
  it('opens a condition saved alone at the root inside an « all » group, without changing it', async () => {
    const leafOnly = oneLeafTree.kind === 'branch' ? oneLeafTree.branch!.leaves[0] : oneLeafTree
    const { onChange } = renderField(leafOnly)
    await userEvent.click(screen.getByText('Edit'))
    expect(screen.getByTestId('tree-editor')).toHaveAttribute('data-root-kind', 'branch')
    expect(onChange).not.toHaveBeenCalled()
  })

  // Rewritten as a group, the tree would read as an unsaved change and keep the automation from
  // being activated, though the user discarded their only edit.
  it('gives back a condition saved alone at the root as it was, once an addition is dropped', async () => {
    const leafOnly = oneLeafTree.kind === 'branch' ? oneLeafTree.branch!.leaves[0] : oneLeafTree
    const { onChange, onClear } = renderField(leafOnly)
    await userEvent.click(screen.getByText('Edit'))
    await userEvent.click(screen.getByTestId('pick-company'))
    await userEvent.click(screen.getByText('Done'))
    expect(onChange).toHaveBeenLastCalledWith(leafOnly)
    expect(onClear).not.toHaveBeenCalled()
  })

  // A group switched to « at least one » and back is written again by the editor as an equal copy:
  // close leaves it, so the canvas records no undo step that changes nothing.
  it('writes nothing on close when a group comes back equal to what the drawer opened on', async () => {
    const { onChange, onClear } = renderField(oneLeafTree)
    await userEvent.click(screen.getByText('Edit'))
    await userEvent.click(screen.getByTestId('rewrite-same'))
    expect(onChange).toHaveBeenCalledTimes(1)
    await userEvent.click(screen.getByText('Done'))
    expect(onChange).toHaveBeenCalledTimes(1)
    expect(onClear).not.toHaveBeenCalled()
  })

  it('keeps the editor out of the panel until it is asked for', async () => {
    renderField(oneLeafTree)

    expect(screen.queryByTestId('tree-editor')).not.toBeInTheDocument()
    await userEvent.click(screen.getByText('Edit'))
    expect(screen.getByTestId('tree-editor')).toBeInTheDocument()
  })

  // Edits write through as they happen; there is no draft to commit. The drawer's only control
  // closes it, which is why it says Done and not OK.
  it('reports an edit to the caller without waiting for the drawer to close', async () => {
    const { onChange } = renderField(oneLeafTree)

    await userEvent.click(screen.getByText('Edit'))
    await userEvent.click(screen.getByTestId('tree-editor'))

    expect(onChange).toHaveBeenCalledWith(twoLeafTree)
  })

  it('closes the drawer on Done without touching the value', async () => {
    const { onChange, onClear } = renderField(oneLeafTree)

    await userEvent.click(screen.getByText('Edit'))
    await userEvent.click(screen.getByText('Done'))

    expect(onChange).not.toHaveBeenCalled()
    expect(onClear).not.toHaveBeenCalled()
  })

  // Left in place, this condition blocks every later save of the automation — including
  // unrelated edits — with an error the console does not surface.
  it('drops a condition abandoned before any filter was added', async () => {
    const { onChange, onClear } = renderField(undefined)

    await userEvent.click(screen.getByText('Add entry conditions'))
    await userEvent.click(screen.getByTestId('pick-source'))
    await userEvent.click(screen.getByText('Done'))

    // The editor reported the half-built leaf while it was open...
    expect(onChange).toHaveBeenCalledWith(incompleteTree)
    // ...and closing took it back out.
    expect(onClear).toHaveBeenCalled()
  })

  it('drops an abandoned condition when the drawer is dismissed rather than confirmed', async () => {
    const { onClear } = renderField(incompleteTree)

    await userEvent.click(screen.getByText('Edit'))
    await userEvent.click(screen.getByLabelText('Close'))

    expect(onClear).toHaveBeenCalled()
  })

  it('keeps a complete tree untouched on close', async () => {
    const { onChange, onClear } = renderField(oneLeafTree)

    await userEvent.click(screen.getByText('Edit'))
    await userEvent.click(screen.getByText('Done'))

    expect(onChange).not.toHaveBeenCalled()
    expect(onClear).not.toHaveBeenCalled()
  })

  it('clears through the caller rather than emitting an empty tree', async () => {
    const { onClear, onChange } = renderField(oneLeafTree)

    await confirmRemove()

    expect(onClear).toHaveBeenCalled()
    expect(onChange).not.toHaveBeenCalled()
  })

  it('keeps the tree when the removal is not confirmed', async () => {
    const { onClear, onChange } = renderField(oneLeafTree)

    await userEvent.click(screen.getByText('Remove'))
    await userEvent.click(await screen.findByText('Cancel'))

    expect(onClear).not.toHaveBeenCalled()
    expect(onChange).not.toHaveBeenCalled()
  })

  it('offers the company condition and hands the editor both label maps of the workspace', async () => {
    renderField(undefined)
    await userEvent.click(screen.getByText('Add entry conditions'))
    const editor = screen.getByTestId('tree-editor')
    expect(editor.dataset.schemas?.split(',')).toContain('companies')
    expect(JSON.parse(editor.dataset.contactLabels!)).toEqual({ custom_string_1: 'Société' })
    expect(JSON.parse(editor.dataset.companyLabels!)).toEqual({ custom_string_1: 'Plan' })
  })

  it('keeps a company condition picked then confirmed', async () => {
    const { onChange, onClear } = renderField(undefined)
    await userEvent.click(screen.getByText('Add entry conditions'))
    await userEvent.click(screen.getByTestId('pick-company'))
    await userEvent.click(screen.getByTestId('confirm-new'))
    await userEvent.click(screen.getByText('Done'))
    expect(onChange).toHaveBeenLastCalledWith(companyTree)
    expect(onClear).not.toHaveBeenCalled()
  })

  // Its default already reads « has at least one company »: kept, it would filter on a condition
  // the user never confirmed.
  it('drops a company condition picked but never confirmed when Done closes the drawer', async () => {
    const { onChange, onClear } = renderField(undefined)
    await userEvent.click(screen.getByText('Add entry conditions'))
    await userEvent.click(screen.getByTestId('pick-company'))
    await userEvent.click(screen.getByText('Done'))
    expect(onChange).toHaveBeenCalledWith(companyTree)
    expect(onClear).toHaveBeenCalled()
  })

  it('drops a company condition picked but never confirmed when the drawer is dismissed', async () => {
    const { onClear } = renderField(undefined)
    await userEvent.click(screen.getByText('Add entry conditions'))
    await userEvent.click(screen.getByTestId('pick-company'))
    await userEvent.click(screen.getByLabelText('Close'))
    expect(onClear).toHaveBeenCalled()
  })

  it('drops only the unconfirmed new condition, the saved ones kept', async () => {
    const { onChange, onClear } = renderField(oneLeafTree)
    await userEvent.click(screen.getByText('Edit'))
    await userEvent.click(screen.getByTestId('pick-company'))
    await userEvent.click(screen.getByText('Done'))
    expect(onChange).toHaveBeenLastCalledWith(oneLeafTree)
    expect(onClear).not.toHaveBeenCalled()
  })

  it('keeps a company condition an API client saved on a JSON field as a string, through open and close', async () => {
    const { onChange, onClear } = renderField(apiCompanyJsonTree)
    await userEvent.click(screen.getByText('Edit'))
    await userEvent.click(screen.getByText('Done'))
    expect(onChange).not.toHaveBeenCalled()
    expect(onClear).not.toHaveBeenCalled()
  })
})
