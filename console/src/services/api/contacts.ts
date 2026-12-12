import { api } from './client'
import type { ContactCompany } from './companies'

export interface ListContactsRequest {
  workspace_id: string
  // Optional filters
  email?: string
  external_id?: string
  first_name?: string
  last_name?: string
  full_name?: string
  phone?: string
  country?: string
  language?: string
  // Email, first, last or full name, or external ID containing this text.
  search?: string
  with_contact_lists?: boolean
  list_id?: string
  contact_list_status?: string
  segments?: string[]
  // Contacts linked to this company.
  company_id?: string
  // Adds each contact's companies (`companies`), the primary first.
  with_companies?: boolean
  // granted, denied, or unknown (no consent recorded)
  tracking_opens_consent?: TrackingConsentFilter
  tracking_clicks_consent?: TrackingConsentFilter
  // Pagination
  limit?: number
  cursor?: string
  // Set on the first page of an export: the server records contacts.export
  // once, for the audit log, and answers exactly as it would without it.
  export?: boolean
}

export type TrackingConsent = 'granted' | 'denied'
export type TrackingConsentFilter = TrackingConsent | 'unknown'

/** What designates one contact in a request: its id, or the email it holds. */
export type ContactDesignation = { contact_id: string; email?: undefined } | { email: string; contact_id?: undefined }

const CONTACT_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

/** Tells a contact's id from an email: the contact sheet's URL holds either. */
export const isContactID = (value: string): boolean => CONTACT_ID.test(value)

/** The designation of a contact the console holds: by its id, which its email may no longer match. */
export const designationOf = (contact: { id?: string; email: string }): ContactDesignation =>
  contact.id ? { contact_id: contact.id } : { email: contact.email }

export interface Contact {
  /** Never changes, while the email and the external ID can. */
  id: string
  email: string
  external_id?: string
  timezone?: string
  language?: string
  first_name?: string
  last_name?: string
  full_name?: string
  phone?: string
  address_line_1?: string
  address_line_2?: string
  country?: string
  postcode?: string
  state?: string
  job_title?: string

  custom_string_1?: string
  custom_string_2?: string
  custom_string_3?: string
  custom_string_4?: string
  custom_string_5?: string

  custom_number_1?: number
  custom_number_2?: number
  custom_number_3?: number
  custom_number_4?: number
  custom_number_5?: number

  custom_datetime_1?: string
  custom_datetime_2?: string
  custom_datetime_3?: string
  custom_datetime_4?: string
  custom_datetime_5?: string

  custom_json_1?: unknown
  custom_json_2?: unknown
  custom_json_3?: unknown
  custom_json_4?: unknown
  custom_json_5?: unknown

  // Consent to open and click tracking. Absent (or null when written) means
  // unknown: the workspace's setting for unknown consent applies.
  tracking_opens_consent?: TrackingConsent | null
  tracking_clicks_consent?: TrackingConsent | null
  tracking_consent_updated_at?: string
  tracking_consent_source?: string

  created_at: string
  updated_at: string

  contact_lists: {
    contact_id?: string
    email: string
    list_id: string
    status: string
    created_at: string
    updated_at: string
  }[]

  contact_segments?: {
    segment_id: string
    version?: number
    matched_at?: string
    computed_at?: string
  }[]

  /**
   * The contact's companies, the effective primary first: on a contact read, and on
   * contacts.list with with_companies.
   */
  companies?: ContactCompany[]
}

export interface ListContactsResponse {
  contacts: Contact[]
  next_cursor?: string
}

export enum UpsertContactOperationAction {
  Create = 'create',
  Update = 'update',
  Error = 'error'
}

export interface UpsertContactOperation {
  action: UpsertContactOperationAction
  /** The contact created or updated; absent on an error. */
  contact_id?: string
  email?: string
  error?: string
  /** The stored row read back after the write (contacts.upsert). */
  contact?: Contact
}

/** One company of an imported row, as contacts.import reads it: designated by its domain or its external ID. */
export interface ContactCompanyImportEntry {
  domain?: string
  external_id?: string
  role?: string
  set_primary?: boolean
}

/** One row as contacts.import receives it: a contact's fields, and the companies to link it to. */
export type ContactImportRow = Omit<Partial<Contact>, 'companies'> & { companies?: ContactCompanyImportEntry[] }

export interface BatchImportContactsResponse {
  operations: UpsertContactOperation[]
  error?: string
  /** The links the call created from the domains of the emails: links that already existed are not counted. */
  linked_by_email_domain?: number
}

