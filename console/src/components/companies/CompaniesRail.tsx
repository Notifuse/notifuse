import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import type { UserPermissions } from '../../services/api/types'
import { ContactsRail } from '../contacts/ContactsRail'
import type { ContactsView } from '../contacts/contactsView'
import { useSegmentsQuery, useTotalContactsQuery } from '../contacts/useContactsLookups'
import { RailCard } from '../layout'
import { CreateListDrawer } from '../lists/ListDrawer'
import { DrawerSegment } from '../segment/button_upsert'

export interface CompaniesRailProps {
  workspaceId: string
  permissions: UserPermissions | null
}

/** The rail of the Contacts screen on the Companies page: its views and lists open the contacts. */
export function CompaniesRail({ workspaceId, permissions }: CompaniesRailProps) {
  const { t } = useLingui()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const segments = useSegmentsQuery(workspaceId, !!permissions?.segments?.read)
  const totalContacts = useTotalContactsQuery(workspaceId, !!permissions?.contacts?.read).data?.total_contacts
  const [creating, setCreating] = useState<'list' | 'segment' | null>(null)

  const openContacts = (view: ContactsView) =>
    navigate({
      to: '/console/workspace/$workspaceId/contacts',
      params: { workspaceId },
      search: {
        list_id: view.kind === 'list' ? view.listId : undefined,
        segment_id: view.kind === 'segment' ? view.segmentId : undefined
      }
    })

  return (
    <>
      <RailCard ariaLabel={t`Contacts`}>
        <ContactsRail
          workspaceId={workspaceId}
          view={{ kind: 'companies' }}
          permissions={permissions}
          contactsCount={totalContacts}
          segments={segments.data?.segments}
          segmentsLoading={segments.isLoading}
          onSelect={openContacts}
          onOpenCompanies={() => navigate({ to: '/console/workspace/$workspaceId/companies', params: { workspaceId } })}
          onCreateList={() => setCreating('list')}
          onCreateSegment={() => setCreating('segment')}
        />
      </RailCard>
      {permissions?.lists?.write ? (
        <CreateListDrawer
          workspaceId={workspaceId}
          canReadTemplates={!!permissions.templates?.read}
          open={creating === 'list'}
          onClose={() => setCreating(null)}
          onCreated={(created) => openContacts({ kind: 'list', listId: created.id })}
        />
      ) : null}
      {creating === 'segment' ? (
        <DrawerSegment
          totalContacts={totalContacts}
          canReadTemplates={!!permissions?.templates?.read}
          setDrawserVisible={(visible) => setCreating(visible ? 'segment' : null)}
          onSuccess={() => queryClient.invalidateQueries({ queryKey: ['segments', workspaceId] })}
        />
      ) : null}
    </>
  )
}
