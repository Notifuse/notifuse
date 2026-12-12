import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Alert, App, Form, Input, Modal } from 'antd'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import { companiesApi, COMPANY_LINK_SUCCESS, type CompanyLinkResult } from '../../services/api/companies'
import { invalidateAfterCompanyChange } from './companyQueryKeys'
import { useCompanyWriteError, useLinkFailureMessage } from './useCompanyLinkActions'
import { parseEmails } from './parseEmails'

/** The most contacts one companies.link request takes. */
export const MAX_LINKED_CONTACTS = 1000

export interface LinkContactsModalProps {
  open: boolean
  workspaceId: string
  companyId: string
  companyName: string
  onClose: () => void
}

/** Links contacts, given by their emails, to a company, then lists those it could not link. */
export function LinkContactsModal({ open, workspaceId, companyId, companyName, onClose }: LinkContactsModalProps) {
  const { t } = useLingui()
  const { message } = App.useApp()
  const queryClient = useQueryClient()
  const failure = useLinkFailureMessage()
  const writeError = useCompanyWriteError()
  const [form] = Form.useForm<{ emails: string; role?: string }>()
  const [saving, setSaving] = useState(false)
  const [failed, setFailed] = useState<CompanyLinkResult[]>([])

  const close = () => {
    setFailed([])
    onClose()
  }

  const failedCount = failed.length

  const submit = async () => {
    // A refused field shows its message; nothing is sent.
    const values = await form.validateFields().catch(() => null)
    if (!values) return
    const { emails } = parseEmails(values.emails ?? '')
    setSaving(true)
    try {
      const { results } = await companiesApi.link({
        workspace_id: workspaceId,
        company_id: companyId,
        contacts: emails.map((email) => ({ email })),
        // Left out keeps the role of the contacts already linked.
        ...(values.role?.trim() ? { role: values.role } : {})
      })
      const done = results.filter((result) => COMPANY_LINK_SUCCESS.includes(result.status)).length
      const notDone = results.filter((result) => !COMPANY_LINK_SUCCESS.includes(result.status))
      if (done > 0) {
        message.success(
          plural(done, { one: `# contact linked to ${companyName}.`, other: `# contacts linked to ${companyName}.` })
        )
      }
      invalidateAfterCompanyChange(queryClient, workspaceId)
      if (notDone.length === 0) {
        form.resetFields()
        close()
        return
      }
      // The window stays open on those it could not link, and the field keeps only them.
      setFailed(notDone)
      form.setFieldsValue({ emails: notDone.map((result) => result.email ?? '').filter(Boolean).join('\n') })
    } catch (error) {
      message.error(writeError(error))
    } finally {
      setSaving(false)
    }
  }

  return (
    <Modal
      title={t`Link contacts to ${companyName}`}
      open={open}
      onCancel={close}
      onOk={submit}
      okText={t({ message: 'Link', context: 'action' })}
      cancelText={t`Cancel`}
      confirmLoading={saving}
      destroyOnHidden
    >
      <Form form={form} layout="vertical" preserve={false}>
        <Form.Item
          name="emails"
          label={t`Emails of the contacts`}
          extra={t`One per line, or separated by commas. The contacts must already exist. A contact with no company gets this one as its primary company; the others keep theirs.`}
          rules={[
            {
              validator: (_, value: string | undefined) => {
                const { emails, invalid } = parseEmails(value ?? '')
                if (invalid.length > 0) {
                  const list = invalid.slice(0, 3).join(', ')
                  return Promise.reject(new Error(t`Not an email: ${list}`))
                }
                if (emails.length === 0) return Promise.reject(new Error(t`Enter at least one email.`))
                if (emails.length > MAX_LINKED_CONTACTS) {
                  const count = emails.length
                  return Promise.reject(new Error(t`${count} emails: at most ${MAX_LINKED_CONTACTS} at a time.`))
                }
                return Promise.resolve()
              }
            }
          ]}
        >
          <Input.TextArea rows={6} placeholder="claire.martin@example.com" autoFocus />
        </Form.Item>
        <Form.Item
          name="role"
          label={t`Role in this company`}
          extra={t`Optional. Left empty, the contacts already linked keep their role.`}
          rules={[{ max: 100, message: t`At most 100 characters.` }]}
        >
          <Input placeholder={t`e.g. Head of purchasing`} />
        </Form.Item>
      </Form>
      {failed.length > 0 ? (
        <Alert
          type="warning"
          showIcon
          title={plural(failedCount, { one: '# contact was not linked:', other: '# contacts were not linked:' })}
          description={
            <ul className="m-0 flex list-none flex-col gap-1 p-0">
              {failed.map((result, index) => (
                <li key={`${result.email ?? result.contact_id}-${index}`} className="text-sm">
                  <span className="font-medium">{result.email ?? result.contact_id}</span> · {failure(result)}
                </li>
              ))}
            </ul>
          }
        />
      ) : null}
    </Modal>
  )
}
