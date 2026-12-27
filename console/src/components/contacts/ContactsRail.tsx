import { Skeleton, Tooltip } from 'antd'
import { Building2, List as ListIcon, Plus, TriangleAlert, Users } from 'lucide-react'
import { useLingui } from '@lingui/react/macro'
import type { Segment } from '../../services/api/segment'
import type { UserPermissions } from '../../services/api/types'
import { RailItem, RailSection } from '../layout'
import { segmentDotColor } from '../segment/segmentColor'
import type { ContactsView } from './contactsView'
import { SegmentBuildingIndicator } from './SegmentProgress'
import { useCompaniesCountQuery, useListsWithCountsQuery } from './useContactsLookups'

/** What the rail marks as open: a view of the contacts, or the companies, which have their own page. */
export type ContactsRailView = ContactsView | { kind: 'companies' }

export interface ContactsRailProps {
  workspaceId: string
  view: ContactsRailView
  permissions: UserPermissions | null
  /** contacts.count of the workspace. */
  contactsCount?: number
  segments?: Segment[]
  segmentsLoading: boolean
  onSelect: (view: ContactsView) => void
  onOpenCompanies: () => void
  onCreateList: () => void
  onCreateSegment: () => void
}

const byName = <T extends { name: string }>(a: T, b: T) => a.name.localeCompare(b.name)

function SkeletonRows() {
  return (
    <>
      {[0, 1, 2].map((key) => (
        <div key={key} data-rail-skeleton className="flex h-7 items-center px-2">
          <Skeleton.Input active size="small" block />
        </div>
      ))}
    </>
  )
}

/** The left column of the Contacts and Companies pages: all contacts, all companies, the lists, the segments. */
export function ContactsRail({
  workspaceId,
  view,
  permissions,
  contactsCount,
  segments,
  segmentsLoading,
  onSelect,
  onOpenCompanies,
  onCreateList,
  onCreateSegment
}: ContactsRailProps) {
  const { t } = useLingui()
  const canReadContacts = !!permissions?.contacts?.read
  const canReadLists = !!permissions?.lists?.read
  const canReadSegments = !!permissions?.segments?.read
  const { data: listsData, isLoading: listsLoading } = useListsWithCountsQuery(workspaceId, canReadLists)
  const { data: companiesCount } = useCompaniesCountQuery(workspaceId, canReadContacts)
  const lists = [...(listsData?.lists ?? [])].sort(byName)
  const sortedSegments = [...(segments ?? [])].sort(byName)

  return (
    <>
      {canReadContacts ? (
        <RailSection>
          <RailItem
            icon={<Users size={15} aria-hidden="true" />}
            label={t`All contacts`}
            count={contactsCount}
            active={view.kind === 'all'}
            onClick={() => onSelect({ kind: 'all' })}
          />
          <RailItem
            icon={<Building2 size={15} aria-hidden="true" />}
            label={t`All companies`}
            count={companiesCount ?? undefined}
            active={view.kind === 'companies'}
            onClick={onOpenCompanies}
          />
        </RailSection>
      ) : null}

      {canReadLists ? (
        <RailSection
          title={t`Lists`}
          action={
            permissions?.lists?.write
              ? {
                  label: t`New list`,
                  icon: <Plus size={14} aria-hidden="true" />,
                  onClick: onCreateList,
                  primary: true
                }
              : undefined
          }
        >
          {listsLoading ? (
            <SkeletonRows />
          ) : lists.length === 0 ? (
            permissions?.lists?.write ? (
              <RailItem
                icon={<Plus size={14} aria-hidden="true" />}
                label={t`Create your first list`}
                onClick={onCreateList}
              />
            ) : (
              <div className="px-2 py-1 text-sm text-ink-3">{t`No lists yet`}</div>
            )
          ) : (
            lists.map((list) => (
              <RailItem
                key={list.id}
                icon={<ListIcon size={13} aria-hidden="true" />}
                label={list.name}
                // An empty cell while the count loads, so the row does not shift.
                count={list.active_count}
                active={view.kind === 'list' && view.listId === list.id}
                onClick={() => onSelect({ kind: 'list', listId: list.id })}
              />
            ))
          )}
        </RailSection>
      ) : null}

      {canReadSegments ? (
        <RailSection
          title={t`Segments`}
          action={
            permissions?.segments?.write
              ? {
                  label: t`New segment`,
                  icon: <Plus size={14} aria-hidden="true" />,
                  onClick: onCreateSegment,
                  primary: true
                }
              : undefined
          }
        >
          {segmentsLoading ? (
            <SkeletonRows />
          ) : sortedSegments.length === 0 ? (
            <div className="px-2 py-1 text-sm text-ink-3">{t`No segments yet`}</div>
          ) : (
            sortedSegments.map((segment) => (
              <RailItem
                key={segment.id}
                icon={
                  <span
                    className="size-2 rounded-full"
                    // The segment's own colour, chosen by the user: not a theme token.
                    style={{ backgroundColor: segmentDotColor(segment.color) }}
                  />
                }
                label={segment.name}
                count={segment.status === 'building' ? undefined : segment.users_count}
                active={view.kind === 'segment' && view.segmentId === segment.id}
                onClick={() => onSelect({ kind: 'segment', segmentId: segment.id })}
                trailing={
                  segment.status === 'building' ? (
                    <SegmentBuildingIndicator workspaceId={workspaceId} segment={segment} />
                  ) : segment.last_error ? (
                    // The reason is on the segment's own view, with the field and the contact
                    <Tooltip title={t`Its last computation failed. Open the segment to see why.`}>
                      <span
                        role="img"
                        aria-label={t`Its last computation failed`}
                        className="flex items-center text-warning-fg"
                        data-segment-error
                      >
                        <TriangleAlert size={12} aria-hidden="true" />
                      </span>
                    </Tooltip>
                  ) : undefined
                }
              />
            ))
          )}
        </RailSection>
      ) : null}
    </>
  )
}
