import { api } from './client'

/** What blocks an address. A hard bounce stops every email, the two others marketing emails only. */
export type SuppressionCause = 'hard_bounce' | 'complaint' | 'soft_bounce'

export interface Suppression {
  cause: SuppressionCause
  /** False once lifted. */
  active: boolean
  suppressed_at?: string
  origin?: string
  lifted_at?: string
  lifted_origin?: string
  lifted_by?: string
}

export const suppressionsApi = {
  get: (workspaceId: string, email: string): Promise<{ suppressions: Suppression[] }> =>
    api.get<{ suppressions: Suppression[] }>(
      `/api/suppressions.get?${new URLSearchParams({ workspace_id: workspaceId, email }).toString()}`
    ),
  lift: (workspaceId: string, email: string, cause: SuppressionCause): Promise<{ lifted: boolean }> =>
    api.post<{ lifted: boolean }>('/api/suppressions.lift', { workspace_id: workspaceId, email, cause })
}
