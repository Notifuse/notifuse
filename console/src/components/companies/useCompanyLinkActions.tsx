import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { App, Form, Input, Modal } from 'antd'
import { useLingui } from '@lingui/react/macro'
import { companiesApi, COMPANY_LINK_SUCCESS, type CompanyLinkResult } from '../../services/api/companies'
import { ApiError } from '../../services/api/errors'
import { invalidateAfterCompanyChange } from './companyQueryKeys'

/** One link between a contact and a company, as the screens act on it. */
export interface LinkTarget {
  companyId: string
  companyName: string
  contactId: string
  /** The contact's email or name, for the messages. */
  contactLabel: string
  role?: string
}

/** The sentence of a failed company write: a 404 means the company is gone (deleted or being deleted). */
export function useCompanyWriteError() {
  const { t } = useLingui()
  return (error: unknown): string =>
    error instanceof ApiError && error.status === 404 ? t`This company no longer exists.` : (error as Error).message
}

/** The sentence of a link result that did not do what was asked. */
export function useLinkFailureMessage() {
  const { t } = useLingui()
  return (result: CompanyLinkResult | undefined): string => {
    switch (result?.status) {
      case 'contact_not_found':
        // Designated by an email, the contact was usually never created.
        return result.contact_id ? t`This contact no longer exists.` : t`No contact has this email.`
      case 'contact_identity_conflict':
        return t`The contact's ID and email designate two different contacts.`
      case 'too_many_companies':
        return t`This contact is already linked to the most companies a contact can have (50).`
      default:
        return result?.error || t`The link could not be saved.`
    }
  }
}

/**
 * The actions on one existing link, shared by the contact's companies card and the company's
 * contacts tab: make it the primary company, change the role, remove it. Each refreshes the
 * screens a link shows in.
 */
export function useCompanyLinkActions(workspaceId: string) {
  const { t } = useLingui()
  const { message, modal } = App.useApp()
  const queryClient = useQueryClient()
  const failure = useLinkFailureMessage()
  const [roleTarget, setRoleTarget] = useState<LinkTarget | null>(null)
  const [saving, setSaving] = useState(false)
  const [form] = Form.useForm<{ role: string }>()

  const writeError = useCompanyWriteError()
  const refresh = () => invalidateAfterCompanyChange(queryClient, workspaceId)

  // The three 404s of companies.setPrimary, by the server's message.
  const notFound = (error: unknown): string | undefined => {
    if (!(error instanceof ApiError) || error.status !== 404) return undefined
    if (error.message === 'Company not found') return t`This company no longer exists.`
    if (error.message === 'Contact not found') return t`This contact no longer exists.`
    return t`This contact is no longer linked to this company.`
  }

  const setPrimary = async (target: LinkTarget) => {
    try {
      await companiesApi.setPrimary({ workspace_id: workspaceId, company_id: target.companyId, contact_id: target.contactId })
      const name = target.companyName
      message.success(t`${name} is now the primary company.`)
    } catch (error) {
      message.error(notFound(error) ?? (error as Error).message)
    }
    refresh()
  }

  const unlink = async (target: LinkTarget) => {
    try {
      const { results } = await companiesApi.unlink({
        workspace_id: workspaceId,
        company_id: target.companyId,
        contacts: [{ contact_id: target.contactId }]
      })
      // not_linked: already removed elsewhere, which is what was asked.
      if (COMPANY_LINK_SUCCESS.includes(results[0]?.status)) {
        const name = target.companyName
        message.success(t`Link to ${name} removed.`)
      } else message.error(failure(results[0]))
    } catch (error) {
      message.error(writeError(error))
    }
    refresh()
  }

  // The link and its role go; the contact and the company stay.
  const confirmUnlink = (target: LinkTarget) => {
    const company = target.companyName
    const contact = target.contactLabel
    modal.confirm({
      title: t`Remove the link to ${company}?`,
      content: t`${contact} will no longer be linked to ${company}, and the role is lost. The contact and the company stay.`,
      okText: t`Remove`,
      okButtonProps: { danger: true },
      cancelText: t`Cancel`,
      onOk: () => unlink(target)
    })
  }

  const editRole = (target: LinkTarget) => {
    form.setFieldsValue({ role: target.role ?? '' })
    setRoleTarget(target)
  }

  const saveRole = async () => {
    if (!roleTarget) return
    const values = await form.validateFields().catch(() => null)
    if (!values) return
    const { role } = values
    setSaving(true)
    try {
      // No set_primary: the role alone changes, the primary company stays.
      const { results } = await companiesApi.link({
        workspace_id: workspaceId,
        company_id: roleTarget.companyId,
        contacts: [{ contact_id: roleTarget.contactId }],
        role: role.trim() === '' ? null : role
      })
      const status = results[0]?.status
      if (status === 'linked') {
        message.warning(t`The link had been removed in the meantime: it is created again, with this role.`)
      } else if (COMPANY_LINK_SUCCESS.includes(status)) {
        message.success(t`Role saved.`)
      } else {
        message.error(failure(results[0]))
        return
      }
      setRoleTarget(null)
    } catch (error) {
      message.error(writeError(error))
    } finally {
      setSaving(false)
      refresh()
    }
  }

  const roleCompany = roleTarget?.companyName ?? ''
  const roleContact = roleTarget?.contactLabel ?? ''
  const roleModal = (
    <Modal
      title={t`Role of ${roleContact} at ${roleCompany}`}
      open={!!roleTarget}
      onCancel={() => setRoleTarget(null)}
      onOk={saveRole}
      okText={t`Save`}
      cancelText={t`Cancel`}
      confirmLoading={saving}
      destroyOnHidden
    >
      <Form form={form} layout="vertical" preserve={false}>
        <Form.Item
          name="role"
          label={t`Role in this company`}
          extra={t`Leave empty to remove the role.`}
          rules={[{ max: 100, message: t`At most 100 characters.` }]}
        >
          <Input placeholder={t`e.g. Head of purchasing`} autoFocus />
        </Form.Item>
      </Form>
    </Modal>
  )

  return { setPrimary, unlink, confirmUnlink, editRole, roleModal }
}