export interface DeleteContactResponse {
  success: boolean
}

export interface GetTotalContactsResponse {
  total_contacts: number
}

export const contactsApi = {
  list: async (params: ListContactsRequest): Promise<ListContactsResponse> => {
    const searchParams = new URLSearchParams()

    // Add required param
    searchParams.append('workspace_id', params.workspace_id)

    // Add optional params if they exist
    if (params.email) searchParams.append('email', params.email)
    if (params.external_id) searchParams.append('external_id', params.external_id)
    if (params.first_name) searchParams.append('first_name', params.first_name)
    if (params.last_name) searchParams.append('last_name', params.last_name)
    if (params.full_name) searchParams.append('full_name', params.full_name)
    if (params.phone) searchParams.append('phone', params.phone)
    if (params.country) searchParams.append('country', params.country)
    if (params.language) searchParams.append('language', params.language)
    if (params.search) searchParams.append('search', params.search)
    if (params.list_id) searchParams.append('list_id', params.list_id)
    if (params.contact_list_status)
      searchParams.append('contact_list_status', params.contact_list_status)
    if (params.segments && params.segments.length > 0) {
      params.segments.forEach((segment) => searchParams.append('segments[]', segment))
    }
    if (params.tracking_opens_consent)
      searchParams.append('tracking_opens_consent', params.tracking_opens_consent)
    if (params.tracking_clicks_consent)
      searchParams.append('tracking_clicks_consent', params.tracking_clicks_consent)
    if (params.limit) searchParams.append('limit', params.limit.toString())
    if (params.cursor) searchParams.append('cursor', params.cursor)
    if (params.with_contact_lists)
      searchParams.append('with_contact_lists', params.with_contact_lists.toString())
    if (params.company_id) searchParams.append('company_id', params.company_id)
    if (params.with_companies) searchParams.append('with_companies', 'true')
    if (params.export) searchParams.append('export', 'true')
    return api.get<ListContactsResponse>(`/api/contacts.list?${searchParams.toString()}`)
  },

  upsert: async (params: {
    workspace_id: string
    contact: Partial<Contact>
  }): Promise<UpsertContactOperation> => {
    return api.post('/api/contacts.upsert', {
      workspace_id: params.workspace_id,
      contact: params.contact
    })
  },

  batchImport: async (params: {
    workspace_id: string
    contacts: ContactImportRow[]
    subscribe_to_lists?: string[]
    /** Links each row with an email and no company to the existing company of its email's domain. */
    link_companies_by_email_domain?: boolean
  }): Promise<BatchImportContactsResponse> => {
    return api.post('/api/contacts.import', {
      workspace_id: params.workspace_id,
      contacts: params.contacts,
      subscribe_to_lists: params.subscribe_to_lists,
      ...(params.link_companies_by_email_domain ? { link_companies_by_email_domain: true } : {})
    })
  },

  delete: async (
    params: {
      workspace_id: string
      /** Also forget the contact's unsubscribes, bounces and complaints (kept as hashes otherwise). */
      forget_opt_outs?: boolean
    } & ContactDesignation
  ): Promise<DeleteContactResponse> => {
    return api.post('/api/contacts.delete', {
      workspace_id: params.workspace_id,
      ...(params.contact_id ? { contact_id: params.contact_id } : { email: params.email }),
      ...(params.forget_opt_outs ? { forget_opt_outs: true } : {})
    })
  },

  // The contact that has this id, with its lists and segments; 404 when absent.
  getByID: async (params: { workspace_id: string; id: string }): Promise<{ contact: Contact }> => {
    const searchParams = new URLSearchParams()
    searchParams.append('workspace_id', params.workspace_id)
    searchParams.append('id', params.id)
    return api.get<{ contact: Contact }>(`/api/contacts.getByID?${searchParams.toString()}`)
  },

  // Exact match on the normalized email, with the contact's lists and segments; 404 when absent.
  getByEmail: async (params: { workspace_id: string; email: string }): Promise<{ contact: Contact }> => {
    const searchParams = new URLSearchParams()
    searchParams.append('workspace_id', params.workspace_id)
    searchParams.append('email', params.email)
    return api.get<{ contact: Contact }>(`/api/contacts.getByEmail?${searchParams.toString()}`)
  },

  getTotalContacts: async (params: { workspace_id: string }): Promise<GetTotalContactsResponse> => {
    const searchParams = new URLSearchParams()
    searchParams.append('workspace_id', params.workspace_id)
    return api.get<GetTotalContactsResponse>(`/api/contacts.count?${searchParams.toString()}`)
  }
}
