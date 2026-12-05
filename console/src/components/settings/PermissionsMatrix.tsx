import { useCallback, useEffect, useId, useRef, useState } from 'react'
import { Popover, Switch, Table, Tag, Tooltip } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { Info } from 'lucide-react'
import { useLingui } from '@lingui/react/macro'
import { PERMISSION_RESOURCE_LABELS } from './permissionLabels'
import { PermissionDetailsContent } from './PermissionDetails'
import {
  ALL_PERMISSION_RESOURCES,
  OPT_IN_PERMISSION_RESOURCES,
  PERMISSION_DESCRIPTORS,
  PERMISSION_GROUPS,
  completePermissions,
  grantsFullPermissions,
  isPermissionEnforced
} from '../../services/api/permissions'
import type {
  PermissionGroup,
  PermissionResource,
  PermissionType,
  StoredPermissions,
  UserPermissions
} from '../../services/api/permissions'

export interface PermissionsMatrixProps {
  // A received map: it may be partial, empty or null. Every resource it leaves out is denied.
  value: StoredPermissions | null | undefined
  // Omit to render the grant read-only. The handler always receives a complete map.
  onChange?: (permissions: UserPermissions) => void
  // Locks every switch while keeping the grant visible. The licence gate does not use it: without
  // the rbac licence full access can still be given, which is what fullAccessOnly offers.
  disabled?: boolean
  // Without the rbac licence the server accepts full access and refuses anything narrower. A
  // switch then stays live only when flipping it leaves the set at full access — turning on the
  // verb that completes it, or an opt-in grant on top of it — and every other switch is greyed.
  fullAccessOnly?: boolean
  /**
   * Editable layout: 3 spreads the grouped permissions across 3 balanced columns (full-width
   * drawers, no vertical scroll on desktop); 1 keeps a single table (compact hosts like OAuth).
   */
  columns?: 1 | 3
  className?: string
}

interface ResourceRow {
  kind: 'resource'
  key: PermissionResource
  resource: PermissionResource
  label: string
  read: boolean
  write: boolean
}

interface GroupHeaderRow {
  kind: 'group'
  key: string
  label: string
}

type MatrixRow = ResourceRow | GroupHeaderRow

const HOVER_OPEN_DELAY_MS = 120
const HOVER_CLOSE_DELAY_MS = 180

/**
 * Splits PERMISSION_GROUPS into 3 contiguous, balanced columns so every column holds roughly the
 * same number of rows (5 + 5 + 5 for the current 15 resources) while keeping group order intact.
 */
function partitionIntoThreeColumns(groups: readonly PermissionGroup[]): PermissionGroup[][] {
  if (groups.length <= 3) return groups.map((group) => [group])
  const weights = groups.map((group) => group.resources.length + 1)
  const total = weights.reduce((sum, weight) => sum + weight, 0)

  let bestSplit: [number, number] = [1, 2]
  let bestMax = Infinity
  let w1 = 0
  for (let i = 1; i <= groups.length - 2; i++) {
    w1 += weights[i - 1]
    let w2 = 0
    for (let j = i + 1; j <= groups.length - 1; j++) {
      w2 += weights[j - 1]
      const w3 = total - w1 - w2
      const peak = Math.max(w1, w2, w3)
      if (peak < bestMax) {
        bestMax = peak
        bestSplit = [i, j]
      }
    }
  }

  const [first, second] = bestSplit
  return [groups.slice(0, first), groups.slice(first, second), groups.slice(second)]
}

