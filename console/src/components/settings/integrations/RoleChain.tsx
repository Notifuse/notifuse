import { useState } from 'react'
import { Alert, App, Button, Dropdown, InputNumber, Popconfirm, Select, Tooltip } from 'antd'
import { GripVertical, Plus, Trash2 } from 'lucide-react'
import { useLingui } from '@lingui/react/macro'
import { DndContext, KeyboardSensor, PointerSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, arrayMove, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { useLicense } from '../../../hooks/useLicense'
import { useSendingStatus } from '../../../hooks/useSendingStatus'
import type { EmailRole } from '../../../lib/emailRoles'
import type { IntegrationSendingStatus } from '../../../services/api/sending_status'
import type { Workspace } from '../../../services/api/types'
import { workspaceService } from '../../../services/api/workspace'
import { emailProviders } from '../../integrations/EmailProviders'
import { FillBar, LeaveGuard, Panel, useNumberFormat } from '../../layout'
import type { EmailIntegration } from './EmailProviderCard'
import { ProviderState } from './ProviderState'
import { MAX_BACKUPS, chainSettings, missingSenders, roleChain, usableIntegrations } from './sendChain'
import { refusalMessage } from './useIntegrationActions'

interface Caps {
  cap_24h: number
  cap_month: number
}

const capsOf = (integration: EmailIntegration): Caps => ({
  cap_24h: integration.sending?.cap_24h ?? 0,
  cap_month: integration.sending?.cap_month ?? 0
})

/** What was saved from a box, over the workspace it was saved on. */
interface Saved {
  over: Workspace
  ids?: string[]
  caps: Record<string, Partial<Caps>>
}

// One grid for the whole box, so the columns of every row line up: grip, rank, provider, the two
// caps, state, remove. Narrow, the state and the caps go under the provider.
const GRID =
  'grid grid-cols-[14px_20px_minmax(0,1fr)_132px_132px_minmax(104px,auto)_24px] gap-x-3 @max-[760px]:grid-cols-[14px_20px_minmax(0,1fr)_minmax(0,1fr)_24px]'
const ROW = 'col-span-full grid grid-cols-subgrid items-start border-t border-line-soft py-2.5'
/** The name of a cap beside its field, which the column heading replaces when there is room for it. */
const COLUMN_LABEL = '@min-[760px]:sr-only'

export interface RoleChainProps {
  workspace: Workspace
  role: EmailRole
  isOwner: boolean
  /** Saves these settings and keeps the others. */
  onSaveSettings: (settings: Partial<Workspace['settings']>) => Promise<void>
  /** Reads the workspace again. */
  onSaved: () => Promise<void>
}

/**
 * The providers of one kind of email in the order they are tried, each with its caps and what it has
 * sent, edited in place. Nothing applies before Save.
 */
export function RoleChain({ workspace, role, isOwner, onSaveSettings, onSaved }: RoleChainProps) {
  const { t } = useLingui()
  const { message } = App.useApp()
  const { data: sending } = useSendingStatus(workspace.id)
  const locked = !useLicense().has('fallback')
  const usable = usableIntegrations(workspace)
  // What was saved from here, as long as the workspace shown was read before.
  const [saved, setSaved] = useState<Saved | null>(null)
  const { ids: savedIds, caps: savedCaps }: Omit<Saved, 'over'> = saved?.over === workspace ? saved : { caps: {} }
  const stored = savedIds ?? roleChain(workspace, role).map((integration) => integration.id)
  const storedOrder = stored.join()
  // The order being edited, and the one it was made from.
  const [draft, setDraft] = useState<{ from: string; ids: string[] } | null>(null)
  // Only the caps edited here: the others stay as saved, here and on the server.
  const [caps, setCaps] = useState<Record<string, Partial<Caps>>>({})
  const [saving, setSaving] = useState(false)
  const [partlySaved, setPartlySaved] = useState(false)
  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 4 } }),
    useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates })
  )

  // An order changed elsewhere on the page, such as from the menu of a provider, drops the one being
  // edited rather than be undone by the next save.
  if (draft && draft.from !== storedOrder) {
    setDraft(null)
    setCaps((current) => Object.fromEntries(Object.entries(current).filter(([id]) => stored.includes(id))))
  }

  const chain = (draft?.from === storedOrder ? draft.ids : stored).flatMap(
    (id) => usable.find((integration) => integration.id === id) ?? []
  )
  const ids = chain.map((integration) => integration.id)
  // Without the licence, no backup is added: one that was not saved in this chain can only be the main.
  const setIds = (next: string[]) =>
    setDraft({ from: storedOrder, ids: locked ? next.filter((id, index) => index === 0 || stored.includes(id)) : next })
  const main = chain.at(0)
  const editable = isOwner && !saving

  const storedCaps = (integration: EmailIntegration): Caps => ({ ...capsOf(integration), ...savedCaps[integration.id] })
  const capsFor = (integration: EmailIntegration): Caps => ({ ...storedCaps(integration), ...caps[integration.id] })
  const lacking = (integration: EmailIntegration) =>
    !main || integration.id === main.id ? [] : missingSenders(main, integration)
  // The order as it is being edited: the first provider able to take an email sends.
  const senderId = chain.find((integration) => !sending?.integrations[integration.id]?.stopped)?.id

  const orderChanged = ids.join() !== storedOrder
  const changedCaps = chain.flatMap((integration) => {
    const before = storedCaps(integration)
    const { cap_24h, cap_month } = capsFor(integration)
    const changes: Partial<Caps> = {
      ...(cap_24h !== before.cap_24h ? { cap_24h } : {}),
      ...(cap_month !== before.cap_month ? { cap_month } : {})
    }
    return Object.keys(changes).length > 0 ? [{ integration, sending: changes }] : []
  })
  const dirty = orderChanged || changedCaps.length > 0
  const invalid = !main || chain.some((integration) => lacking(integration).length > 0)
  // The rest was given up, without Cancel.
  if (partlySaved && !dirty) setPartlySaved(false)

  const other = roleChain(workspace, role === 'marketing' ? 'transactional' : 'marketing')
  // A cap counts every email of the provider: reached by marketing, it holds the transactional ones
  // too. Said with the transactional emails, and with the marketing ones while such a cap is edited.
  const holdsTransactional = (integration: EmailIntegration) => {
    const { cap_24h, cap_month } = capsFor(integration)
    return (
      (cap_24h > 0 || cap_month > 0) &&
      other.some((candidate) => candidate.id === integration.id) &&
      (role === 'transactional' || changedCaps.some((change) => change.integration.id === integration.id))
    )
  }
  const shared = chain.filter(holdsTransactional).map((integration) => integration.name).join(', ')

  const candidates = usable.filter((integration) => !ids.includes(integration.id))

  /** Puts a provider at a place of the chain. One already in it trades places with the one there. */
  const choose = (index: number, id: string) => {
    const from = ids.indexOf(id)
    const next = [...ids]
    if (from >= 0) next[from] = ids[index]
    next[index] = id
    setIds(next)
  }

  const move = ({ active, over }: DragEndEvent) => {
    if (!over || active.id === over.id) return
    const from = ids.indexOf(String(active.id))
    const to = ids.indexOf(String(over.id))
    if (from >= 0 && to >= 0) setIds(arrayMove(ids, from, to))
  }

  const editCap = (integration: EmailIntegration, key: keyof Caps, value: number) => {
    const edited = { ...caps[integration.id], [key]: value }
    // Back to what is saved, it is no longer an edit: one saved elsewhere then shows here.
    if (value === storedCaps(integration)[key]) delete edited[key]
    setCaps({ ...caps, [integration.id]: edited })
  }

  const discard = () => {
    setDraft(null)
    setCaps({})
    setPartlySaved(false)
  }

  const save = async () => {
    setSaving(true)
    setPartlySaved(false)
    let capsSaved = false
    let kept: Saved = { over: workspace, ids: savedIds, caps: savedCaps }
    try {
      // The caps first: a new backup never sends without the one it was given.
      for (const { integration, sending } of changedCaps) {
        await workspaceService.updateIntegration({
          workspace_id: workspace.id,
          integration_id: integration.id,
          name: integration.name,
          sending
        })
        kept = { ...kept, caps: { ...kept.caps, [integration.id]: { ...kept.caps[integration.id], ...sending } } }
        setSaved(kept)
        capsSaved = true
      }
      if (orderChanged) {
        await onSaveSettings(chainSettings(role, ids))
        setSaved({ ...kept, ids })
      }
      discard()
      message.success(t`Changes saved`)
    } catch (error) {
      console.error('Failed to save who sends what', error)
      message.error(refusalMessage(error) ?? t`Failed to save the changes`)
      setPartlySaved(capsSaved)
    }
    // Also after a failure: part of it may be saved. Saving again waits for what is saved now.
    try {
      await onSaved()
    } catch (error) {
      console.error('Failed to read the workspace again', error)
    }
    setSaving(false)
  }

  const title = role === 'marketing' ? t`Marketing emails` : t`Transactional emails`
  const help = role === 'marketing' ? t`Broadcasts and automation emails` : t`Notifications and subscription confirmations`

  return (
    <Panel>
      <div role="group" aria-label={title} data-email-role={role} className="@container">
        <div className="text-sm font-medium text-ink">{title}</div>
        <div className="text-xs text-ink-3">{help}</div>

        {partlySaved ? (
          <div className="pt-3">
            <Alert type="warning" showIcon title={t`Some caps are saved and already apply. Your other changes are not.`} />
          </div>
        ) : null}

        {main ? (
            <div className={`${GRID} mt-2.5`}>
              <div
                aria-hidden="true"
                className="col-span-full grid grid-cols-subgrid pb-1.5 text-xs text-ink-3 @max-[760px]:hidden"
              >
                <span className="col-start-3">{t`Provider`}</span>
                <span>{t`Cap per 24 hours`}</span>
                <span>{t`Cap per month`}</span>
              </div>
              <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={move}>
                <SortableContext items={ids} strategy={verticalListSortingStrategy}>
                  {chain.map((integration, index) => (
                    <ChainRow
                      key={integration.id}
                      role={role}
                      integration={integration}
                      index={index}
                      movable={editable && chain.length > 1}
                      editable={editable}
                      locked={locked}
                      choices={index > 0 && locked ? usable.filter(({ id }) => stored.includes(id)) : usable}
                      missing={lacking(integration)}
                      mainName={main.name}
                      caps={capsFor(integration)}
                      storedCaps={storedCaps(integration)}
                      loaded={!!sending}
                      status={sending?.integrations[integration.id]}
                      sends={integration.id === senderId}
                      timezone={workspace.settings.timezone}
                      onChoose={(id) => choose(index, id)}
                      onCap={(key, value) => editCap(integration, key, value)}
                      onRemove={() => setIds(ids.filter((id) => id !== integration.id))}
                    />
                  ))}
                </SortableContext>
              </DndContext>
            </div>
        ) : (
          <div className="mt-2.5 max-w-[420px] border-t border-line-soft pt-3">
            <Select<string>
              id={`email-role-${role}`}
              aria-label={title}
              style={{ width: '100%' }}
              placeholder={t`Not set`}
              status="warning"
              options={usable.map(({ id, name }) => ({ value: id, label: name }))}
              disabled={!editable || usable.length === 0}
              onChange={(id) => setIds([id])}
              notFoundContent={t`No email provider yet`}
            />
          </div>
        )}

        {shared ? (
          <div className="pb-3">
            <Alert
              type="warning"
              showIcon
              title={
                role === 'marketing'
                  ? t`Transactional emails also count toward the caps of: ${shared}. Once a cap is reached, they leave through their next provider, or wait if they have none.`
                  : t`Marketing emails also count toward the caps of: ${shared}. Once a cap is reached, transactional emails leave through their next provider, or wait if they have none.`
              }
            />
          </div>
        ) : null}

        {isOwner && ((main && chain.length <= MAX_BACKUPS) || dirty) ? (
          <div className="flex min-h-8 flex-wrap items-center justify-between gap-2 border-t border-line-soft pt-3">
            {main && chain.length <= MAX_BACKUPS ? (
              <Tooltip title={candidates.length === 0 && !locked ? t`Add another provider below first` : undefined}>
                <span className="inline-flex">
                  <Dropdown
                    trigger={['click']}
                    disabled={locked || saving || candidates.length === 0}
                    menu={{
                      items: candidates.map((integration) => ({
                        key: integration.id,
                        icon: providerLogo(integration),
                        label: integration.name,
                        onClick: () => setIds([...ids, integration.id])
                      }))
                    }}
                  >
                    <Button type="dashed" icon={<Plus size={14} aria-hidden="true" />}>
                      {t`Add a backup`}
                    </Button>
                  </Dropdown>
                </span>
              </Tooltip>
            ) : (
              <span />
            )}
            {dirty ? (
              <div className="flex items-center gap-2">
                <span role="status" className="mr-1 text-xs text-ink-3">{t`Unsaved changes`}</span>
                <Button onClick={discard} disabled={saving}>{t`Cancel`}</Button>
                <Button type="primary" loading={saving} disabled={invalid} onClick={save}>
                  {t`Save`}
                </Button>
              </div>
            ) : null}
          </div>
        ) : null}
      </div>
      <LeaveGuard
        active={dirty && !saving}
        warning={
          role === 'marketing'
            ? t`Your changes to who sends marketing emails will be lost.`
            : t`Your changes to who sends transactional emails will be lost.`
        }
      />
    </Panel>
  )
}

