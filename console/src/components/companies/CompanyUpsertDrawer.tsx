import { useEffect, useRef, useState } from 'react'
import { Alert, Button, DatePicker, Drawer, Form, Input, InputNumber, Select, Space } from 'antd'
import { useLingui } from '@lingui/react/macro'
import dayjs from '../../lib/dayjs'
import {
  companiesApi,
  type Company,
  type CompanyConflict,
  type CompanyCustomFieldKey,
  type CompanyInput
} from '../../services/api/companies'
import { companyInputOf, empty, type CompanyFormValues as FormValues } from './companyInput'
import { ApiError } from '../../services/api/errors'
import type { Workspace } from '../../services/api/types'
import {
  COMPANY_FIXED_FIELDS,
  customFieldKind,
  shownCompanyCustomFields,
  useCompanyFieldLabels
} from './companyFields'

/** The most domains one company holds (domain.MaxDomainsPerCompany). */
export const MAX_COMPANY_DOMAINS = 100

/** A refusal the drawer shows: on a field, or above the form with a link to the company found. */
interface Refusal {
  field?: 'name' | 'domains'
  text: string
  /** The company found: « Open it » opens its sheet. */
  companyId?: string
}

export interface CompanyUpsertDrawerProps {
  workspace: Workspace | undefined
  workspaceId: string
  /** The company to edit; absent, the drawer creates one (create_only: never an existing one). */
  company?: Company
  /** Opens on the domains, from the « + » of the sheet's Domains section. */
  focus?: 'domains'
  onClose: () => void
  onSaved: (company: Company, created: boolean) => void
  onOpenCompany: (id: string) => void
}


function initialValues(company: Company | undefined, customKeys: CompanyCustomFieldKey[]): FormValues {
  if (!company) return { domains: [] }
  const values: FormValues = {
    name: company.name,
    external_id: company.external_id,
    domains: company.domains ?? [],
    primary_domain: company.primary_domain
  }
  for (const key of COMPANY_FIXED_FIELDS) values[key] = company[key]
  for (const key of customKeys) {
    const value = company[key]
    if (empty(value)) continue
    const kind = customFieldKind(key)
    values[key] = kind === 'datetime' ? dayjs(value as string) : kind === 'json' ? JSON.stringify(value, null, 2) : value
  }
  return values
}

