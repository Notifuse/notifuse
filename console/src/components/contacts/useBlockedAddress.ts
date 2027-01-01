import { useQuery } from '@tanstack/react-query'
import { useLingui } from '@lingui/react/macro'
import dayjs from '../../lib/dayjs'
import { suppressionsApi, type Suppression, type SuppressionCause } from '../../services/api/suppressions'

export const suppressionsKey = (workspaceId: string, email: string) => ['suppressions', workspaceId, email]

// The one that stops the most first.
const CAUSES: SuppressionCause[] = ['hard_bounce', 'complaint', 'soft_bounce']

/** What blocks an address now, and the sentence that says it. */
export function useBlockedAddress(workspaceId: string, email: string, timezone: string) {
  const { t } = useLingui()
  const query = useQuery({
    queryKey: suppressionsKey(workspaceId, email),
    queryFn: () => suppressionsApi.get(workspaceId, email)
  })
  const sentence = (suppression: Suppression): string => {
    const date = suppression.suppressed_at ? dayjs(suppression.suppressed_at).tz(timezone).format('ll') : undefined
    switch (suppression.cause) {
      case 'hard_bounce':
        return date ? t`No email goes to this address: it bounced on ${date}` : t`No email goes to this address: it bounced`
      case 'complaint':
        return date
          ? t`No marketing email goes to this address: an email was marked as spam on ${date}`
          : t`No marketing email goes to this address: an email was marked as spam`
      case 'soft_bounce':
        return date
          ? t`No marketing email goes to this address: too many emails bounced, the last on ${date}`
          : t`No marketing email goes to this address: too many emails bounced`
    }
  }
  const active = query.data?.suppressions?.filter((suppression) => suppression.active) ?? []
  return {
    failed: query.isError,
    blocks: CAUSES.flatMap((cause) => active.filter((suppression) => suppression.cause === cause)).map((suppression) => ({
      cause: suppression.cause,
      text: sentence(suppression)
    }))
  }
}
