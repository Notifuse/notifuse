import { Button, Empty, Tooltip } from 'antd'
import { PlusOutlined } from '@ant-design/icons'
import { useAuth } from '../contexts/AuthContext'
import { useNavigate } from '@tanstack/react-router'
import { MainLayout, MainLayoutSidebar } from '../layouts/MainLayout'
import { isRootUser } from '../services/api/auth'
import { useLingui } from '@lingui/react/macro'
import { SystemSettingsDrawer } from '../components/settings/SystemSettingsDrawer'
import { PendingInvitations } from '../components/workspace/PendingInvitations'
import { useWorkspacePicker } from '../components/workspace/useWorkspacePicker'
import { WorkspaceList, WorkspaceSearch } from '../components/workspace/WorkspacePicker'
import { useId, useState } from 'react'
import { useUpdateCheck } from '../hooks/useUpdateCheck'
import { UpdateCard } from '../components/updates/UpdateCard'
import { UpdateDrawer } from '../components/updates/UpdateDrawer'
import { UpdateFooter } from '../components/updates/UpdateFooter'

export function DashboardPage() {
  const { t } = useLingui()
  const { workspaces, user, serverVersion } = useAuth()
  const navigate = useNavigate()
  const updates = useUpdateCheck()
  const [updatesOpen, setUpdatesOpen] = useState(false)

  const listId = useId()
  const picker = useWorkspacePicker(workspaces)

  const openWorkspace = (workspaceId: string) => {
    navigate({
      to: '/console/workspace/$workspaceId',
      params: { workspaceId }
    })
  }

  const handleCreateWorkspace = () => {
    navigate({ to: '/console/workspace/create' })
  }

  return (
    <MainLayout>
      <MainLayoutSidebar
        title={t`Select workspace`}
        toolbar={
          picker.searchable ? (
            <WorkspaceSearch picker={picker} listId={listId} onSelect={openWorkspace} size="large" />
          ) : undefined
        }
        footer={
          <div className="flex flex-col gap-3">
            {updates.data && updates.available && !updates.dismissed && (
              <UpdateCard data={updates.data} onOpen={() => setUpdatesOpen(true)} onIgnore={updates.ignore} />
            )}
            <UpdateFooter
              // The version the update check speaks of, so the page never shows two.
              version={serverVersion || window.VERSION || '1.0'}
              dismissedLatest={updates.data && updates.dismissed ? updates.data.latest : null}
              onOpen={() => setUpdatesOpen(true)}
            />
          </div>
        }
        extra={
          isRootUser(user?.email) ? (
            <div style={{ display: 'flex', gap: '8px' }}>
              {/* Root only, and no licence gate stands in front of it: system settings is
                  where SSO is switched on and off, and it is where a deployment running SSO
                  without a licence for it is told so. */}
              <SystemSettingsDrawer />
              <Tooltip title={t`New workspace`}>
                <Button
                  type="primary"
                  ghost
                  aria-label={t`New workspace`}
                  icon={<PlusOutlined />}
                  onClick={handleCreateWorkspace}
                  style={{ padding: '4px', lineHeight: 1 }}
                />
              </Tooltip>
            </div>
          ) : undefined
        }
      >
        <PendingInvitations />
        {workspaces.length === 0 ? (
          <Empty description={t`No workspaces`} style={{ margin: '24px 0' }} />
        ) : (
          <WorkspaceList picker={picker} listId={listId} variant="page" />
        )}
      </MainLayoutSidebar>
      {updates.data && updates.available && (
        <UpdateDrawer open={updatesOpen} onClose={() => setUpdatesOpen(false)} data={updates.data} />
      )}
    </MainLayout>
  )
}
