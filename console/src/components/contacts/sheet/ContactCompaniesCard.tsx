import { useState } from 'react'
import { Button, Dropdown, Tooltip } from 'antd'
import type { MenuProps } from 'antd'
import { ExternalLink, MoreHorizontal, Pencil, Plus, Star, Unlink } from 'lucide-react'
import { useNavigate } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import dayjs from '../../../lib/dayjs'
import type { ContactCompany } from '../../../services/api/companies'
import type { Contact } from '../../../services/api/contacts'
import type { Workspace } from '../../../services/api/types'
import { Panel, Pill, useNumberFormat } from '../../layout'
import { CompanyAvatar } from '../../companies/CompanyAvatar'
import { useCompanyLinkActions, type LinkTarget } from '../../companies/useCompanyLinkActions'
import { contactDisplayName } from '../contactDisplay'
import { LinkCompanyModal } from './LinkCompanyModal'
import { CountBadge } from './SheetSection'

/** The Liquid tag of the primary company, outside the messages: braces are ICU syntax. */
const COMPANY_TAG = '{{ contact.company }}'

export interface ContactCompaniesCardProps {
  workspace: Workspace
  contact: Contact
  canWrite: boolean
}

/** The companies of the contact, in the API's order (the effective primary first). */
export function ContactCompaniesCard({ workspace, contact, canWrite }: ContactCompaniesCardProps) {
  const { t } = useLingui()
  const { int } = useNumberFormat()
  const navigate = useNavigate()
  const actions = useCompanyLinkActions(workspace.id)
  const [linking, setLinking] = useState(false)
  const links = contact.companies ?? []
  const timezone = workspace.settings?.timezone || 'UTC'

  const openCompany = (companyId: string) =>
    navigate({
      to: '/console/workspace/$workspaceId/companies',
      params: { workspaceId: workspace.id },
      search: { company: companyId }
    })

  const targetOf = (link: ContactCompany): LinkTarget => ({
    companyId: link.company_id,
    companyName: link.name,
    contactId: contact.id,
    contactLabel: contactDisplayName(contact) || contact.email,
    role: link.role
  })

  const menu = (link: ContactCompany): MenuProps['items'] => [
    {
      key: 'open',
      icon: <ExternalLink size={14} aria-hidden="true" />,
      label: t`Open the company`,
      onClick: () => openCompany(link.company_id)
    },
    ...(canWrite
      ? [
          // The primary taken as the oldest link can still be chosen, so that it stays.
          ...(link.is_primary && link.primary_explicit
            ? []
            : [
                {
                  key: 'primary',
                  icon: <Star size={14} aria-hidden="true" />,
                  label: t`Set as primary`,
                  onClick: () => actions.setPrimary(targetOf(link))
                }
              ]),
          {
            key: 'role',
            icon: <Pencil size={14} aria-hidden="true" />,
            label: t`Edit the role…`,
            onClick: () => actions.editRole(targetOf(link))
          },
          { type: 'divider' as const },
          {
            key: 'unlink',
            icon: <Unlink size={14} aria-hidden="true" />,
            label: t`Remove the link`,
            danger: true,
            onClick: () => actions.confirmUnlink(targetOf(link))
          }
        ]
      : [])
  ]

  return (
    <Panel
      flush
      title={
        <span className="flex items-center gap-1.5">
          {t`Companies`}
          <CountBadge count={int(links.length)} />
        </span>
      }
      extra={
        canWrite ? (
          <Tooltip title={t`Link to a company`}>
            <Button
              type="text"
              size="small"
              aria-label={t`Link to a company`}
              icon={<Plus size={14} aria-hidden="true" />}
              onClick={() => setLinking(true)}
            />
          </Tooltip>
        ) : undefined
      }
    >
      {links.length === 0 ? (
        <div className="flex flex-col items-start gap-2 px-3.5 py-3 text-sm text-ink-3">
          {t`This contact is not linked to any company.`}
          {canWrite ? (
            <Button size="small" icon={<Plus size={14} aria-hidden="true" />} onClick={() => setLinking(true)}>
              {t`Link to a company`}
            </Button>
          ) : null}
        </div>
      ) : (
        <ul className="m-0 list-none p-0">
          {links.map((link) => {
            const since = dayjs(link.created_at).tz(timezone).format('ll')
            return (
              <li
                key={link.company_id}
                data-contact-company={link.company_id}
                className="flex flex-col gap-0.5 border-b border-line-soft py-2 pr-2 pl-3.5 last:border-b-0"
              >
                <div className="flex min-h-6 items-center gap-2 text-sm">
                  <CompanyAvatar name={link.name} />
                  <button
                    type="button"
                    onClick={() => openCompany(link.company_id)}
                    className="min-w-0 flex-1 cursor-pointer truncate border-0 bg-transparent p-0 text-left font-medium text-ink hover:text-primary-700"
                  >
                    {link.name}
                  </button>
                  {link.is_primary ? (
                    <Tooltip
                      title={
                        link.primary_explicit
                          ? t`Primary company: the one of the emails (${COMPANY_TAG}) and of the « primary company » conditions.`
                          : t`No primary company chosen: the oldest link stands in for it.`
                      }
                    >
                      <span className="flex">
                        <Pill tone="primary" dot={false} icon={<Star size={12} aria-hidden="true" />}>
                          {t`Primary`}
                        </Pill>
                      </span>
                    </Tooltip>
                  ) : null}
                  <Dropdown menu={{ items: menu(link) }} trigger={['click']} placement="bottomRight">
                    <Button
                      type="text"
                      size="small"
                      aria-label={t`Actions for ${link.name}`}
                      icon={<MoreHorizontal size={14} aria-hidden="true" />}
                    />
                  </Dropdown>
                </div>
                <div className="flex min-w-0 items-center gap-1.5 pl-8 text-xs text-ink-3">
                  {link.role ? <span className="truncate text-ink-2">{link.role}</span> : <span>{t`No role`}</span>}
                  <span aria-hidden="true">·</span>
                  <span className="shrink-0">{t`since ${since}`}</span>
                </div>
              </li>
            )
          })}
        </ul>
      )}
      {actions.roleModal}
      {canWrite ? (
        <LinkCompanyModal open={linking} workspace={workspace} contact={contact} onClose={() => setLinking(false)} />
      ) : null}
    </Panel>
  )
}
