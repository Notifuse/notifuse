import { api } from './client'

/** The figures of a company's card, over the contacts linked to it. */
export interface CompanyStats {
  contact_count: number
  /** The contacts whose effective primary company it is. */
  primary_contact_count: number
  last_linked_at?: string
}

export type CompanyCustomFieldKey =
  | `custom_string_${1 | 2 | 3 | 4 | 5}`
  | `custom_number_${1 | 2 | 3 | 4 | 5}`
  | `custom_datetime_${1 | 2 | 3 | 4 | 5}`
  | `custom_json_${1 | 2 | 3 | 4 | 5}`

/** A company as the API answers it: a field stored as NULL is left out. */
export interface Company extends Partial<Record<CompanyCustomFieldKey, unknown>> {
  id: string
  name: string
  external_id?: string
  industry?: string
  employee_count?: number
  annual_revenue?: number
  phone?: string
  address_line_1?: string
  address_line_2?: string
  postcode?: string
  city?: string
  state?: string
  country?: string
  created_at: string
  updated_at: string
  /** The company's domains, the primary one first. */
  domains?: string[]
  primary_domain?: string
  stats?: CompanyStats
}

/**
 * The fields of an upsert: a field left out keeps its stored value, null clears it. `domains`,
 * when given, replaces the whole list.
 */
export type CompanyInput = { id?: string; name?: string; domains?: string[]; primary_domain?: string } & {
  [K in Exclude<keyof Company, 'id' | 'name' | 'domains' | 'primary_domain' | 'created_at' | 'updated_at' | 'stats'>]?:
    | Company[K]
    | null
}

export interface ListCompaniesRequest {
  workspace_id: string
  /** Name, external ID or domain containing this text. */
  search?: string
  domain?: string
  external_id?: string
  with_stats?: boolean
  /** Asks, on the first page, for the number of companies the filters match. */
  with_total?: boolean
  limit?: number
  cursor?: string
}

export interface ListCompaniesResponse {
  companies: Company[]
  next_cursor?: string
  /** Given on the first page when with_total is set. */
  total?: number
}

export interface UpsertCompanyResponse {
  company: Company
  created: boolean
}

/** A contact of a link request: by its id, or the email it holds. */
export type CompanyLinkContact = { contact_id: string } | { email: string }

export type CompanyLinkStatus =
  | 'linked'
  | 'updated'
  | 'unchanged'
  | 'unlinked'
  | 'not_linked'
  | 'contact_not_found'
  | 'contact_identity_conflict'
  | 'too_many_companies'
  | 'error'

/** The outcome of one contact of companies.link, companies.unlink or companies.setPrimary. */
export interface CompanyLinkResult {
  contact_id?: string
  email?: string
  status: CompanyLinkStatus
  error?: string
}

export interface LinkCompanyRequest {
  workspace_id: string
  company_id: string
  contacts: CompanyLinkContact[]
  /** Left out keeps the role of an existing link; null or an empty text clears it. */
  role?: string | null
  /** Left out keeps the contact's primary company. */
  set_primary?: boolean
}

/** The statuses of a link or an unlink that did what was asked. */
export const COMPANY_LINK_SUCCESS: readonly CompanyLinkStatus[] = ['linked', 'updated', 'unchanged', 'unlinked', 'not_linked']

/** A contact's link to a company, as the contact reads return it (the effective primary first). */
export interface ContactCompany {
  company_id: string
  external_id?: string
  name: string
  /** The company's primary domain. */
  domain?: string
  role?: string
  /** This company is the contact's effective primary, chosen or the oldest link. */
  is_primary: boolean
  /** The primary was chosen on this link, rather than taken as the oldest. */
  primary_explicit: boolean
  source: string
  created_at: string
}

/** The error body of a 409 on companies.upsert. */
export interface CompanyConflict {
  error: string
  /** The company that already exists (create_only), or the one that owns `domain`. */
  company_id?: string
  domain?: string
}

const query = (params: object) => {
  const search = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === '' || value === false) continue
    search.append(key, String(value))
  }
  return search.toString()
}

export const companiesApi = {
  list: (params: ListCompaniesRequest): Promise<ListCompaniesResponse> =>
    api.get<ListCompaniesResponse>(`/api/companies.list?${query(params)}`),

  /** One company with its stats, by its id; 404 when absent or being deleted. */
  get: (params: { workspace_id: string; id: string }): Promise<{ company: Company }> =>
    api.get<{ company: Company }>(`/api/companies.get?${query(params)}`),

  /** create_only refuses, with a 409 naming it, a company the external ID or first domain designates. */
  upsert: (params: { workspace_id: string; company: CompanyInput; create_only?: boolean }): Promise<UpsertCompanyResponse> =>
    api.post<UpsertCompanyResponse>('/api/companies.upsert', {
      workspace_id: params.workspace_id,
      company: params.company,
      ...(params.create_only ? { create_only: true } : {})
    }),

  /** Starts the deletion: the company is hidden at once, its links removed in the background. */
  delete: (params: { workspace_id: string; id: string }): Promise<{ status: 'deleting' }> =>
    api.post<{ status: 'deleting' }>('/api/companies.delete', params),

  link: (params: LinkCompanyRequest): Promise<{ results: CompanyLinkResult[] }> =>
    api.post<{ results: CompanyLinkResult[] }>('/api/companies.link', {
      workspace_id: params.workspace_id,
      company_id: params.company_id,
      contacts: params.contacts,
      ...(params.role !== undefined ? { role: params.role === null || params.role.trim() === '' ? null : params.role.trim() } : {}),
      ...(params.set_primary !== undefined ? { set_primary: params.set_primary } : {})
    }),

  unlink: (params: { workspace_id: string; company_id: string; contacts: CompanyLinkContact[] }): Promise<{ results: CompanyLinkResult[] }> =>
    api.post<{ results: CompanyLinkResult[] }>('/api/companies.unlink', params),

  /** 404 when the company or the contact is unknown, or the contact is not linked to it. */
  setPrimary: (params: { workspace_id: string; company_id: string; contact_id: string }): Promise<CompanyLinkResult> =>
    api.post<CompanyLinkResult>('/api/companies.setPrimary', params)
}
