// The endpoint tables of readApi.ts, without imports: the e2e (e2e/mobile/read-only.spec.ts) reads them
// from Node.

/** The endpoints the mobile pages call. */
export const MOBILE_ENDPOINTS = [
  // Dashboard: KPIs and contacts total (analytics), sending state and recent failures, upcoming sends.
  '/api/analytics.query',
  '/api/messages.list',
  '/api/broadcasts.list',
  '/api/lists.list',
  // Broadcasts: list, stats of the rows, whether an email provider can send, detail.
  '/api/messages.broadcastStats',
  '/api/workspaces.sendingStatus',
  '/api/broadcasts.get',
  '/api/broadcasts.getTestResults',
  '/api/messages.broadcastVariationStats',
  '/api/messages.broadcastLinkStats',
  // Contacts: the rows, the total, a contact, its activity, the names of the segments.
  '/api/contacts.list',
  '/api/contacts.count',
  '/api/contacts.getByEmail',
  '/api/contacts.getByID',
  '/api/suppressions.get',
  '/api/timeline.list',
  '/api/segments.list',
  // Logs: the messages (messages.list above), the names of what sent them.
  '/api/automations.list',
  // Transactional: the notifications and one of them; their figures come from analytics.query.
  '/api/transactional.list',
  '/api/transactional.get',
  // Automations: the list (automations.list above, with the names of lists and segments), each step's figures.
  '/api/automations.nodeStats'
] as const

/**
 * What the shell calls around the pages: the reads it shares with the desktop, and two writes kept on
 * purpose, each behind its own control (the language picker, Sign out).
 */
export const SHELL_ENDPOINTS = {
  reads: ['/api/user.me', '/api/licence.get', '/api/workspaces.list', '/api/workspaces.members'],
  writes: ['/api/user.updateLanguage', '/api/user.logout']
} as const

export type MobileEndpoint = (typeof MOBILE_ENDPOINTS)[number]