const providerLogo = (integration: EmailIntegration) =>
  emailProviders.find((provider) => provider.kind === integration.email_provider.kind)?.getIcon('', 14)

interface ChainRowProps {
  role: EmailRole
  integration: EmailIntegration
  index: number
  movable: boolean
  editable: boolean
  locked: boolean
  choices: EmailIntegration[]
  /** The sender addresses of the main provider it does not have. */
  missing: string[]
  mainName: string
  caps: Caps
  storedCaps: Caps
  /** What the providers sent has been read. */
  loaded: boolean
  status?: IntegrationSendingStatus
  sends: boolean
  timezone?: string
  onChoose: (id: string) => void
  onCap: (key: keyof Caps, value: number) => void
  onRemove: () => void
}

function ChainRow({
  role, integration, index, movable, editable, locked, choices, missing, mainName, caps, storedCaps,
  loaded, status, sends, timezone, onChoose, onCap, onRemove
}: ChainRowProps) {
  const { t } = useLingui()
  const { attributes, listeners, setNodeRef, setActivatorNodeRef, transform, transition, isDragging } = useSortable({
    id: integration.id,
    disabled: !movable
  })
  const name = integration.name
  const senders = missing.join(', ')
  const roleName = role === 'marketing' ? t`Marketing emails` : t`Transactional emails`
  return (
    <div
      ref={setNodeRef}
      data-chain-provider={integration.id}
      style={{ transform: CSS.Translate.toString(transform), transition }}
      className={`${ROW} bg-surface ${isDragging ? 'relative z-10 shadow-card' : ''}`}
    >
      {movable ? (
        <span className="col-start-1 mt-2.5 flex">
          <button
            ref={setActivatorNodeRef}
            type="button"
            {...attributes}
            {...listeners}
            aria-label={t`Move ${name}`}
            className="flex cursor-grab touch-none border-0 bg-transparent p-0 active:cursor-grabbing"
          >
            <GripVertical size={14} aria-hidden="true" className="text-ink-4 hover:text-ink-2" />
          </button>
        </span>
      ) : null}
      <span className="col-start-2 mt-1.5 flex size-5 items-center justify-center rounded-md bg-fill text-xs font-semibold text-ink-2 tabular-nums">
        {index + 1}
      </span>
      <div className="col-start-3 min-w-0 @max-[760px]:col-span-2">
        <Select<string>
          id={index === 0 ? `email-role-${role}` : undefined}
          aria-label={index === 0 ? roleName : t`Backup ${index}`}
          style={{ width: '100%' }}
          value={integration.id}
          options={choices.map((choice) => ({ value: choice.id, label: choice.name }))}
          disabled={!editable}
          onChange={onChoose}
        />
        {senders ? (
          <p data-unreset className="m-0 mt-1 text-xs text-danger-fg">
            {t`Add these senders of ${mainName} to it first: ${senders}`}
          </p>
        ) : (
          <p data-unreset className="m-0 mt-1 text-xs text-ink-3">
            {index === 0
              ? t`Main provider`
              : index === 1
                ? t`Takes over when the provider above can't send`
                : t`Takes over when the providers above can't send`}
          </p>
        )}
      </div>
      <div className="col-start-4 @max-[760px]:col-start-3 @max-[760px]:row-start-3 @max-[760px]:mt-2">
        <CapField
          label={t`Cap per 24 hours`}
          value={caps.cap_24h}
          saved={storedCaps.cap_24h}
          used={status?.sent_24h}
          disabled={!editable}
          locked={locked}
          onChange={(value) => onCap('cap_24h', value ?? 0)}
        />
      </div>
      <div className="col-start-5 @max-[760px]:col-start-4 @max-[760px]:row-start-3 @max-[760px]:mt-2">
        <CapField
          label={t`Cap per month`}
          value={caps.cap_month}
          saved={storedCaps.cap_month}
          used={status?.sent_month}
          disabled={!editable}
          locked={locked}
          onChange={(value) => onCap('cap_month', value ?? 0)}
        />
      </div>
      <span className="col-start-6 mt-1.5 flex @max-[760px]:col-span-2 @max-[760px]:col-start-3 @max-[760px]:row-start-2">
        {loaded ? (
          <ProviderState
            status={status}
            timezone={timezone}
            ready={sends ? { label: t`Sending`, tone: 'success' } : { label: t`Standby`, tone: 'neutral' }}
          />
        ) : null}
      </span>
      {index > 0 ? (
        <span className="col-start-7 mt-1 @max-[760px]:col-start-5 @max-[760px]:row-start-1">
          <Popconfirm
            title={t`Remove ${name} from the backups?`}
            description={t`Nothing changes until you save.`}
            okText={t`Remove`}
            cancelText={t`Cancel`}
            okButtonProps={{ danger: true }}
            placement="topRight"
            disabled={!editable}
            onConfirm={onRemove}
          >
            <Button
              type="text"
              size="small"
              aria-label={t`Remove ${name}`}
              disabled={!editable}
              icon={<Trash2 size={14} aria-hidden="true" />}
            />
          </Popconfirm>
        </span>
      ) : null}
    </div>
  )
}

