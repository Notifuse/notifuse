import { useState, type ReactNode } from 'react'
import { Alert, App, Button, Dropdown, InputNumber, Tooltip } from 'antd'
import { GripVertical, Plus, Trash2 } from 'lucide-react'
import { useLingui } from '@lingui/react/macro'
import { DndContext, KeyboardSensor, PointerSensor, closestCenter, useSensor, useSensors, type DragEndEvent } from '@dnd-kit/core'
import { SortableContext, arrayMove, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable'
import { CSS } from '@dnd-kit/utilities'
import { useLicense } from '../../../hooks/useLicense'
import { useSendingStatus } from '../../../hooks/useSendingStatus'
import type { EmailRole } from '../../../lib/emailRoles'
import type { Workspace } from '../../../services/api/types'
import { workspaceService } from '../../../services/api/workspace'
import { emailProviders } from '../../integrations/EmailProviders'
import { FillBar, SidePanel, useNumberFormat } from '../../layout'
import { LicenceGateNotice } from '../../license/LicenceGateNotice'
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

export interface FallbackPanelProps {
  workspace: Workspace
  role: EmailRole
  isOwner: boolean
  onClose: () => void
  /** Saves these settings and keeps the others. */
  onSaveSettings: (settings: Partial<Workspace['settings']>) => Promise<void>
  onSaved: () => Promise<void>
}

/**
 * The providers of one kind of email in the order they are tried, each with its caps and what it has
 * sent. Mounted while open: it starts from the saved order.
 */
export function FallbackPanel({ workspace, role, isOwner, onClose, onSaveSettings, onSaved }: FallbackPanelProps) {
  const { t } = useLingui()
  const { message, modal } = App.useApp()
  const { data: sending } = useSendingStatus(workspace.id)
  const locked = !useLicense().has('fallback')
  // What is saved, read again after each save: a save that stopped halfway leaves only the rest to do.
  const stored = roleChain(workspace, role).map((integration) => integration.id)
  const [ids, setIds] = useState(stored)
  const usable = usableIntegrations(workspace)
  const chain = ids.flatMap((id) => roleChain(workspace, role).concat(usable).find((integration) => integration.id === id) ?? [])
  // Only the caps edited here: the others stay as saved, here and on the server.
  const [caps, setCaps] = useState<Record<string, Partial<Caps>>>({})
  // The caps saved from here, in case the workspace could not be read again since.
  const [saved, setSaved] = useState<Record<string, Partial<Caps>>>({})
  const savedCaps = (integration: EmailIntegration): Caps => ({ ...capsOf(integration), ...saved[integration.id] })
  const [saving, setSaving] = useState(false)
  const [partlySaved, setPartlySaved] = useState(false)
  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 4 } }),
    useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates })
  )

  const main = chain[0]
  const capsFor = (integration: EmailIntegration): Caps => ({ ...savedCaps(integration), ...caps[integration.id] })
  const lacking = (integration: EmailIntegration) =>
    integration.id === main.id ? [] : missingSenders(main, integration)
  // The order as it is being edited: the first provider able to take an email sends.
  const senderId = chain.find((integration) => !sending?.integrations[integration.id]?.stopped)?.id

  const other = roleChain(workspace, role === 'marketing' ? 'transactional' : 'marketing')
  // A cap counts every email of the provider: reached by marketing, it holds the transactional ones too.
  const holdsTransactional = chain.filter((integration) => {
    const { cap_24h, cap_month } = capsFor(integration)
    return (
      (cap_24h > 0 || cap_month > 0) &&
      other.some((candidate) => candidate.id === integration.id)
    )
  })

  const candidates = usable.filter((integration) => !ids.includes(integration.id))

  const orderChanged = ids.join() !== stored.join()
  const changedCaps = chain.flatMap((integration) => {
    const before = savedCaps(integration)
    const { cap_24h, cap_month } = capsFor(integration)
    const sending: Partial<Caps> = {
      ...(cap_24h !== before.cap_24h ? { cap_24h } : {}),
      ...(cap_month !== before.cap_month ? { cap_month } : {})
    }
    return Object.keys(sending).length > 0 ? [{ integration, sending }] : []
  })
  const dirty = orderChanged || changedCaps.length > 0
  const invalid = chain.some((integration) => lacking(integration).length > 0)

  const move = ({ active, over }: DragEndEvent) => {
    if (!over || active.id === over.id) return
    setIds((current) => {
      const from = current.indexOf(String(active.id))
      const to = current.indexOf(String(over.id))
      return from < 0 || to < 0 ? current : arrayMove(current, from, to)
    })
  }

  const save = async () => {
    setSaving(true)
    setPartlySaved(false)
    let capsSaved = false
    try {
      // The caps first: a new backup never sends without the one it was given.
      for (const { integration, sending } of changedCaps) {
        await workspaceService.updateIntegration({
          workspace_id: workspace.id,
          integration_id: integration.id,
          name: integration.name,
          sending
        })
        setSaved((current) => ({ ...current, [integration.id]: { ...current[integration.id], ...sending } }))
        capsSaved = true
      }
      if (orderChanged) await onSaveSettings(chainSettings(role, ids))
      message.success(t`Fallback saved`)
      onClose()
    } catch (error) {
      console.error('Failed to save the fallback', error)
      message.error(refusalMessage(error) ?? t`Failed to save the fallback`)
      setPartlySaved(capsSaved)
    }
    // Also after a failure: part of it may be saved. Saving again waits for what is saved now.
    await onSaved().catch((error: unknown) => console.error('Failed to read the workspace again', error))
    setSaving(false)
  }

  const requestClose = () => {
    if (!dirty) return onClose()
    modal.confirm({
      title: t`Close without saving?`,
      content: partlySaved ? t`The saved caps stay. Your other changes will be lost.` : t`Your changes will be lost.`,
      okText: t`Close`,
      cancelText: t`Keep editing`,
      okButtonProps: { danger: true },
      onOk: onClose
    })
  }

  return (
    <SidePanel
      open
      onClose={requestClose}
      copyLink={false}
      title={role === 'marketing' ? t`Fallback for marketing emails` : t`Fallback for transactional emails`}
      footer={
        <>
          <Button onClick={requestClose}>{t`Cancel`}</Button>
          <Button type="primary" loading={saving} disabled={!isOwner || !dirty || invalid} onClick={save}>
            {t`Save`}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-3">
        <LicenceGateNotice feature="fallback" className="" />
        {partlySaved ? (
          <Alert type="warning" showIcon title={t`Some caps are saved and already apply. Your other changes are not.`} />
        ) : null}
        <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={move}>
          <SortableContext items={chain.map((integration) => integration.id)} strategy={verticalListSortingStrategy}>
            {chain.map((integration, index) => {
              const status = sending?.integrations[integration.id]
              const missing = lacking(integration).join(', ')
              const mainName = main.name
              const saved = capsOf(integration)
              const edited = capsFor(integration)
              const change = (key: keyof Caps) => (value: number | null) =>
                setCaps((current) => ({ ...current, [integration.id]: { ...current[integration.id], [key]: value ?? 0 } }))
              return (
                <ChainCard
                  key={integration.id}
                  integration={integration}
                  rank={index + 1}
                  movable={isOwner && chain.length > 1}
                  state={
                    sending ? (
                      <ProviderState
                        status={status}
                        timezone={workspace.settings.timezone}
                        ready={
                          integration.id === senderId
                            ? { label: t`Sending`, tone: 'success' }
                            : { label: t`Standby`, tone: 'neutral' }
                        }
                      />
                    ) : null
                  }
                  onRemove={
                    isOwner && index > 0
                      ? () => setIds((current) => current.filter((id) => id !== integration.id))
                      : undefined
                  }
                >
                  {missing ? (
                    <p data-unreset className="m-0 border-t border-line-soft px-3 py-2 text-sm text-danger-fg">
                      {t`Add these senders of ${mainName} to it first: ${missing}`}
                    </p>
                  ) : null}
                  <div className="flex gap-4 border-t border-line-soft px-3 py-3">
                    <CapField
                      label={t`Cap per 24 hours`}
                      value={edited.cap_24h}
                      saved={saved.cap_24h}
                      used={status?.sent_24h}
                      disabled={!isOwner}
                      locked={locked}
                      onChange={change('cap_24h')}
                    />
                    <CapField
                      label={t`Cap per month`}
                      value={edited.cap_month}
                      saved={saved.cap_month}
                      used={status?.sent_month}
                      disabled={!isOwner}
                      locked={locked}
                      onChange={change('cap_month')}
                    />
                  </div>
                </ChainCard>
              )
            })}
          </SortableContext>
        </DndContext>

        {isOwner && chain.length <= MAX_BACKUPS ? (
          <Dropdown
            trigger={['click']}
            disabled={locked || candidates.length === 0}
            menu={{
              items: candidates.map((integration) => ({
                key: integration.id,
                icon: providerLogo(integration),
                label: integration.name,
                onClick: () => setIds((current) => [...current, integration.id])
              }))
            }}
          >
            <Button type="dashed" block icon={<Plus size={14} aria-hidden="true" />}>
              {candidates.length === 0 ? t`No other provider to add` : t`Add a backup`}
            </Button>
          </Dropdown>
        ) : null}

        {holdsTransactional.map(({ id, name }) => (
          <Alert
            key={id}
            type="warning"
            showIcon
            title={
              role === 'marketing'
                ? t`${name} also sends transactional emails, which count toward its cap. Once it is reached, they leave through their next provider, or wait if they have none.`
                : t`${name} also sends marketing emails, which count toward its cap. Once it is reached, transactional emails leave through their next provider, or wait if they have none.`
            }
          />
        ))}
      </div>
    </SidePanel>
  )
}

