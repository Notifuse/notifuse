import { describe, expect, it } from 'vitest'
import { CompaniesTableSchema, TableSchemas, TriggerTableSchemas } from './table_schemas'
import { OPERATORS_BY_FIELD_TYPE } from './filterOperators'

// The fields a company condition filters on, with their type, as the server declares them
// (domain.CompanyFilterFields). Copied here so that a change on either side shows.
const SERVER_COMPANY_FIELDS: Record<string, string> = {
  domain: 'string',
  name: 'string',
  external_id: 'string',
  industry: 'string',
  phone: 'string',
  address_line_1: 'string',
  address_line_2: 'string',
  postcode: 'string',
  city: 'string',
  state: 'string',
  country: 'string',
  custom_string_1: 'string',
  custom_string_2: 'string',
  custom_string_3: 'string',
  custom_string_4: 'string',
  custom_string_5: 'string',
  employee_count: 'number',
  annual_revenue: 'number',
  custom_number_1: 'number',
  custom_number_2: 'number',
  custom_number_3: 'number',
  custom_number_4: 'number',
  custom_number_5: 'number',
  created_at: 'time',
  updated_at: 'time',
  custom_datetime_1: 'time',
  custom_datetime_2: 'time',
  custom_datetime_3: 'time',
  custom_datetime_4: 'time',
  custom_datetime_5: 'time',
  custom_json_1: 'json',
  custom_json_2: 'json',
  custom_json_3: 'json',
  custom_json_4: 'json',
  custom_json_5: 'json'
}

// The operators the server lets a company field of each type take (companyFilterOperators).
const SERVER_COMPANY_OPERATORS: Record<'string' | 'number' | 'time', string[]> = {
  string: ['is_set', 'is_not_set', 'equals', 'not_equals', 'contains', 'not_contains'],
  number: ['is_set', 'is_not_set', 'equals', 'not_equals', 'gt', 'lt', 'gte', 'lte'],
  time: [
    'is_set',
    'is_not_set',
    'before_date',
    'after_date',
    'in_date_range',
    'not_in_date_range',
    'in_the_last_days',
    'not_in_the_last_days'
  ]
}

describe('CompaniesTableSchema', () => {
  it('offers exactly the fields the server filters on, with their types', () => {
    const offered = Object.fromEntries(
      Object.values(CompaniesTableSchema.fields).map((field) => [field.name, field.type])
    )
    expect(offered).toEqual(SERVER_COMPANY_FIELDS)
    for (const [key, field] of Object.entries(CompaniesTableSchema.fields)) expect(field.name).toBe(key)
  })

  it('leaves the country as free text: a company stores it as typed', () => {
    expect(CompaniesTableSchema.fields.country.options).toBeUndefined()
  })

  it('offers, per type, the operators the server accepts for a company field', () => {
    for (const type of ['string', 'number', 'time'] as const) {
      expect(OPERATORS_BY_FIELD_TYPE[type]).toEqual(SERVER_COMPANY_OPERATORS[type])
    }
  })

  it('comes between the list subscription and the activity, in segments and in triggers', () => {
    expect(Object.keys(TableSchemas).slice(0, 3)).toEqual(['contacts', 'contact_lists', 'companies'])
    expect(Object.keys(TableSchemas)[3]).toBe('contact_timeline')
    expect(Object.keys(TriggerTableSchemas).slice(0, 4)).toEqual([
      'contacts',
      'contact_lists',
      'companies',
      'contact_timeline'
    ])
  })
})
