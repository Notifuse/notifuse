import { useRef, useState, type ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import {
  Table,
  Button,
  Form,
  Input,
  App,
  Alert,
  Tooltip,
  Popover,
  Dropdown,
  Result,
  Skeleton
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { AtSign, Check, Copy, KeyRound, MoreHorizontal, Plus } from 'lucide-react'
import { plural } from '@lingui/core/macro'
import { useLingui } from '@lingui/react/macro'
import { WorkspaceMember, UserPermissions, StoredPermissions } from '../../services/api/types'
import { workspaceService } from '../../services/api/workspace'
import {
  completePermissions,
  createEmptyPermissions,
  fullAccessGrant,
  grantsFullPermissions
} from '../../services/api/permissions'
import { copyToClipboard } from '../../lib/copyToClipboard'
import { ApiError } from '../../services/api/client'
import { isRootUser } from '../../services/api/auth'
import { AccessEditor } from './AccessEditor'
import { ApiKeyForm } from './ApiKeyForm'
import { EditPermissionsDrawer } from './EditPermissionsDrawer'
import { PermissionsMatrix } from './PermissionsMatrix'
import { useLicense } from '../../hooks/useLicense'
import { SettingsSectionHeader } from './SettingsSectionHeader'
import { FullDrawer, Panel, Pill } from '../layout'
import { initialsFor } from '../../layouts/app-shell/gravatar'
import { summarizeAccess } from './accessSummary'
import { apiKeyDomain, finalApiKeyPrefix } from './apiKeyPrefix'
import { PERMISSION_RESOURCE_LABELS } from './permissionLabels'
import { isKnownOAuthClient, workspaceGrantsQuery, type OAuthGrant } from '../../services/api/mcp'

const DAY = 24 * 60 * 60 * 1000

interface WorkspaceMembersProps {
  workspaceId: string
  members: WorkspaceMember[]
  loading: boolean
  /** The members could not load: the panel offers to retry (onMembersChange). */
  error?: boolean
  onMembersChange: () => void
  isOwner: boolean
  /** The signed-in user, marked "(you)". */
  currentUserId?: string
}

/** The Access cell: a pill, or the resources of a partial grant, with the matrix on hover. */
export function AccessCell({ member }: { member: WorkspaceMember }) {
  const { t, i18n } = useLingui()
  const summary = summarizeAccess(member)
  const permissions: StoredPermissions = member.permissions ?? createEmptyPermissions()

  const withDetails = (content: ReactNode, count?: ReactNode) => (
    <Popover
      title={t`Permission details`}
      trigger="hover"
      content={
        <div className="flex flex-col gap-2">
          {count ? <div className="text-xs text-ink-3">{count}</div> : null}
          <PermissionsMatrix value={permissions} />
        </div>
      }
    >
      <span className="cursor-help">{content}</span>
    </Popover>
  )

  switch (summary.kind) {
    case 'owner':
      return (
        <Pill tone="primary" dot={false}>
          {t`Owner`}
        </Pill>
      )
    case 'pending':
      return <Pill tone="warning">{t`Pending`}</Pill>
    case 'none':
      return (
        <Pill tone="danger" dot={false}>
          {t`No access`}
        </Pill>
      )
    case 'full': {
      const pill = (
        <Pill tone="success" dot={false}>
          {t`Full access`}
        </Pill>
      )
      // An opt-in grant on top of full access (Audit logs read) is not implied by it, so it
      // stays one hover away rather than hidden behind the same pill as a plain full grant.
      return summary.optIn ? withDetails(pill) : pill
    }
    case 'partial': {
      const names = summary.resources.map((resource) => i18n._(PERMISSION_RESOURCE_LABELS[resource])).join(', ')
      const more = summary.more
      const active = summary.active
      const total = summary.total
      return withDetails(
        <span className="text-sm text-ink-2">
          {names}
          {more > 0 ? ` +${more}` : null}
          {summary.readOnly ? <span className="text-ink-3"> {t`· read only`}</span> : null}
        </span>,
        t`${active} of ${total} permissions granted`
      )
    }
  }
}

function Avatar({ children }: { children: ReactNode }) {
  return (
    <span className="grid size-6 shrink-0 place-items-center rounded-full bg-primary-100 text-2xs font-semibold text-primary-700">
      {children}
    </span>
  )
}

export function WorkspaceMembers({
  workspaceId,
  members,
  loading,
  error = false,
  onMembersChange,
  isOwner,
  currentUserId
}: WorkspaceMembersProps) {
  const { t, i18n } = useLingui()
  const [inviteDrawerOpen, setInviteDrawerOpen] = useState(false)
  const [inviteEmail, setInviteEmail] = useState('')
  const [inviting, setInviting] = useState(false)
  const [invitePermissions, setInvitePermissions] = useState<UserPermissions>(() =>
    fullAccessGrant()
  )
  const { has } = useLicense()
  // Without the rbac licence the server accepts full access and refuses anything narrower, on
  // invitations and API keys alike: the choices that would narrow a set are greyed, and the
  // submit button waits until the set is full access. Advisory: the 402 stays the real gate.
  const rbacLocked = !has('rbac')
  const { message } = App.useApp()

  // API Key drawer states
  const [apiKeyDrawerOpen, setApiKeyDrawerOpen] = useState(false)
  const [apiKeyName, setApiKeyName] = useState('')
  // Defaults to a full grant, normalised to all 15 resources with explicit booleans.
  const [apiKeyPermissions, setApiKeyPermissions] = useState<UserPermissions>(() =>
    fullAccessGrant()
  )
  const [creatingApiKey, setCreatingApiKey] = useState(false)
  const [apiKeyToken, setApiKeyToken] = useState('')
  const [createdKeyEmail, setCreatedKeyEmail] = useState('')
  const [tokenCopied, setTokenCopied] = useState(false)
  // Guards against showing a stale token step if the drawer was closed while createAPIKey was in flight.
  const createRequestIdRef = useRef(0)
  const [, setRemovingMember] = useState(false)
  const [, setResendingInvitation] = useState(false)

  // Permissions drawer states
  const [permissionsDrawerOpen, setPermissionsDrawerOpen] = useState(false)
  const [editingMember, setEditingMember] = useState<WorkspaceMember | null>(null)

  const { modal } = App.useApp()
  const shortDate = (value: string) =>
    new Intl.DateTimeFormat(i18n.locale, { dateStyle: 'medium' }).format(new Date(value))

  const isInvitation = (member: WorkspaceMember) => Boolean(member.invitation_expires_at)
  // Platform admins (ROOT_EMAIL) are surfaced to an owner as owner rows the server builds; their
  // created_at is the time of the request, not a date they joined.
  const isPlatformAdmin = (member: WorkspaceMember) => member.role === 'owner' && isRootUser(member.email)

  const memberRows = members
    .filter((member) => member.type !== 'api_key')
    .sort((a, b) => {
      if ((a.role === 'owner') !== (b.role === 'owner')) return a.role === 'owner' ? -1 : 1
      return a.created_at.localeCompare(b.created_at)
    })
  const apiKeyRows = members
    .filter((member) => member.type === 'api_key')
    .sort((a, b) => b.created_at.localeCompare(a.created_at))

  // The applications connected with each key through the MCP connection page. Owners only: the
  // server lists the connections to no one else.
  const showConnections = isOwner && window.MCP_ENABLED === true
  const grants = useQuery({
    ...workspaceGrantsQuery(workspaceId),
    enabled: showConnections,
    retry: false
  })
  const connectionsByKey = new Map<string, OAuthGrant[]>()
  for (const grant of grants.data?.grants ?? []) {
    if (grant.status !== 'active') continue
    connectionsByKey.set(grant.api_key_user_id, [...(connectionsByKey.get(grant.api_key_user_id) ?? []), grant])
  }

  const confirmRemove = (member: WorkspaceMember) => {
    const email = member.email
    modal.confirm({
      title: member.type === 'api_key' ? t`Delete this API key?` : t`Remove member`,
      content:
        member.type === 'api_key'
          ? t`Are you sure you want to remove ${email}? This API key will be permanently deleted.`
          : t`Are you sure you want to remove ${email}?`,
      okText: member.type === 'api_key' ? t`Delete` : t`Remove`,
      cancelText: t`Cancel`,
      okButtonProps: { danger: true },
      onOk: () => handleRemoveMember(member.user_id)
    })
  }

  const confirmDeleteInvitation = (member: WorkspaceMember) => {
    const email = member.email
    modal.confirm({
      title: t`Delete invitation`,
      content: t`Are you sure you want to delete the invitation for ${email}?`,
      okText: t`Delete`,
      cancelText: t`Cancel`,
      okButtonProps: { danger: true },
      onOk: () => handleDeleteInvitation(member.invitation_id!)
    })
  }

  const actionsFor = (member: WorkspaceMember) => {
    if (!isOwner || member.role === 'owner') return null
    const items = isInvitation(member)
      ? [
          { key: 'resend', label: t`Resend invitation`, onClick: () => handleResendInvitation(member) },
          { key: 'delete', label: t`Delete invitation`, danger: true, onClick: () => confirmDeleteInvitation(member) }
        ]
      : [
          { key: 'edit', label: t`Edit permissions`, onClick: () => handleEditPermissions(member) },
          member.type === 'api_key'
            ? { key: 'remove', label: t`Delete key`, danger: true, onClick: () => confirmRemove(member) }
            : { key: 'remove', label: t`Remove from workspace`, danger: true, onClick: () => confirmRemove(member) }
        ]
    return (
      <Dropdown trigger={['click']} menu={{ items }} placement="bottomRight">
        <Button
          type="text"
          aria-label={t`Actions`}
          icon={<MoreHorizontal size={16} aria-hidden="true" />}
        />
      </Dropdown>
    )
  }

  const invitationLine = (member: WorkspaceMember) => {
    const expiresAt = new Date(member.invitation_expires_at as string).getTime()
    const remaining = expiresAt - Date.now()
    if (remaining <= 0) return <span className="text-warning-fg">{t`Invitation expired`}</span>
    const sent = shortDate(member.created_at)
    const days = Math.ceil(remaining / DAY)
    const expires = plural(days, { one: 'expires in # day', other: 'expires in # days' })
    return t`Invitation sent ${sent}, ${expires}`
  }

  const memberColumns: ColumnsType<WorkspaceMember> = [
    {
      title: t`Member`,
      key: 'member',
      render: (_, member) => {
        const invitation = isInvitation(member)
        const you = member.user_id !== '' && member.user_id === currentUserId
        return (
          <div className="flex min-w-0 items-center gap-2.5">
            <Avatar>{invitation ? <AtSign size={12} aria-hidden="true" /> : initialsFor(member)}</Avatar>
            <div className="flex min-w-0 flex-col">
              <div className="flex min-w-0 items-center gap-1.5">
                <span className="truncate font-medium text-ink">{member.name || member.email}</span>
                {you ? <span className="shrink-0 text-ink-3">{t`(you)`}</span> : null}
                {isPlatformAdmin(member) ? (
                  <Pill tone="neutral" dot={false}>
                    {t`Platform admin`}
                  </Pill>
                ) : null}
              </div>
              {member.name && !invitation ? <span className="truncate text-xs text-ink-3">{member.email}</span> : null}
              {invitation ? <span className="truncate text-xs text-ink-3">{invitationLine(member)}</span> : null}
            </div>
          </div>
        )
      }
    },
    { title: t`Access`, key: 'access', width: 260, render: (_, member) => <AccessCell member={member} /> },
    {
      title: t`Joined`,
      key: 'joined',
      width: 130,
      render: (_, member) =>
        isInvitation(member) ? null : isPlatformAdmin(member) ? (
          // Never joined: an empty cell read as a missing date.
          <Tooltip title={t`A platform admin reaches every workspace without joining it`}>
            <span data-joined-none className="text-ink-4">
              —
            </span>
          </Tooltip>
        ) : (
          <span className="text-ink-3">{shortDate(member.created_at)}</span>
        )
    },
    { title: '', key: 'actions', width: 48, align: 'right', render: (_, member) => actionsFor(member) }
  ]

  const apiKeyColumns: ColumnsType<WorkspaceMember> = [
    {
      title: t`Name`,
      key: 'name',
      render: (_, member) => (
        // createAPIKey builds the address from the name typed: the part before "@" is that name.
        <Tooltip title={member.email}>
          <span className="font-medium text-ink">{member.email.split('@')[0]}</span>
        </Tooltip>
      )
    },
    { title: t`Access`, key: 'access', width: 260, render: (_, member) => <AccessCell member={member} /> },
    {
      title: t`Created`,
      key: 'created',
      width: 130,
      render: (_, member) => <span className="text-ink-3">{shortDate(member.created_at)}</span>
    },
    ...(showConnections
      ? [
          {
            title: t`Connected applications`,
            key: 'connections',
            render: (_: unknown, member: WorkspaceMember) => {
              // Not "None" before the connections answer, or when they could not load.
              if (!grants.isSuccess) return null
              const connected = connectionsByKey.get(member.user_id) ?? []
              if (connected.length === 0) return <span className="text-xs text-ink-3">{t({ message: 'None', context: 'connected applications' })}</span>
              return (
                <span data-key-connections className="flex flex-wrap gap-1.5">
                  {connected.map((grant) => (
                    <Pill
                      key={grant.id}
                      tone={isKnownOAuthClient(grant.client_id) ? 'neutral' : 'warning'}
                      dot={false}
                    >
                      {grant.client_name}
                    </Pill>
                  ))}
                </span>
              )
            }
          }
        ]
      : []),
    { title: '', key: 'actions', width: 48, align: 'right', render: (_, member) => actionsFor(member) }
  ]

  const closeInviteDrawer = () => {
    setInviteDrawerOpen(false)
  }

  const handleInvite = async () => {
    if (!inviteEmail.trim()) {
      message.error(t`Please enter an email address`)
      return
    }

    setInviting(true)
    try {
      // Call the API to invite the user with permissions
      await workspaceService.inviteMember({
        workspace_id: workspaceId,
        email: inviteEmail,
        permissions: completePermissions(invitePermissions)
      })

      message.success(t`Invitation sent to ${inviteEmail}`)
      setInviteDrawerOpen(false)
      setInviteEmail('')
      setInvitePermissions(fullAccessGrant())

      // Refresh the members list
      onMembersChange()
    } catch (error) {
      if (error instanceof ApiError && error.status === 403 && error.message.includes('team member limit')) {
        message.error(t`Team member limit reached. Please upgrade your plan to add more members.`)
      } else {
        const msg =
          error instanceof Error && error.message ? error.message : t`Failed to invite member`
        message.error(msg)
      }
    } finally {
      setInviting(false)
    }
  }

  const handleCreateApiKey = async () => {
    const prefix = finalApiKeyPrefix(apiKeyName)
    if (!prefix) {
      message.error(t`Please enter an API key name`)
      return
    }

    const requestId = ++createRequestIdRef.current
    setCreatingApiKey(true)
    try {
      const response = await workspaceService.createAPIKey({
        workspace_id: workspaceId,
        email_prefix: prefix,
        permissions: completePermissions(apiKeyPermissions)
      })

      // Refresh the members list even if the drawer was closed mid-request.
      onMembersChange()
      if (createRequestIdRef.current !== requestId) return

      setApiKeyToken(response.token)
      setCreatedKeyEmail(response.email || `${prefix}@${domainName}`)
      setTokenCopied(false)
      message.success(t`API key created successfully`)
    } catch (error: unknown) {
      if (createRequestIdRef.current !== requestId) return
      console.error('Failed to create API key', error)
      message.error(
        error instanceof Error && error.message ? error.message : t`Failed to create API key`
      )
    } finally {
      if (createRequestIdRef.current === requestId) {
        setCreatingApiKey(false)
      }
    }
  }

  const handleCopyToken = async () => {
    if (!apiKeyToken) return
    const copied = await copyToClipboard(apiKeyToken)
    if (copied) {
      setTokenCopied(true)
      message.success(t`API token copied to clipboard`)
    } else {
      message.error(t`Failed to copy API token`)
    }
  }

  const resetApiKeyDrawer = () => {
    createRequestIdRef.current += 1
    setApiKeyDrawerOpen(false)
    setCreatingApiKey(false)
    setApiKeyName('')
    setApiKeyToken('')
    setCreatedKeyEmail('')
    setTokenCopied(false)
    setApiKeyPermissions(fullAccessGrant())
  }

  // The server mints the address as `prefix@{apiHost}` — the workspace id is not part of it, so
  // prefixing one here advertised an address that does not exist and cannot receive anything.
  // The host without its port, as the server takes it (apiKeyEmailDomain).
  const domainName = apiKeyDomain(window.API_ENDPOINT)

  const handleRemoveMember = async (userId: string) => {
    if (!userId) return

    setRemovingMember(true)
    try {
      await workspaceService.removeMember({
        workspace_id: workspaceId,
        user_id: userId
      })

      message.success(t`Member removed successfully`)
      onMembersChange()
    } catch (error) {
      console.error('Failed to remove member', error)
      message.error(t`Failed to remove member`)
    } finally {
      setRemovingMember(false)
    }
  }

  const handleDeleteInvitation = async (invitationId: string) => {
    if (!invitationId) return

    setRemovingMember(true)
    try {
      await workspaceService.deleteInvitation({
        invitation_id: invitationId
      })

      message.success(t`Invitation deleted successfully`)
      onMembersChange()
    } catch (error) {
      console.error('Failed to delete invitation', error)
      message.error(t`Failed to delete invitation`)
    } finally {
      setRemovingMember(false)
    }
  }

  const handleResendInvitation = async (invitation: WorkspaceMember) => {
    const email = invitation.email
    if (!email) return

    setResendingInvitation(true)
    try {
      // Reuse the inviteMember API which will update the existing invitation due to UPSERT logic.
      // Resend the grant the invitation already carries — resending must not widen it. Anything
      // the stored map leaves out stays denied, hence the empty base.
      const permissions: UserPermissions = {
        ...createEmptyPermissions(),
        ...invitation.permissions
      }

      await workspaceService.inviteMember({
        workspace_id: workspaceId,
        email: email,
        permissions
      })

      message.success(t`Invitation resent to ${email}`)
      onMembersChange()
    } catch (error) {
      console.error('Failed to resend invitation', error)
      // The server's sentence, not a fixed one: a resend replays the invitation's stored
      // permissions through the licence gate, and "this needs a licence" is something to
      // buy, where "Failed to resend invitation" is a bug report.
      const msg = error instanceof Error && error.message ? error.message : t`Failed to resend invitation`
      message.error(msg)
    } finally {
      setResendingInvitation(false)
    }
  }

  const handleEditPermissions = (member: WorkspaceMember) => {
    setEditingMember(member)
    setPermissionsDrawerOpen(true)
  }

  const handlePermissionsDrawerClose = () => {
    setPermissionsDrawerOpen(false)
    setEditingMember(null)
  }

  const handlePermissionsSuccess = () => {
    onMembersChange()
  }

  return (
    <>
      <SettingsSectionHeader title={t`Team & API keys`} description={t`Who can do what in this workspace`} />

      <Panel
        flush
        title={t`Members`}
        extra={
          isOwner ? (
            <Button
              type="primary"
              size="small"
              icon={<Plus size={14} aria-hidden="true" />}
              onClick={() => setInviteDrawerOpen(true)}
            >
              {t`Invite`}
            </Button>
          ) : null
        }
      >
        {error ? (
          <Result
            status="error"
            title={t`Couldn't load the members`}
            extra={<Button onClick={onMembersChange}>{t`Retry`}</Button>}
          />
        ) : loading ? (
          <div className="px-3.5 py-3">
            <Skeleton active title={false} paragraph={{ rows: 4 }} />
          </div>
        ) : (
          <Table
            size="small"
            dataSource={memberRows}
            columns={memberColumns}
            // Invitations have no user id: keyed by user id alone, they would all share "".
            rowKey={(member) => member.invitation_id ?? member.user_id}
            pagination={false}
            locale={{ emptyText: t`No members found` }}
          />
        )}
      </Panel>

      <Panel
        flush
        title={t`API keys`}
        footer={
          showConnections ? (
            <span>
              {t`Deleting a key also ends the assistant connections made with it.`}{' '}
              <Link
                to="/console/workspace/$workspaceId/settings/$section"
                params={{ workspaceId, section: 'mcp' }}
                className="text-primary-600 hover:text-primary-700"
              >
                {t`Manage connections`}
              </Link>
            </span>
          ) : undefined
        }
        extra={
          isOwner ? (
            <Button size="small" icon={<KeyRound size={14} aria-hidden="true" />} onClick={() => setApiKeyDrawerOpen(true)}>
              {t`New key`}
            </Button>
          ) : null
        }
      >
        {showConnections ? (
          <p className="m-0 px-3.5 pt-3 pb-2 text-xs text-ink-3">
            {t`Give each AI assistant its own key, so you can tell its actions apart and revoke it alone.`}
          </p>
        ) : null}
        {error ? null : loading ? (
          <div className="px-3.5 py-3">
            <Skeleton active title={false} paragraph={{ rows: 2 }} />
          </div>
        ) : apiKeyRows.length === 0 ? (
          <div className="px-3.5 py-4 text-sm text-ink-3">
            {t`No API keys yet. Create one to call the API or connect Zapier.`}
          </div>
        ) : (
          <Table
            size="small"
            dataSource={apiKeyRows}
            columns={apiKeyColumns}
            rowKey="user_id"
            pagination={false}
          />
        )}
      </Panel>

      {/* Full-width drawers spreading grouped permissions across 3 balanced columns, with each
          resource's endpoint catalogue shown in a Popover. */}
      <FullDrawer
        open={inviteDrawerOpen}
        onClose={closeInviteDrawer}
        backLabel={t`Team & API keys`}
        copyLink={false}
        ariaLabel={t`Invite member`}
        barTitle={
          <span data-drawer-title className="truncate text-sm font-semibold text-ink">
            {t`Invite member`}
          </span>
        }
        topActions={
          <>
            <Button onClick={closeInviteDrawer}>{t`Cancel`}</Button>
            <Button
              type="primary"
              onClick={handleInvite}
              loading={inviting}
              disabled={rbacLocked && !grantsFullPermissions(invitePermissions)}
            >
              {t`Send invitation`}
            </Button>
          </>
        }
      >
        <section
          aria-label={t`Invitation`}
          className="w-full rounded-lg border border-line bg-surface px-6 py-5 shadow-card"
        >
          <Form layout="vertical" component="div">
            <div className="max-w-[440px]">
              <Form.Item
                label={t`Email address`}
                htmlFor="invite-member-email"
                required
              >
                <Input
                  id="invite-member-email"
                  placeholder={t`Enter email address`}
                  value={inviteEmail}
                  onChange={(e) => setInviteEmail(e.target.value)}
                />
              </Form.Item>
            </div>

            {/* An invite starts from a full grant, which is never gated, so it can be sent as it
                is without the licence; only narrowing it needs one. */}
            <AccessEditor
              value={invitePermissions}
              onChange={setInvitePermissions}
              help={t`An invitation starts with full access.`}
              fullAccessOnly={rbacLocked}
              columns={3}
            />
          </Form>
        </section>
      </FullDrawer>

      <FullDrawer
        open={apiKeyDrawerOpen}
        onClose={resetApiKeyDrawer}
        backLabel={t`Team & API keys`}
        copyLink={false}
        ariaLabel={t`Create API Key`}
        barTitle={
          <span data-drawer-title className="truncate text-sm font-semibold text-ink">
            {t`Create API Key`}
          </span>
        }
        // Two states share the drawer: the creation form, then the one-time token. Once the
        // token is on screen there is nothing left to submit or to cancel, so topActions
        // collapses to a single Close — which is also what discards the token.
        topActions={
          apiKeyToken ? (
            <Button type="primary" onClick={resetApiKeyDrawer}>
              {t`Close`}
            </Button>
          ) : (
            <>
              <Button onClick={resetApiKeyDrawer}>{t`Cancel`}</Button>
              <Button
                type="primary"
                onClick={handleCreateApiKey}
                loading={creatingApiKey}
                disabled={rbacLocked && !grantsFullPermissions(apiKeyPermissions)}
              >
                {t`Create API Key`}
              </Button>
            </>
          )
        }
      >
        {!apiKeyToken ? (
          <section
            aria-label={t`Key settings`}
            className="w-full rounded-lg border border-line bg-surface px-6 py-5 shadow-card"
          >
            <Form layout="vertical" component="div">
              {/* Same rule as the invitation: a key starts from full access, which is never
                  gated; scoping it down needs the licence. */}
              <ApiKeyForm
                name={apiKeyName}
                onNameChange={setApiKeyName}
                permissions={apiKeyPermissions}
                onPermissionsChange={setApiKeyPermissions}
                fieldId="create-api-key-name"
                accessHelp={t`A new key starts with full access.`}
                fullAccessOnly={rbacLocked}
                columns={3}
              />
            </Form>
          </section>
        ) : (
          <div className="mx-auto w-full max-w-[720px]">
            <section
              aria-label={t`API key created`}
              className="flex flex-col gap-4 rounded-lg border border-line bg-surface px-6 py-5 shadow-card"
            >
              {createdKeyEmail ? (
                <div className="font-mono text-xs text-ink-2">{createdKeyEmail}</div>
              ) : null}
              <Alert
                title={t`API Key Created Successfully`}
                description={t`This token will only be displayed once. Please save it in a secure location. It cannot be retrieved again.`}
                type="warning"
                showIcon
              />
              <Form layout="vertical" component="div">
                <Form.Item label={t`API Token`} htmlFor="created-api-key-token">
                  <div className="flex items-start gap-2">
                    <Input.TextArea
                      id="created-api-key-token"
                      value={apiKeyToken}
                      autoSize={{ minRows: 3, maxRows: 5 }}
                      readOnly
                    />
                    <Button
                      type={tokenCopied ? 'default' : 'primary'}
                      icon={
                        tokenCopied ? (
                          <Check size={14} aria-hidden="true" />
                        ) : (
                          <Copy size={14} aria-hidden="true" />
                        )
                      }
                      onClick={handleCopyToken}
                    >
                      {tokenCopied ? t`Copied` : t`Copy`}
                    </Button>
                  </div>
                </Form.Item>
              </Form>
            </section>
          </div>
        )}
      </FullDrawer>

      <EditPermissionsDrawer
        open={permissionsDrawerOpen}
        member={editingMember}
        workspaceId={workspaceId}
        onClose={handlePermissionsDrawerClose}
        onSuccess={handlePermissionsSuccess}
      />
    </>
  )
}
