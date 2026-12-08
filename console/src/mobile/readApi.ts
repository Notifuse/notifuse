// The only door from the mobile pages to services/api: the values they import from there come through
// this file, and MOBILE_ENDPOINTS lists every endpoint the mobile pages call, through these functions or
// through the desktop hooks they share (dashboard, broadcasts). readApi.test.ts checks each one is a read
// endpoint of the permission model; mobileImports.test.ts keeps every other import of services/api out of
// src/mobile; the e2e (e2e/mobile/read-only.spec.ts) records what a phone really calls.

export { BROADCAST_STATUS_GROUPS } from '../services/api/broadcast'
export { getBroadcastLinkStats, listMessages } from '../services/api/messages_history'
// Tells a contact's id from an email: `?contact=` holds either. No request.
export { isContactID } from '../services/api/contacts'

import { ApiError } from '../services/api/errors'
import { contactsApi } from '../services/api/contacts'
import { broadcastApi, type ListBroadcastsRequest } from '../services/api/broadcast'
import { automationApi, type ListAutomationsRequest } from '../services/api/automation'
import { transactionalNotificationsApi } from '../services/api/transactional_notifications'
import { listSegments as listSegmentsApi } from '../services/api/segment'

/** Whether a read failed because the thing asked for does not exist (a 404). */
export const isNotFound = (error: unknown) => error instanceof ApiError && error.status === 404

/** One contact, by email (contacts.getByEmail). */
export const getContactByEmail = (params: { workspace_id: string; email: string }) => contactsApi.getByEmail(params)

/** One contact, by its id (contacts.getByID). */
export const getContactByID = (params: { workspace_id: string; id: string }) => contactsApi.getByID(params)

/** How many contacts the workspace holds (contacts.count). */
export const countContacts = (params: { workspace_id: string }) => contactsApi.getTotalContacts(params)

export { MOBILE_ENDPOINTS, SHELL_ENDPOINTS, type MobileEndpoint } from './endpoints'

/** The workspace's broadcasts (broadcasts.list), for their names. */
export const listBroadcasts = (params: ListBroadcastsRequest) => broadcastApi.list(params)

/** The workspace's automations (automations.list). */
export const listAutomations = (params: ListAutomationsRequest) => automationApi.list(params)

/** The workspace's transactional notifications (transactional.list). */
export const listTransactionalNotifications = (params: { workspace_id: string }) =>
  transactionalNotificationsApi.list(params)

/** One transactional notification (transactional.get). */
export const getTransactionalNotification = (params: { workspace_id: string; id: string }) =>
  transactionalNotificationsApi.get(params)

/** The workspace's segments (segments.list), for their names. */
export const listSegments = (params: { workspace_id: string }) => listSegmentsApi(params)