interface CapFieldProps {
  label: string
  /** 0 is no cap. */
  value: number
  saved: number
  /** What the provider sent in the period; absent until it is read. */
  used?: number
  disabled: boolean
  /** Without the licence a cap can only be lowered or removed. */
  locked: boolean
  onChange: (value: number | null) => void
}

// Nothing typed, or 0, is no cap, and an empty field: the field would bring a 0 up to its minimum, 1.
const parseCap = (text: string | undefined): number => {
  const value = Number((text ?? '').replace(/\D/g, ''))
  return (value === 0 ? '' : value) as number
}

function CapField({ label, value, saved, used, disabled, locked, onChange }: CapFieldProps) {
  const { t } = useLingui()
  const { int } = useNumberFormat()
  const sent = used === undefined ? undefined : int(used)
  const cap = int(value)
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-1.5">
      <label className="flex flex-col gap-1.5 text-xs text-ink-3">
        {/* Wide, the column says it. */}
        <span className={COLUMN_LABEL}>{label}</span>
        <InputNumber<number>
          style={{ width: '100%' }}
          min={1}
          max={locked ? saved || undefined : undefined}
          precision={0}
          value={value || null}
          placeholder={t`No cap`}
          disabled={disabled || (locked && saved === 0)}
          formatter={(raw, { userTyping, input }) => (userTyping ? input : raw ? int(Number(raw)) : '')}
          parser={parseCap}
          onChange={onChange}
        />
      </label>
      {sent === undefined ? null : (
        <div className="flex flex-col gap-1">
          <span className="text-xs whitespace-nowrap text-ink-3 tabular-nums">
            {value > 0 ? t`${sent} of ${cap}` : t`${sent} sent`}
          </span>
          {value > 0 ? <FillBar ratio={(used ?? 0) / value} className="w-full" /> : null}
        </div>
      )}
    </div>
  )
}
