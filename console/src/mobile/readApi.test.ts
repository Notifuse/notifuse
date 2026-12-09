import { describe, expect, it, vi } from 'vitest'
import { PERMISSION_DESCRIPTORS } from '../services/api/permissions'

const client = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }))
// The real client pulls the router and every page; the URL each function asks for is what counts.
vi.mock('../services/api/client', () => ({ api: client, ApiError: class extends Error {} }))

import { ApiError } from '../services/api/errors'
import {
  BROADCAST_STATUS_GROUPS,
  MOBILE_ENDPOINTS,
  SHELL_ENDPOINTS,
  countContacts,
  getBroadcastLinkStats,
  getContactByEmail,
  getContactByID,
  getTransactionalNotification,
  isNotFound,
  listAutomations,
  listBroadcasts,
  listMessages,
  listSegments,
  listTransactionalNotifications
} from './readApi'

const descriptors = Object.values(PERMISSION_DESCRIPTORS)
const readEndpoints = new Set(descriptors.flatMap((d) => d.read.endpoints.map((e) => e.endpoint)))
const writeEndpoints = new Set(descriptors.flatMap((d) => d.write.endpoints.map((e) => e.endpoint)))

/** A read of the permission model: listed under some resource's read, and under no resource's write. */
const isReadOnly = (endpoint: string) => readEndpoints.has(endpoint) && !writeEndpoints.has(endpoint)

describe('readApi', () => {
  it.each(MOBILE_ENDPOINTS.map((endpoint) => [endpoint]))('%s is a read endpoint and no write one', (endpoint) => {
    expect(isReadOnly(endpoint)).toBe(true)
  })

  // The read lists hold endpoints that write: the "no write list" half is what keeps them out.
  it.each([
    ['/api/transactional.send'],
    ['/api/transactional.create'],
    ['/api/transactional.update'],
    ['/api/broadcasts.sendToIndividual']
  ])('refuses %s, listed under a read but also a write', (endpoint) => {
    expect(readEndpoints.has(endpoint)).toBe(true)
    expect(isReadOnly(endpoint)).toBe(false)
  })

  // A new export of the read door, or a new shell read, is a change this test makes someone look at:
  // the permission model holds no descriptor for the user, the licence or the workspaces one belongs to.
  it('exports only the reads it is known for', async () => {
    const door = await import('./readApi')
    expect(Object.keys(door).sort()).toEqual([
      'BROADCAST_STATUS_GROUPS',
      'MOBILE_ENDPOINTS',
      'SHELL_ENDPOINTS',
      'countContacts',
      'getBroadcastLinkStats',
      'getContactByEmail',
      'getContactByID',
      'getTransactionalNotification',
      'isContactID',
      'isNotFound',
      'listAutomations',
      'listBroadcasts',
      'listMessages',
      'listSegments',
      'listTransactionalNotifications'
    ])
  })

  it('lists exactly the shell reads and writes', () => {
    expect(SHELL_ENDPOINTS).toEqual({
      reads: ['/api/user.me', '/api/licence.get', '/api/workspaces.list', '/api/workspaces.members'],
      writes: ['/api/user.updateLanguage', '/api/user.logout']
    })
  })

  // The shell's reads answer to no resource (user, licence, the workspaces one belongs to) or only to a read.
  it.each(SHELL_ENDPOINTS.reads.map((endpoint) => [endpoint]))('the shell read %s is in no write list', (endpoint) => {
    expect(writeEndpoints.has(endpoint)).toBe(false)
    expect(SHELL_ENDPOINTS.writes as readonly string[]).not.toContain(endpoint)
  })

  it('keeps the shell writes out of the page endpoints', () => {
    for (const endpoint of SHELL_ENDPOINTS.writes) {
      expect(MOBILE_ENDPOINTS as readonly string[]).not.toContain(endpoint)
    }
  })

  it('reads the clicked links from the endpoint it lists', async () => {
    client.get.mockResolvedValue({ link_stats: [] })
    await getBroadcastLinkStats('ws1', 'b1')
    const [url] = client.get.mock.calls[0] as [string]
    expect(url.split('?')[0]).toBe('/api/messages.broadcastLinkStats')
    expect(MOBILE_ENDPOINTS).toContain('/api/messages.broadcastLinkStats')
  })

  it.each([
    ['a contact', () => getContactByEmail({ workspace_id: 'ws1', email: 'a@x.com' }), '/api/contacts.getByEmail'],
    ['a contact by its id', () => getContactByID({ workspace_id: 'ws1', id: 'c1' }), '/api/contacts.getByID'],
    ['the contacts total', () => countContacts({ workspace_id: 'ws1' }), '/api/contacts.count'],
    ['the messages', () => listMessages('ws1', { limit: 1 }), '/api/messages.list'],
    ['the broadcasts', () => listBroadcasts({ workspace_id: 'ws1' }), '/api/broadcasts.list'],
    ['the automations', () => listAutomations({ workspace_id: 'ws1' }), '/api/automations.list'],
    ['the notifications', () => listTransactionalNotifications({ workspace_id: 'ws1' }), '/api/transactional.list'],
    ['a notification', () => getTransactionalNotification({ workspace_id: 'ws1', id: 'n1' }), '/api/transactional.get'],
    ['the segments', () => listSegments({ workspace_id: 'ws1' }), '/api/segments.list']
  ])('reads %s from the endpoint it lists', async (_name, read, endpoint) => {
    client.get.mockReset()
    client.get.mockResolvedValue({})
    await read()
    const [url] = client.get.mock.calls[0] as [string]
    expect(url.split('?')[0]).toBe(endpoint)
    expect(url).toContain('workspace_id=ws1')
    expect(MOBILE_ENDPOINTS as readonly string[]).toContain(endpoint)
  })

  it('tells a 404 from other failures', () => {
    expect(isNotFound(new ApiError('gone', 404))).toBe(true)
    expect(isNotFound(new ApiError('down', 500))).toBe(false)
    expect(isNotFound(new Error('offline'))).toBe(false)
    expect(isNotFound(undefined)).toBe(false)
  })

  it('passes the status groups through unchanged', () => {
    expect(BROADCAST_STATUS_GROUPS.sending).toContain('processing')
  })
})
