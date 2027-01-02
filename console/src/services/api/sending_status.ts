import { api } from './client'

export type SendRole = 'marketing' | 'transactional'

/** Why an integration takes no email at the moment. */
export type IntegrationStop = 'integration_disabled' | 'cap_24h' | 'cap_month' | 'daily_quota' | 'circuit_open'

export interface IntegrationSendingStatus {
  stopped?: IntegrationStop
  /** When it can send again, when that is known. */
  until?: string
  sent_24h: number
  sent_month: number
}

export interface SendChainStatus {
  /** None of its integrations can send: the emails wait until one can. */
  down: boolean
  down_since?: string
}

export interface SendingStatus {
  /** By integration id. */
  integrations: Record<string, IntegrationSendingStatus>
  /** A role without an integration is absent. */
  chains: Partial<Record<SendRole, SendChainStatus>>
}

export const sendingStatusApi = {
  /** What each email integration of a workspace sent, and whether it can send. */
  get: (workspaceId: string): Promise<SendingStatus> =>
    api.get<SendingStatus>(`/api/workspaces.sendingStatus?${new URLSearchParams({ workspace_id: workspaceId }).toString()}`)
}
