// The only door from the mobile pages to services/api: the values they import from there come through
// this file, and MOBILE_ENDPOINTS lists every endpoint the mobile pages call, through these functions or
// through the desktop hooks they share (dashboard, broadcasts). readApi.test.ts checks each one is a read
// endpoint of the permission model; mobileImports.test.ts keeps every other import of services/api out of
// src/mobile; the e2e (e2e/mobile/read-only.spec.ts) records what a phone really calls.

export { BROADCAST_STATUS_GROUPS } from '../services/api/broadcast'
export { getBroadcastLinkStats } from '../services/api/messages_history'

export { MOBILE_ENDPOINTS, SHELL_ENDPOINTS, type MobileEndpoint } from './endpoints'