/** Creates a company, or edits one by its id: name, external ID, domains, fields, named custom fields. */
export function CompanyUpsertDrawer({
  workspace,
  workspaceId,
  company,
  focus,
  onClose,
  onSaved,
  onOpenCompany
}: CompanyUpsertDrawerProps) {
  const { t } = useLingui()
  const labels = useCompanyFieldLabels(workspace)
  const [form] = Form.useForm<FormValues>()
  const [saving, setSaving] = useState(false)
  const [refusal, setRefusal] = useState<Refusal | null>(null)
  const domainsRef = useRef<HTMLDivElement>(null)
  // The named custom fields, and any other the company holds a value in.
  const customKeys = company
    ? shownCompanyCustomFields(company, workspace)
    : shownCompanyCustomFields({ id: '', name: '', created_at: '', updated_at: '' }, workspace)
  const domains = Form.useWatch('domains', form) ?? []
  // « Edit {name} », the message the console already has.
  const name = company?.name ?? ''

  useEffect(() => {
    if (focus !== 'domains') return
    const timer = window.setTimeout(() => {
      domainsRef.current?.scrollIntoView({ block: 'center' })
      domainsRef.current?.querySelector<HTMLInputElement>('input')?.focus()
    }, 50)
    return () => window.clearTimeout(timer)
  }, [focus])

  // The name of the company a 409 designates, read again; undefined when it is gone since.
  const readCompanyName = async (id: string) => {
    try {
      return (await companiesApi.get({ workspace_id: workspaceId, id })).company.name
    } catch {
      return undefined
    }
  }

  const explain = async (error: unknown): Promise<Refusal> => {
    if (!(error instanceof ApiError)) return { text: (error as Error).message }
    const body = (error.data ?? {}) as Partial<CompanyConflict>
    if (error.status === 409 && body.company_id && body.domain) {
      const name = await readCompanyName(body.company_id)
      const domain = body.domain
      return name
        ? { field: 'domains', text: t`${domain} already belongs to ${name}.`, companyId: body.company_id }
        : { field: 'domains', text: t`${domain} belongs to a company being deleted. Try again in a moment.` }
    }
    if (error.status === 409 && body.company_id) {
      const name = await readCompanyName(body.company_id)
      return name
        ? { text: t`A company with this external ID or domain already exists: ${name}.`, companyId: body.company_id }
        : { text: t`A company with this external ID or domain is being deleted. Try again in a moment.` }
    }
    if (error.status === 409 && body.error === 'the identifiers designate different companies') {
      // On an edit, the company is designated by its id: the external ID or the first domain given
      // belongs to another company.
      return company
        ? { text: t`Another company already has this external ID or this first domain.` }
        : { text: t`The external ID and the first domain belong to two different companies.` }
    }
    if (error.status === 404) return { text: t`This company no longer exists.` }
    if (error.status === 400) {
      const text = error.message
      if (/domain|webmail/i.test(text)) return { field: 'domains', text }
      if (/name/i.test(text)) return { field: 'name', text }
    }
    return { text: error.message }
  }

  const save = async (values: FormValues) => {
    setRefusal(null)
    let input: CompanyInput
    try {
      input = companyInputOf(values, customKeys, company?.id)
    } catch {
      setRefusal({ text: t`A JSON field holds invalid JSON.` })
      return
    }
    setSaving(true)
    try {
      const response = await companiesApi.upsert({ workspace_id: workspaceId, company: input, create_only: !company })
      onSaved(response.company, response.created)
    } catch (error) {
      const found = await explain(error)
      setRefusal(found)
      if (found.field) form.setFields([{ name: found.field, errors: [found.text] }])
    } finally {
      setSaving(false)
    }
  }

  const customInput = (key: CompanyCustomFieldKey) => {
    switch (customFieldKind(key)) {
      case 'number':
        return <InputNumber style={{ width: '100%' }} />
      case 'datetime':
        return <DatePicker showTime style={{ width: '100%' }} />
      case 'json':
        return <Input.TextArea rows={3} />
      default:
        return <Input />
    }
  }

  return (
    <Drawer
      title={company ? t`Edit ${name}` : t`New company`}
      size={520}
      open
      onClose={onClose}
      destroyOnHidden
      extra={
        <Space>
          <Button onClick={onClose} disabled={saving}>
            {t`Cancel`}
          </Button>
          <Button type="primary" onClick={() => form.submit()} loading={saving}>
            {company ? t`Save` : t`Create`}
          </Button>
        </Space>
      }
    >
      {refusal && !refusal.field ? (
        <div className="mb-4">
          <Alert
            type="error"
            showIcon
            title={refusal.text}
            action={
              refusal.companyId ? (
                <Button size="small" onClick={() => onOpenCompany(refusal.companyId!)}>
                  {t`Open it`}
                </Button>
              ) : undefined
            }
          />
        </div>
      ) : null}
      <Form form={form} layout="vertical" initialValues={initialValues(company, customKeys)} onFinish={save}>
        <Form.Item
          name="name"
          label={t`Name`}
          rules={[{ required: true, whitespace: true, message: t`The company needs a name.` }]}
        >
          <Input autoFocus={focus !== 'domains'} />
        </Form.Item>
        <div ref={domainsRef}>
          <Form.Item
            name="domains"
            label={t`Domains`}
            extra={
              refusal?.field === 'domains' && refusal.companyId ? (
                <Button type="link" size="small" onClick={() => onOpenCompany(refusal.companyId!)}>
                  {t`Open that company`}
                </Button>
              ) : (
                t`Used for search and segments. A contact is linked by its domain only by an import that asks for it.`
              )
            }
            rules={[
              {
                validator: (_, value?: string[]) =>
                  (value?.length ?? 0) > MAX_COMPANY_DOMAINS
                    ? Promise.reject(new Error(t`At most ${MAX_COMPANY_DOMAINS} domains.`))
                    : Promise.resolve()
              }
            ]}
          >
            <Select mode="tags" tokenSeparators={[',', ' ']} open={false} suffixIcon={null} placeholder={t`acme.com`} />
          </Form.Item>
        </div>
        {/* Always registered, so that the primary domain is sent; shown once there are two domains. */}
        <Form.Item name="primary_domain" label={t`Primary domain`} hidden={domains.length < 2}>
          <Select allowClear options={domains.map((domain) => ({ value: domain, label: domain }))} />
        </Form.Item>
        <Form.Item name="external_id" label={t`External ID`} extra={t`The company's ID in your own system.`}>
          <Input />
        </Form.Item>
        {COMPANY_FIXED_FIELDS.map((key) => (
          <Form.Item key={key} name={key} label={labels.fixed[key]}>
            {key === 'employee_count' ? (
              <InputNumber style={{ width: '100%' }} min={0} precision={0} />
            ) : key === 'annual_revenue' ? (
              <InputNumber style={{ width: '100%' }} />
            ) : (
              <Input />
            )}
          </Form.Item>
        ))}
        {customKeys.map((key) => (
          <Form.Item
            key={key}
            name={key}
            label={labels.custom(key)}
            rules={
              customFieldKind(key) === 'json'
                ? [
                    {
                      validator: (_, value?: string) => {
                        if (!value || value.trim() === '') return Promise.resolve()
                        try {
                          JSON.parse(value)
                          return Promise.resolve()
                        } catch {
                          return Promise.reject(new Error(t`Invalid JSON.`))
                        }
                      }
                    }
                  ]
                : undefined
            }
          >
            {customInput(key)}
          </Form.Item>
        ))}
      </Form>
    </Drawer>
  )
}
