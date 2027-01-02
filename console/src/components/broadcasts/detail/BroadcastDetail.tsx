import { useState, type ReactElement } from 'react'
import { Alert, Button, Dropdown, Result, Skeleton, Tooltip, type MenuProps } from 'antd'
import { useQuery } from '@tanstack/react-query'
import { useNavigate, useRouter } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { Ellipsis, Pause, Play, RotateCcw, Send } from 'lucide-react'
import { PageHeader, Panel, Pill } from '../../layout'
import { testEmailListProps } from '../../../services/api/broadcast'
import { listsApi } from '../../../services/api/list'
import { listSegments } from '../../../services/api/segment'
import { canSendTestEmail } from '../../../services/api/permissions'
import type { Template } from '../../../services/api/template'
import type { Workspace } from '../../../services/api/types'
import type { UserPermissions } from '../../../services/api/workspace'
import SendTemplateModal from '../../templates/SendTemplateModal'
import { buildBroadcastAnalyticsLinks, broadcastAttributionWindow } from '../../web_analytics/lib/broadcastLinks'
import { BroadcastStatusPill } from '../BroadcastStatusPill'
import { ChangeVariationSenderModal } from '../ChangeVariationSenderModal'
import { DeleteBroadcastConfirm } from '../DeleteBroadcastConfirm'
import { SendingProgress } from '../SendingProgress'
import { canReadWebAnalytics, isSmtpMarketingProvider, workspaceTimezone } from '../access'
import { broadcastCampaign } from '../attribution'
import { broadcastVisitsQuery, readBroadcastVisits } from '../broadcastAnalytics'
import { runBroadcastQuery } from '../broadcastQueryClient'
import { availableActions } from '../broadcastStatus'
import { useBroadcastActions } from '../useBroadcastActions'
import { useBroadcastDates } from '../useBroadcastDates'
import { useBroadcastReasons } from '../useBroadcastReasons'
import { AbTestPanel } from './AbTestPanel'
import { asTemplate } from './asTemplate'
import { BroadcastAside } from './BroadcastAside'
import { previewVariationOf } from './previewVariation'
import { BroadcastFunnel, type RecipientStep } from './BroadcastFunnel'
import { BroadcastRecipients } from './BroadcastRecipients'
import { EngagementChart } from './EngagementChart'
import { LinkStatsPanel } from './LinkStatsPanel'
import { senderKey, useSenderText } from './senderText'
import { isNotFound, useBroadcastDetailData } from './useBroadcastDetailData'

const FIVE_MINUTES = 5 * 60_000
const TEN_MINUTES = 10 * 60_000

export interface BroadcastDetailProps {
  workspace: Workspace
  permissions?: UserPermissions | null
  broadcastId: string
  /** Opens the composer on a draft or scheduled broadcast. */
  onEdit: (id: string) => void
  /** Closes the drawer: back from "not found", and after a delete. */
  onClose: () => void
}

