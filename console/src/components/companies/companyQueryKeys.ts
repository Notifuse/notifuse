import type { QueryClient } from '@tanstack/react-query'

/** The query keys of the companies screens, all under ['companies', workspaceId]. */
export const companyKeys = {
  all: (workspaceId: string) => ['companies', workspaceId] as const,
  list: (workspaceId: string, search: string) => ['companies', workspaceId, 'list', search] as const,
  /** The number of companies the rail of the Contacts screen shows. */
  count: (workspaceId: string) => ['companies', workspaceId, 'count'] as const,
  /** The picker of the link window: a search with stats, never the page's list. */
  picker: (workspaceId: string, search: string) => ['companies', workspaceId, 'picker', search] as const,
  /** The company filter of a company.* trigger: a search without stats. */
  trigger: (workspaceId: string, search: string) => ['companies', workspaceId, 'trigger', search] as const,
  detail: (workspaceId: string, id: string) => ['companies', workspaceId, 'detail', id] as const,
  contacts: (workspaceId: string, id: string, search: string) =>
    ['companies', workspaceId, 'contacts', id, search] as const
}

/**
 * Refreshes what a change to a company or to a link shows: the companies and their figures, the
 * contact sheets (cached by email, and by id on mobile), their activity, the contacts tables
 * (with the « Company » column) and the segments, whose members can follow the companies.
 */
export function invalidateAfterCompanyChange(queryClient: QueryClient, workspaceId: string): Promise<unknown> {
  return Promise.all(
    [
      companyKeys.all(workspaceId),
      ['contact', workspaceId],
      ['contact-by-id', workspaceId],
      ['contact_timeline', workspaceId],
      ['contacts', workspaceId],
      ['segments', workspaceId]
    ].map((queryKey) => queryClient.invalidateQueries({ queryKey }))
  )
}