const providerLogo = (integration: EmailIntegration) =>
  emailProviders.find((provider) => provider.kind === integration.email_provider.kind)?.getIcon('', 14)

interface ChainCardProps {
  integration: EmailIntegration
  rank: number
  movable: boolean
  state: ReactNode
  onRemove?: () => void
  children: ReactNode
}

function ChainCard({ integration, rank, movable, state, onRemove, children }: ChainCardProps) {
  const { t } = useLingui()
  const { attributes, listeners, setNodeRef, setActivatorNodeRef, transform, transition, isDragging } = useSortable({
    id: integration.id,
    disabled: !movable
  })
  const name = integration.name
  return (
    <div
      ref={setNodeRef}
      data-chain-provider={integration.id}
      style={{ transform: CSS.Translate.toString(transform), transition }}
      className={`rounded-lg border border-line bg-surface ${isDragging ? 'relative z-10 shadow-card' : ''}`}
    >
      <div className="flex items-center gap-2 px-3 py-2.5">
        {movable ? (
          <button
            ref={setActivatorNodeRef}
            type="button"
            {...attributes}
            {...listeners}
            aria-label={t`Move ${name}`}
            className="flex cursor-grab touch-none border-0 bg-transparent p-0 text-ink-4 hover:text-ink-2 active:cursor-grabbing"
          >
            <GripVertical size={14} aria-hidden="true" />
          </button>
        ) : null}
        <span className="flex size-5 shrink-0 items-center justify-center rounded-md bg-fill text-xs font-semibold text-ink-2 tabular-nums">
          {rank}
        </span>
        {providerLogo(integration)}
        <span className="min-w-0 flex-1 truncate text-sm font-medium text-ink">{name}</span>
        {state}
        <Tooltip title={rank === 1 ? t`The main provider can't be removed, only replaced` : undefined}>
          <Button
            type="text"
            size="small"
            aria-label={t`Remove ${name}`}
            disabled={!onRemove}
            onClick={onRemove}
            icon={<Trash2 size={14} aria-hidden="true" />}
          />
        </Tooltip>
      </div>
      {children}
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
        {label}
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
          <span className="text-sm whitespace-nowrap text-ink tabular-nums">
            {value > 0 ? t`${sent} of ${cap}` : t`${sent} sent`}
          </span>
          {value > 0 ? <FillBar ratio={(used ?? 0) / value} className="w-full" /> : null}
        </div>
      )}
    </div>
  )
}
