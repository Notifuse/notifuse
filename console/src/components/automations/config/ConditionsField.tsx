import React, { useRef, useState } from 'react'
import { cloneDeep, get, isEqual, set } from 'lodash'
import { Button, Drawer, Popconfirm, Space } from 'antd'
import { PlusOutlined, EditOutlined } from '@ant-design/icons'
import { useLingui } from '@lingui/react/macro'
import { Plural } from '@lingui/react/macro'
import { TreeNodeInput } from '../../segment/input'
import { TableSchemas } from '../../segment/table_schemas'
import type { TableSchema } from '../../../services/api/segment'
import { asEditableRoot, HasLeaf, pruneIncompleteConditions } from '../../segment/tree_completeness'
import { useAutomation } from '../context'
import type { TreeNode } from '../../../services/api/segment'

// Shown to TreeNodeInput while the editor is open and still empty. It is never handed to the
// caller: a branch with zero leaves is not "no conditions" to the server, it is a payload it
// rejects, so an untouched editor must leave the config alone.
const EMPTY_TREE: TreeNode = {
  kind: 'branch',
  branch: {
    operator: 'and',
    leaves: []
  }
}

const countLeaves = (node: TreeNode | undefined): number => {
  if (!node) return 0
  if (node.kind === 'leaf') return node.leaf ? 1 : 0
  return (node.branch?.leaves ?? []).reduce((total, child) => total + countLeaves(child), 0)
}

interface ConditionsFieldProps {
  /** Names the field in the panel and titles the drawer. */
  title: string
  /** Shown under the summary in the panel. */
  description: string
  /** Wording of the button that opens an editor with nothing in it yet. */
  addLabel: string
  value?: TreeNode
  onChange: (conditions: TreeNode) => void
  onClear: () => void
  /** Guidance shown above the editor, inside the drawer. */
  notice?: React.ReactNode
  /** The condition types offered; every type by default. */
  schemas?: { [key: string]: TableSchema }
}

/**
 * A condition tree edited in a drawer rather than inline.
 *
 * The tree editor is the same component segments use, and segments give it a drawer at 90% of
 * the viewport for a reason: a nested AND/OR tree, each leaf carrying a source, a field, an
 * operator and a value, does not fit a canvas side panel. Inlining it forced the panel to 640px
 * for the Filter node and still left the editor cramped, while making the panel's own fields
 * harder to scan.
 *
 * Edits write through as they happen — there is no draft and no Cancel, because the canvas
 * already snapshots whole nodes for undo/redo and every other field in the panel behaves the
 * same way. A drawer promises nothing more than that; a modal would, which is why this is not
 * a modal.
 */
export const ConditionsField: React.FC<ConditionsFieldProps> = ({
  title,
  description,
  addLabel,
  value,
  onChange,
  onClear,
  notice,
  schemas
}) => {
  const { t } = useLingui()
  const { lists, workspace, canReadTemplates, readOnly } = useAutomation()
  const [open, setOpen] = useState(false)
  // Where the editor's new, unconfirmed condition sits, if one is open.
  const newConditionRef = useRef<{ path: string; key: number } | undefined>(undefined)
  // The conditions as they were when the drawer opened.
  const openedRef = useRef<TreeNode | undefined>(undefined)

  const openDrawer = () => {
    openedRef.current = value
    setOpen(true)
  }

  const configured = HasLeaf(value)
  const leafCount = countLeaves(value)

  // Closing is the commit point. TreeNodeInput hands a leaf back the moment a source is
  // picked, before any filter exists, so a user who opens the editor and changes their mind
  // would otherwise leave behind a condition the server refuses — blocking every later save
  // of the automation, with nothing on screen to explain why.
  //
  // A condition added and never confirmed goes too, complete or not: a company condition starts as
  // « has at least one company », which the server accepts, and keeping it would filter contacts on
  // a condition the user never confirmed.
  const close = () => {
    let tree = value
    const added = newConditionRef.current
    newConditionRef.current = undefined
    if (added && value) {
      const cloned = cloneDeep(asEditableRoot(value)) as TreeNode
      const group = get(cloned, added.path)
      if (Array.isArray(group) && added.key < group.length) {
        set(
          cloned,
          added.path,
          group.filter((_node: TreeNode, index: number) => index !== added.key)
        )
        tree = cloned
      }
    }

    let pruned = pruneIncompleteConditions(tree)
    // A condition alone at the root, which the editor wrapped in a group, is handed back as it was
    // when the drawer opened if nothing else changed: the group alone would read as a change. A tree
    // that opened as a group already has the editor's shape and is left as it is.
    const opened = openedRef.current
    if (pruned && opened?.kind === 'leaf' && isEqual(pruned, asEditableRoot(opened))) pruned = opened

    if (!pruned) {
      if (HasLeaf(value)) onClear()
    } else if (pruned !== value) {
      onChange(pruned)
    }

    setOpen(false)
  }

  return (
    <>
      {/* Read-only (a live automation, or no write permission): the summary, nothing to change. */}
      {!configured && readOnly && <div className="text-xs text-ink-3">{t`No conditions`}</div>}

      {!configured && !readOnly && (
        <Button type="link" size="small" icon={<PlusOutlined />} onClick={openDrawer}>
          {addLabel}
        </Button>
      )}

      {configured && (
        <div className="rounded-md border border-line p-2">
          <div className="text-sm font-medium text-ink-2">{title}</div>
          <div className="mt-0.5 text-xs text-ink-3">
            {/* A count rather than a rendering of the tree: a partial paraphrase that quietly
                dropped a nested branch would be worse than no paraphrase at all. */}
            <Plural value={leafCount} one="# condition" other="# conditions" />
          </div>
          <div className="mt-1 text-xs text-ink-3">{description}</div>
          {!readOnly && (
          <Space size="small" className="mt-2">
            <Button type="link" size="small" icon={<EditOutlined />} onClick={openDrawer}>
              {t`Edit`}
            </Button>
            {/* Confirmed, because one click here discards a whole tree that took real work to
                build, and the summary shows only a count — there is nothing on screen to make the
                loss obvious afterwards. A generic title rather than the field's own `title` prop:
                lowercasing a translated noun to splice into a sentence breaks in languages that
                capitalise them. */}
            <Popconfirm
              title={t`Remove conditions`}
              description={t`The whole condition tree will be deleted.`}
              onConfirm={onClear}
              okText={t`Remove`}
              cancelText={t`Cancel`}
              okButtonProps={{ danger: true }}
            >
              <Button type="link" size="small" danger>
                {t`Remove`}
              </Button>
            </Popconfirm>
          </Space>
          )}
        </div>
      )}

      <Drawer
        title={title}
        open={open}
        size={960}
        onClose={close}
        destroyOnHidden
        extra={<Button type="primary" onClick={close}>{t`Done`}</Button>}
      >
        {notice}
        <TreeNodeInput
          value={asEditableRoot(value) ?? EMPTY_TREE}
          onChange={onChange}
          schemas={schemas ?? TableSchemas}
          lists={lists}
          workspaceId={workspace.id}
          canReadTemplates={canReadTemplates}
          customFieldLabels={workspace.settings?.custom_field_labels}
          companyCustomFieldLabels={workspace.settings?.company_custom_field_labels}
          onNewConditionChange={(location) => {
            newConditionRef.current = location
          }}
        />
      </Drawer>
    </>
  )
}