/** The body of the broadcast detail drawer, loaded by id. */
export function BroadcastDetail({ workspace, permissions, broadcastId, onEdit, onClose }: BroadcastDetailProps) {
  const { t } = useLingui()
  const ws = workspace.id
  const timezone = workspaceTimezone(workspace)
  const canReadHistory = !!permissions?.message_history?.read
  const canReadWeb = canReadWebAnalytics(workspace, permissions)
  const navigate = useNavigate()
  const router = useRouter()
  const dates = useBroadcastDates()
  const reasons = useBroadcastReasons()
  const senderText = useSenderText()
  const actions = useBroadcastActions(ws)
  const [testTemplate, setTestTemplate] = useState<Template | null>(null)
  const [confirmDelete, setConfirmDelete] = useState(false)
  // The funnel step whose recipients are listed, once the user picks one. Before that the step
  // follows the broadcast, which loads after the first render.
  const [chosenStep, setChosenStep] = useState<RecipientStep | null>(null)

  const {
    broadcastQuery,
    broadcast,
    started,
    live,
    refetchInterval,
    statsQuery,
    progress,
    stalled,
    abEnabled,
    testResults,
    variationStats
  } = useBroadcastDetailData(ws, broadcastId, canReadHistory)

  // F6: the website visits the broadcast brought, over its attribution window.
  const campaign = broadcast ? broadcastCampaign(broadcast) : null
  const attributionWindow = broadcast ? broadcastAttributionWindow(broadcast, timezone) : null
  const visitsQuery = useQuery({
    queryKey: ['broadcast-visits', ws, broadcastId, campaign],
    queryFn: async () =>
      readBroadcastVisits((await runBroadcastQuery(broadcastVisitsQuery({ campaign: campaign!, window: attributionWindow!, timezone }), ws)).data ?? []),
    enabled: canReadWeb && !!campaign && !!attributionWindow,
    staleTime: TEN_MINUTES
  })

  const listsQuery = useQuery({
    queryKey: ['lists', ws],
    queryFn: () => listsApi.list({ workspace_id: ws }),
    enabled: !!permissions?.lists?.read,
    staleTime: FIVE_MINUTES
  })
  const segmentsQuery = useQuery({
    queryKey: ['segments', ws],
    queryFn: () => listSegments({ workspace_id: ws, with_count: true }),
    enabled: !!permissions?.segments?.read,
    staleTime: FIVE_MINUTES
  })
  const lists = listsQuery.data?.lists ?? []
  const segments = segmentsQuery.data?.segments ?? []

  if (broadcastQuery.isLoading) {
    return <Skeleton active paragraph={{ rows: 8 }} />
  }
  if (broadcastQuery.isError || !broadcast) {
    return isNotFound(broadcastQuery.error) ? (
      <Result
        status="404"
        title={t`Broadcast not found`}
        extra={<Button onClick={onClose}>{t`Back to broadcasts`}</Button>}
      />
    ) : (
      <Result
        status="error"
        title={t`Couldn't load this broadcast`}
        extra={<Button onClick={() => broadcastQuery.refetch()}>{t`Retry`}</Button>}
      />
    )
  }

  const canWrite = !!permissions?.broadcasts?.write
  const noWrite = t`You don't have write permission for broadcasts`
  const set = availableActions(broadcast, progress)
  // A confirmation the broadcast no longer allows (a refetch saw another status) is dropped, not
  // only hidden: it must not open again by itself.
  if (confirmDelete && !(set.delete && canWrite)) setConfirmDelete(false)
  const variations = broadcast.test_settings?.variations ?? []
  const smtp = isSmtpMarketingProvider(workspace)
  const untracked = broadcast.tracking_mode === 'no_tracking'
  const stats = statsQuery.data?.stats

  const links =
    canReadWeb && broadcast.started_at && campaign
      ? buildBroadcastAnalyticsLinks({
          workspaceId: ws,
          campaign,
          startedAt: broadcast.started_at,
          completedAt: broadcast.completed_at,
          timezone
        })
      : null
  const noCampaign = t`This broadcast has no UTM campaign, so its website traffic can't be identified`

  // Meta line
  const on = (iso: string) => ({ date: dates.date(iso, timezone), time: dates.time(iso, timezone) })
  const statusMeta = (() => {
    switch (broadcast.status) {
      case 'draft':
        return t`Draft`
      case 'scheduled': {
        if (!broadcast.scheduled_at) return t`Scheduled`
        const { date, time } = on(broadcast.scheduled_at)
        const zone = dates.zone(broadcast.scheduled_at, timezone)
        return t`Scheduled for ${date} at ${time} ${zone}`
      }
      case 'paused': {
        if (!broadcast.paused_at) return t`Paused`
        const { date, time } = on(broadcast.paused_at)
        return t`Paused on ${date} at ${time}`
      }
      case 'completed': {
        const at = broadcast.completed_at || broadcast.started_at
        if (!at) return null
        const { date, time } = on(at)
        return t`Sent on ${date} at ${time}`
      }
      case 'sending': {
        if (!broadcast.started_at) return null
        const since = dates.time(broadcast.started_at, timezone)
        return t`Sending since ${since}`
      }
      default:
        return null
    }
  })()
  const reason = reasons.current(broadcast)
  const listId = broadcast.audience?.list
  const listName = listId ? (lists.find((l) => l.id === listId)?.name ?? listId) : null
  const audienceMeta = listName
    ? broadcast.commercial
      ? t`List ${listName}, unsubscribed excluded`
      : t`List ${listName}, unsubscribed included`
    : null
  const senderMeta = variations.length
    ? new Set(variations.map((v) => senderKey(workspace, v))).size > 1
      ? t`Several senders`
      : senderText(workspace, variations[0])
    : null

  const step: RecipientStep = chosenStep ?? (untracked ? 'sent' : 'opened')

  const openLogs = () => {
    const params = new URLSearchParams()
    params.set('broadcast_id', broadcast.id)
    navigate({ to: `/console/workspace/${ws}/logs?${params.toString()}` as string & {} })
  }

  const guard = (node: ReactElement) => (canWrite ? node : <Tooltip title={noWrite}>{node}</Tooltip>)
  const singleTemplate = !abEnabled ? (variations[0] ? asTemplate(variations[0]) : undefined) : undefined
  const testAllowed = canSendTestEmail(permissions)

  // Refresh stats lives in the drawer's bar (BroadcastsPage), beside the close button.
  const menu: NonNullable<MenuProps['items']> = []
  if (canReadHistory && started) menu.push({ key: 'logs', label: t`View sending logs`, onClick: openLogs })
  if (links) {
    menu.push({
      key: 'conversions',
      label: (
        <a href={router.buildLocation(links.conversions).href} target="_blank" rel="noopener noreferrer">
          {t`Website conversions`}
        </a>
      )
    })
  }
  if (set.delete) {
    if (menu.length > 0) menu.push({ type: 'divider' })
    menu.push({
      key: 'delete',
      danger: true,
      disabled: !canWrite,
      label: canWrite ? t`Delete` : <Tooltip title={noWrite}>{t`Delete`}</Tooltip>,
      onClick: () => setConfirmDelete(true)
    })
  }

  const headerActions = (
    <>
      {canReadWeb && broadcast.started_at ? (
        <Tooltip title={links ? undefined : noCampaign}>
          <span>
            <Button
              disabled={!links}
              {...(links ? { href: router.buildLocation(links.traffic).href, target: '_blank', rel: 'noopener noreferrer' } : {})}
            >
              {t`Website traffic`}
            </Button>
          </span>
        </Tooltip>
      ) : null}
      {singleTemplate ? (
        <Tooltip
          title={testAllowed ? undefined : t`You need Templates read and Transactional write permissions to send test emails`}
        >
          <Button icon={<Send size={14} />} disabled={!testAllowed} onClick={() => setTestTemplate(singleTemplate)}>
            {t`Send test`}
          </Button>
        </Tooltip>
      ) : null}
      {set.edit ? guard(<Button disabled={!canWrite} onClick={() => onEdit(broadcast.id)}>{t`Edit`}</Button>) : null}
      {set.pause
        ? guard(
            <Button icon={<Pause size={14} />} disabled={!canWrite} onClick={() => actions.confirm('pause', broadcast)}>
              {t`Pause`}
            </Button>
          )
        : null}
      {set.resume
        ? guard(
            <Button type="primary" icon={<Play size={14} />} disabled={!canWrite} onClick={() => actions.confirm('resume', broadcast)}>
              {t`Resume`}
            </Button>
          )
        : null}
      <ChangeVariationSenderModal
        workspace={workspace}
        broadcast={broadcast}
        disabled={!canWrite}
        canReadTemplates={!!permissions?.templates?.read}
      />
      {set.retryFailed
        ? guard(
            <Button icon={<RotateCcw size={14} />} disabled={!canWrite} onClick={() => actions.confirm('retryFailed', broadcast)}>
              {broadcast.status === 'failed' ? t`Retry` : t`Retry failed`}
            </Button>
          )
        : null}
      {/* Before its sending starts, a scheduled broadcast can still go back to draft: Cancel then
          asks which way out, going back to draft first, and is not styled as destructive. */}
      {set.unschedule && !set.cancel
        ? guard(
            <Button disabled={!canWrite} onClick={() => actions.confirm('unschedule', broadcast)}>
              {t`Back to draft`}
            </Button>
          )
        : null}
      {set.cancel
        ? guard(
            <Button
              danger={!set.unschedule}
              disabled={!canWrite}
              onClick={() => actions.confirm(set.unschedule ? 'cancelOrDraft' : 'cancel', broadcast)}
            >
              {t`Cancel`}
            </Button>
          )
        : null}
      {menu.length > 0 ? (
        <DeleteBroadcastConfirm
          // Closed as soon as the broadcast can no longer be deleted (a refetch saw another status).
          broadcast={confirmDelete && set.delete && canWrite ? broadcast : null}
          onClose={() => setConfirmDelete(false)}
          onDelete={async (b) => {
            // Close first: the detail of a deleted broadcast must not refetch into a 404. A refusal
            // is said by its toast, over the list.
            onClose()
            await actions.remove(b)
          }}
        >
          <Dropdown menu={{ items: menu }} trigger={['click']} placement="bottomRight">
            <Button aria-label={t`More actions`} icon={<Ellipsis size={16} />} />
          </Dropdown>
        </DeleteBroadcastConfirm>
      ) : null}
    </>
  )

  const variants = variations
    .map((v, index) => ({
      letter: String.fromCharCode(65 + index),
      templateId: v.template_id,
      clicksTracked: variationStats[v.template_id]?.total_clicks_tracked ?? variationStats[v.template_id]?.total_sent ?? 0
    }))
    .filter((v) => !!v.templateId)

  return (
    <>
      <PageHeader
        title={broadcast.name}
        status={
          <>
            <BroadcastStatusPill broadcast={broadcast} progress={progress} />
            {abEnabled ? <Pill tone="primary" dot={false}>{t`A/B`}</Pill> : null}
          </>
        }
        meta={[statusMeta, audienceMeta, senderMeta]}
        actions={headerActions}
      />
      {reason ? <Alert type={broadcast.status === 'failed' ? 'error' : 'warning'} showIcon title={reason} /> : null}
      {stalled ? (
        <Alert
          type="warning"
          showIcon
          title={t`No email provider can send right now. The remaining emails leave as soon as one can.`}
          action={
            permissions?.workspace?.read ? (
              <Button onClick={() => navigate({ to: '/console/workspace/$workspaceId/settings/$section', params: { workspaceId: ws, section: 'email-sending' } })}>
                {t`Email sending`}
              </Button>
            ) : undefined
          }
        />
      ) : null}
      {progress && (broadcast.status === 'sending' || broadcast.status === 'paused') ? (
        <SendingProgress broadcast={broadcast} progress={progress} stalled={stalled} />
      ) : null}

      <div className="flex flex-col gap-3 min-[1200px]:flex-row min-[1200px]:items-start">
        <div className="flex min-w-0 flex-1 flex-col gap-3">
          {!started ? (
            <Panel>
              <p data-unreset className="m-0 py-6 text-center text-sm text-ink-3">
                {t`Stats appear once the broadcast starts sending`}
              </p>
            </Panel>
          ) : canReadHistory ? (
            stats ? (
              <>
                <BroadcastFunnel
                  stats={stats}
                  neverWrittenTo={statsQuery.data?.queue?.never_written_to}
                  smtp={smtp}
                  untracked={untracked}
                  web={
                    canReadWeb
                      ? {
                          visits: visitsQuery.data,
                          loading: visitsQuery.isLoading,
                          error: visitsQuery.isError,
                          noCampaign: campaign ? undefined : noCampaign
                        }
                      : undefined
                  }
                  selected={step}
                  onSelect={setChosenStep}
                />
                <BroadcastRecipients
                  workspaceId={ws}
                  permissions={permissions}
                  broadcast={broadcast}
                  timezone={timezone}
                  step={step}
                  stats={stats}
                  neverWrittenTo={statsQuery.data?.queue?.never_written_to}
                  variationStats={variationStats}
                  variants={abEnabled ? variants.map((v) => ({ letter: v.letter, templateId: v.templateId })) : []}
                  smtp={smtp}
                  lists={lists}
                  refetchInterval={refetchInterval}
                />
              </>
            ) : statsQuery.isError ? (
              <Alert type="warning" showIcon title={t`Couldn't load the statistics of this broadcast`} />
            ) : (
              <Skeleton active paragraph={{ rows: 2 }} />
            )
          ) : null}
          {started && canReadHistory && !untracked ? (
            <EngagementChart workspaceId={ws} broadcast={broadcast} timezone={timezone} live={live} />
          ) : null}
          <AbTestPanel
            workspace={workspace}
            broadcast={broadcast}
            testResults={testResults}
            variationStats={variationStats}
            permissions={permissions}
            onPickWinner={(templateId, name) => actions.selectWinner(broadcast, templateId, name)}
            onSendTest={setTestTemplate}
          />
          {started && canReadHistory ? (
            <LinkStatsPanel
              workspaceId={ws}
              broadcastId={broadcast.id}
              clicksTracked={stats?.total_clicks_tracked ?? stats?.total_sent ?? 0}
              variants={abEnabled ? variants : []}
              untracked={untracked}
            />
          ) : null}
        </div>
        <aside className="flex shrink-0 flex-col gap-3 min-[1200px]:w-aside">
          <BroadcastAside
            workspace={workspace}
            broadcast={broadcast}
            lists={lists}
            segments={segments}
            previewVariation={previewVariationOf(broadcast, testResults?.winning_template)}
            canReadTemplates={!!permissions?.templates?.read}
          />
        </aside>
      </div>

      <SendTemplateModal
        isOpen={!!testTemplate}
        onClose={() => setTestTemplate(null)}
        template={testTemplate}
        workspace={workspace}
        canReadLists={!!permissions?.lists?.read}
        canReadContacts={!!permissions?.contacts?.read}
        {...testEmailListProps(broadcast)}
      />
    </>
  )
}
