import { useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Alert, App, Button, Checkbox, Form, Input, Modal, Select } from 'antd'
import { Plus } from 'lucide-react'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import { companiesApi, COMPANY_LINK_SUCCESS, type Company } from '../../../services/api/companies'
import { ApiError } from '../../../services/api/errors'
import type { Contact } from '../../../services/api/contacts'
import type { Workspace } from '../../../services/api/types'
import { CompanyAvatar } from '../../companies/CompanyAvatar'
import { CompanyUpsertDrawer } from '../../companies/CompanyUpsertDrawer'
import { companyKeys, invalidateAfterCompanyChange } from '../../companies/companyQueryKeys'
import { useLinkFailureMessage } from '../../companies/useCompanyLinkActions'

/** The most companies one contact can be linked to. */
export const MAX_COMPANIES_PER_CONTACT = 50
const SEARCH_DEBOUNCE_MS = 300
/** The Liquid tag of the primary company, outside the messages: braces are ICU syntax. */
const COMPANY_TAG = '{{ contact.company }}'

interface FormValues {
  company_id: string
  role?: string
  primary?: boolean
}

export interface LinkCompanyModalProps {
  open: boolean
  workspace: Workspace
  contact: Contact
  onClose: () => void
}

/** Links the contact to a company picked by a search, or created on the spot. */
export function LinkCompanyModal({ open, workspace, contact, onClose }: LinkCompanyModalProps) {
  const { t } = useLingui()
  const { message } = App.useApp()
  const queryClient = useQueryClient()
  const failure = useLinkFailureMessage()
  const [form] = Form.useForm<FormValues>()
  const [saving, setSaving] = useState(false)
  const [creating, setCreating] = useState(false)
  // A company created here, shown in the picker even before a search finds it.
  const [created, setCreated] = useState<Company | null>(null)
  const workspaceId = workspace.id
  const links = contact.companies ?? []
  const linked = new Set(links.map((link) => link.company_id))
  const primary = links.find((link) => link.is_primary)
  const full = links.length >= MAX_COMPANIES_PER_CONTACT

  const [searchInput, setSearchInput] = useState('')
  const [search, setSearch] = useState('')
  const timer = useRef<number | undefined>(undefined)
  useEffect(() => {
    timer.current = window.setTimeout(() => setSearch(searchInput.trim()), SEARCH_DEBOUNCE_MS)
    return () => window.clearTimeout(timer.current)
  }, [searchInput])

  const picker = useQuery({
    queryKey: companyKeys.picker(workspaceId, search),
    queryFn: () => companiesApi.list({ workspace_id: workspaceId, search: search || undefined, with_stats: true, limit: 20 }),
    enabled: open && !full
  })
  const found = picker.data?.companies ?? []
  const companies = created && !found.some((company) => company.id === created.id) ? [created, ...found] : found

  const close = () => {
    setCreated(null)
    setSearchInput('')
    onClose()
  }

  const submit = async () => {
    const values = await form.validateFields().catch(() => null)
    if (!values) return
    setSaving(true)
    try {
      const { results } = await companiesApi.link({
        workspace_id: workspaceId,
        company_id: values.company_id,
        contacts: [{ contact_id: contact.id }],
        role: values.role?.trim() ? values.role : undefined,
        // Unchecked, the key stays out: a contact with no company gets this one as its primary company,
        // one that has companies keeps its primary.
        set_primary: values.primary ? true : undefined
      })
      if (!COMPANY_LINK_SUCCESS.includes(results[0]?.status)) {
        message.error(failure(results[0]))
        return
      }
      const name = companies.find((company) => company.id === values.company_id)?.name ?? ''
      message.success(t`Linked to ${name}.`)
      invalidateAfterCompanyChange(queryClient, workspaceId)
      close()
    } catch (error) {
      if (error instanceof ApiError && error.status === 404) {
        message.error(t`This company no longer exists.`)
        form.setFieldValue('company_id', undefined)
        invalidateAfterCompanyChange(queryClient, workspaceId)
      } else message.error((error as Error).message)
    } finally {
      setSaving(false)
    }
  }

  const today = primary?.name ?? t`none`

  return (
    <>
      <Modal
        title={t`Link to a company`}
        open={open}
        onCancel={close}
        onOk={submit}
        okText={t({ message: 'Link', context: 'action' })}
        cancelText={t`Cancel`}
        okButtonProps={{ disabled: full }}
        confirmLoading={saving}
        destroyOnHidden
      >
        {full ? (
          <Alert
            type="warning"
            showIcon
            title={t`This contact is already linked to the most companies a contact can have (50). Remove a link first.`}
          />
        ) : (
          <Form form={form} layout="vertical" preserve={false}>
            <Form.Item
              name="company_id"
              label={t`Company`}
              rules={[{ required: true, message: t`Choose a company.` }]}
            >
              <Select
                showSearch
                filterOption={false}
                searchValue={searchInput}
                onSearch={setSearchInput}
                loading={picker.isFetching}
                placeholder={t`Search by name or domain`}
                notFoundContent={picker.isFetching ? null : t`No company found.`}
                options={companies.map((company) => ({
                  value: company.id,
                  label: company.name,
                  disabled: linked.has(company.id),
                  company
                }))}
                optionRender={(option) => {
                  const company = option.data.company as Company
                  const count = company.stats?.contact_count ?? 0
                  return (
                    <span className="flex items-center gap-2">
                      <CompanyAvatar name={company.name} />
                      <span className="flex min-w-0 flex-col leading-tight">
                        <span className="truncate">{company.name}</span>
                        <span className="truncate text-xs text-ink-3">
                          {[company.primary_domain, plural(count, { one: '# contact', other: '# contacts' }), linked.has(company.id) ? t`already linked` : null]
                            .filter(Boolean)
                            .join(' · ')}
                        </span>
                      </span>
                    </span>
                  )
                }}
                popupRender={(menu) => (
                  <>
                    {menu}
                    <div className="border-t border-line-soft px-1 pt-1">
                      <Button
                        type="text"
                        block
                        icon={<Plus size={14} aria-hidden="true" />}
                        onClick={() => setCreating(true)}
                      >
                        {t`Create a company`}
                      </Button>
                    </div>
                  </>
                )}
              />
            </Form.Item>
            <Form.Item
              name="role"
              label={t`Role in this company`}
              extra={t`Optional. Readable in emails and filterable in segments.`}
              rules={[{ max: 100, message: t`At most 100 characters.` }]}
            >
              <Input placeholder={t`e.g. Head of purchasing`} />
            </Form.Item>
            <Form.Item
              name="primary"
              valuePropName="checked"
              extra={t`Today: ${today}. The primary company fills ${COMPANY_TAG} in emails.`}
            >
              <Checkbox>{t`Make it their primary company`}</Checkbox>
            </Form.Item>
          </Form>
        )}
      </Modal>
      {creating ? (
        <CompanyUpsertDrawer
          workspace={workspace}
          workspaceId={workspaceId}
          onClose={() => setCreating(false)}
          // The company exists already: pick it rather than open its sheet.
          onOpenCompany={async (id) => {
            setCreating(false)
            try {
              const { company } = await companiesApi.get({ workspace_id: workspaceId, id })
              setCreated(company)
              form.setFieldValue('company_id', company.id)
            } catch (error) {
              message.error((error as Error).message)
            }
          }}
          onSaved={(company) => {
            setCreating(false)
            setCreated(company)
            form.setFieldValue('company_id', company.id)
            invalidateAfterCompanyChange(queryClient, workspaceId)
          }}
        />
      ) : null}
    </>
  )
}
