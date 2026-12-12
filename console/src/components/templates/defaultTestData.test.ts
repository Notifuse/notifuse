import { describe, it, expect } from 'vitest'
import { buildDefaultTestData } from './defaultTestData'
import { liquidVariablePaths } from './liquidVariablePaths'

describe('buildDefaultTestData', () => {
  const data = buildDefaultTestData('https://mail.example.com', 'ws1')

  it('gives the preview a web version link on the workspace endpoint', () => {
    expect(data.view_in_browser_url).toBe('https://mail.example.com/v/preview')
  })

  it('keeps the notification center links on the workspace endpoint', () => {
    expect(data.notification_center_url).toBe(
      'https://mail.example.com/notification-center?email=john.doe@example.com&email_hmac=abc123&wid=ws1'
    )
    expect(data.unsubscribe_url).toContain('&wid=ws1&mid=preview&')
  })

  it("gives the contact a main company and its companies, the main one first, as a send does", () => {
    expect(data.contact.company).toMatchObject({
      id: expect.any(String),
      name: expect.any(String),
      domain: expect.any(String),
      role: expect.any(String),
      is_primary: true,
      industry: expect.any(String),
      custom_string_1: expect.any(String)
    })
    expect(data.contact.companies[0]).toEqual(data.contact.company)
    expect(data.contact.companies.slice(1).every((company) => company.is_primary === false)).toBe(true)
    expect(data.contact.companies.length).toBeGreaterThan(1)
  })

  it('offers the company variables to the autocompletion', () => {
    const paths = liquidVariablePaths(data)
    expect(paths).toContain('contact.company.name')
    expect(paths).toContain('contact.companies')
  })
})