export function PermissionsMatrix({
  value,
  onChange,
  className,
  disabled = false,
  fullAccessOnly = false,
  columns: columnCount = 1
}: PermissionsMatrixProps) {
  const { t, i18n } = useLingui()
  const editable = Boolean(onChange)
  const popoverIdPrefix = useId()

  // Controlled popover state: hover previews (with short delays so moving the pointer into the
  // popover keeps it open to scroll/copy endpoints), click/Enter/Space pins and unpins cleanly
  // without rc-trigger's hover+click toggle conflict, Escape closes the popover before any host
  // drawer, and clicking outside dismisses a pinned popover.
  const [hoveredResource, setHoveredResource] = useState<PermissionResource | null>(null)
  const [pinnedResource, setPinnedResource] = useState<PermissionResource | null>(null)
  const openTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const closeTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)

  const activePopover = pinnedResource ?? hoveredResource

  const clearTimers = useCallback(() => {
    if (openTimerRef.current !== null) {
      clearTimeout(openTimerRef.current)
      openTimerRef.current = null
    }
    if (closeTimerRef.current !== null) {
      clearTimeout(closeTimerRef.current)
      closeTimerRef.current = null
    }
  }, [])

  useEffect(() => clearTimers, [clearTimers])

  // Escape closes an open popover first without closing a host FullDrawer; clicking outside the
  // trigger or popover dismisses a pinned popover.
  useEffect(() => {
    if (!activePopover) return

    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return
      event.stopPropagation()
      clearTimers()
      setPinnedResource(null)
      setHoveredResource(null)
    }

    const onMouseDown = (event: MouseEvent) => {
      if (!pinnedResource) return
      const target = event.target as HTMLElement | null
      if (!target) return
      if (target.closest('.ant-popover') || target.closest('[data-permission-detail-trigger]')) {
        return
      }
      clearTimers()
      setPinnedResource(null)
      setHoveredResource(null)
    }

    // Capture phase ensures Escape is handled before rc-drawer's bubble/window Escape listener.
    window.addEventListener('keydown', onKeyDown, true)
    document.addEventListener('mousedown', onMouseDown)
    return () => {
      window.removeEventListener('keydown', onKeyDown, true)
      document.removeEventListener('mousedown', onMouseDown)
    }
  }, [activePopover, pinnedResource, clearTimers])

  const scheduleHoverOpen = (resource: PermissionResource) => {
    clearTimers()
    if (pinnedResource !== null) return
    openTimerRef.current = setTimeout(() => {
      setHoveredResource(resource)
      openTimerRef.current = null
    }, HOVER_OPEN_DELAY_MS)
  }

  const cancelHoverClose = () => {
    if (closeTimerRef.current !== null) {
      clearTimeout(closeTimerRef.current)
      closeTimerRef.current = null
    }
  }

  const scheduleHoverClose = () => {
    if (openTimerRef.current !== null) {
      clearTimeout(openTimerRef.current)
      openTimerRef.current = null
    }
    if (pinnedResource !== null) return
    cancelHoverClose()
    closeTimerRef.current = setTimeout(() => {
      setHoveredResource(null)
      closeTimerRef.current = null
    }, HOVER_CLOSE_DELAY_MS)
  }

  const togglePin = (resource: PermissionResource) => {
    clearTimers()
    if (pinnedResource === resource) {
      setPinnedResource(null)
      setHoveredResource(null)
    } else {
      setPinnedResource(resource)
      setHoveredResource(null)
    }
  }

  const resourceLabel = (resource: PermissionResource) =>
    i18n._(PERMISSION_RESOURCE_LABELS[resource])

  const buildResourceRow = (resource: PermissionResource): ResourceRow => {
    const granted = value?.[resource] ?? { read: false, write: false }
    return {
      kind: 'resource',
      key: resource,
      resource,
      label: resourceLabel(resource),
      read: granted.read || (editable && !isPermissionEnforced(resource, 'read')),
      write: granted.write || (editable && !isPermissionEnforced(resource, 'write'))
    }
  }

  const buildGroupRows = (groups: readonly PermissionGroup[]): MatrixRow[] =>
    groups.flatMap<MatrixRow>((group) => [
      { kind: 'group', key: `group:${group.key}`, label: i18n._(group.label) },
      ...group.resources.map(buildResourceRow)
    ])

  // The set a flip would produce, normalised to all 15 resources with explicit booleans and
  // unenforced verbs granted. Shared by onChange and by the full-access test so a greyed switch
  // is always one whose flip would be refused.
  const flipped = (
    resource: PermissionResource,
    type: PermissionType,
    checked: boolean
  ): UserPermissions => {
    const next = completePermissions(value)
    next[resource] = { ...next[resource], [type]: checked }
    return completePermissions(next)
  }

  const setPermission = (resource: PermissionResource, type: PermissionType, checked: boolean) => {
    if (!onChange) return
    onChange(flipped(resource, type, checked))
  }

  const renderSwitch = (type: PermissionType, record: ResourceRow) => {
    const checked = type === 'read' ? record.read : record.write
    const narrows =
      fullAccessOnly && !grantsFullPermissions(flipped(record.resource, type, !checked))
    const control = (
      <Switch
        checked={checked}
        disabled={disabled || narrows || !isPermissionEnforced(record.resource, type)}
        onChange={(next) => setPermission(record.resource, type, next)}
        size="small"
      />
    )

    if (isPermissionEnforced(record.resource, type)) {
      return control
    }

    return (
      <Tooltip
        title={t`This permission is not enforced yet, so it is always granted. It cannot be turned off.`}
      >
        {/* A disabled control gets no hover events, so the span hosts the tooltip trigger. */}
        <span className="inline-block">{control}</span>
      </Tooltip>
    )
  }

  const renderTag = (type: PermissionType, granted: boolean) => (
    <Tag color={granted ? 'green' : 'red'}>
      {granted ? (type === 'read' ? t`Read` : t`Write`) : t`No`}
    </Tag>
  )

  const popoverPlacement =
    columnCount === 1 ||
    (typeof window !== 'undefined' &&
      typeof window.matchMedia === 'function' &&
      window.matchMedia('(max-width: 639px)').matches)
      ? 'bottomLeft'
      : 'right'

  // Editable rows open their endpoint catalogue in a controlled Popover on hover (preview) or
  // click/Enter/Space (pinned). The popover is capped in height, keyboard-scrollable (tabIndex=0)
  // and flips inside the viewport so long lists (Contacts, Broadcasts) stay readable and selectable.
  const renderResourceButton = (record: ResourceRow) => {
    const { label, resource } = record
    const isOpen = activePopover === resource
    const isPinned = pinnedResource === resource
    const popoverId = `${popoverIdPrefix}-${resource}`

    return (
      <Popover
        trigger={[]}
        open={isOpen}
        placement={popoverPlacement}
        title={<span className="text-sm font-semibold text-ink">{label}</span>}
        content={
          <div
            id={popoverId}
            tabIndex={0}
            onMouseEnter={cancelHoverClose}
            onMouseLeave={scheduleHoverClose}
            className="max-h-[min(65vh,520px)] w-[440px] max-w-[calc(100vw-2rem)] overflow-y-auto pr-1"
          >
            <PermissionDetailsContent descriptor={PERMISSION_DESCRIPTORS[resource]} />
          </div>
        }
      >
        <button
          type="button"
          data-unreset
          data-permission-detail-trigger
          aria-expanded={isOpen}
          aria-haspopup="dialog"
          aria-controls={isOpen ? popoverId : undefined}
          aria-label={t`Endpoints gated by ${label}`}
          onMouseEnter={() => scheduleHoverOpen(resource)}
          onMouseLeave={scheduleHoverClose}
          onClick={() => togglePin(resource)}
          className={`group inline-flex w-full cursor-pointer items-center gap-1.5 rounded-sm border-0 bg-transparent px-1 py-0.5 text-left text-sm ${
            isPinned ? 'font-medium text-primary-700' : 'text-ink hover:text-primary-700'
          }`}
        >
          <span>{label}</span>
          <Info
            size={12}
            aria-hidden="true"
            className={
              isPinned
                ? 'shrink-0 text-primary-500'
                : 'shrink-0 text-ink-4 group-hover:text-primary-500'
            }
          />
        </button>
      </Popover>
    )
  }

  const columns: ColumnsType<MatrixRow> = editable
    ? [
        {
          title: t`Resource`,
          key: 'resource',
          onCell: (row) => (row.kind === 'group' ? { colSpan: 3 } : {}),
          render: (_, row) =>
            row.kind === 'group' ? (
              <span className="text-overline font-semibold uppercase tracking-wider text-ink-3">
                {row.label}
              </span>
            ) : (
              renderResourceButton(row)
            )
        },
        {
          title: t`Read`,
          key: 'read',
          width: 68,
          align: 'center',
          onCell: (row) => (row.kind === 'group' ? { colSpan: 0 } : {}),
          render: (_, row) => (row.kind === 'resource' ? renderSwitch('read', row) : null)
        },
        {
          title: t`Write`,
          key: 'write',
          width: 68,
          align: 'center',
          onCell: (row) => (row.kind === 'group' ? { colSpan: 0 } : {}),
          render: (_, row) => (row.kind === 'resource' ? renderSwitch('write', row) : null)
        }
      ]
    : [
        {
          dataIndex: 'label',
          key: 'resource',
          width: 120
        },
        {
          key: 'read',
          width: 60,
          render: (_, row) => (row.kind === 'resource' ? renderTag('read', row.read) : null)
        },
        {
          key: 'write',
          width: 60,
          render: (_, row) => (row.kind === 'resource' ? renderTag('write', row.write) : null)
        }
      ]

  // Read-only mode (the compact hover Popover on the Team page) stays flat with no group headers,
  // no buttons, no nested Popovers, and never forces unenforced verbs to true.
  if (!editable) {
    const flatRows = [...ALL_PERMISSION_RESOURCES, ...OPT_IN_PERMISSION_RESOURCES].map(
      buildResourceRow
    )
    return (
      <Table
        dataSource={flatRows}
        columns={columns}
        pagination={false}
        showHeader={false}
        size="small"
        className={className ?? 'min-w-64'}
      />
    )
  }

  const renderEditableTable = (
    groups: readonly PermissionGroup[],
    key?: string,
    extraClassName?: string
  ) => (
    <div
      key={key}
      className={`overflow-hidden rounded-md border border-line bg-surface ${extraClassName ?? ''}`}
    >
      <Table
        dataSource={buildGroupRows(groups)}
        columns={columns}
        pagination={false}
        showHeader
        size="small"
        rowClassName={(row) => (row.kind === 'group' ? 'app-permissions-group-row' : '')}
      />
    </div>
  )

  if (columnCount === 3) {
    const columnGroups = partitionIntoThreeColumns(PERMISSION_GROUPS)
    return (
      <div
        data-permissions-columns="3"
        className={`grid grid-cols-1 items-start gap-4 md:grid-cols-2 lg:grid-cols-3 ${className ?? ''}`}
      >
        {columnGroups.map((groups) =>
          renderEditableTable(
            groups,
            groups.map((group) => group.key).join('-')
          )
        )}
      </div>
    )
  }

  return renderEditableTable(PERMISSION_GROUPS, undefined, className)
}
