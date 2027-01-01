import { useQuery } from '@tanstack/react-query'
import { useLingui } from '@lingui/react/macro'
import type { Contact } from '../../services/api/contacts'
import type { Workspace } from '../../services/api/types'
import type { UserPermissions } from '../../services/api/workspace'
import { getContactByEmail, getContactByID, isContactID, isNotFound } from '../readApi'
import { Pill } from '../../components/layout/Pill'
import { useNumberFormat } from '../../components/layout/format'
import { workspaceTimezone } from '../../components/broadcasts/access'
import { useListsQuery } from '../../components/contacts/useContactsLookups'
import { contactDisplayName, contactInitials, LIST_STATUS_LABEL, LIST_STATUS_TONE } from '../../components/contacts/contactDisplay'
import { contactKey } from '../../components/contacts/sheet/contactKey'
import { useStandardFieldLabels } from '../../components/contacts/sheet/contactFieldLabels'
import { sheetTimezone, useDayLabel } from '../../components/contacts/sheet/sheetDates'
import { activityLabel } from '../../components/contacts/sheet/activityLabel'
import { useBlockedAddress } from '../../components/contacts/useBlockedAddress'
import { useContactMessageStats, useContactTimeline } from '../../components/contacts/sheet/useContactSheetQueries'
import { countryName } from '../../components/web_analytics/lib/isoCountries'
import { CARD, MobileBack, MobileFigure, MobileSectionTitle, MobileStateCard, SECONDARY_BUTTON } from '../ui'

export interface MobileContactSheetProps {
  workspace: Workspace
  permissions?: UserPermissions | null
  /** The contact of `?contact=`: its id, or an email in a link written before contacts had an id. */
  contact: string
  /** Back to the list. */
  onBack: () => void
}

/**
 * A contact on a phone, read only: its key figures, profile, lists and activity, as the desktop sheet
 * reads them (same queries, same cache). The website visits are left out: their endpoint has no place in
 * the permission model the mobile reads are checked against.
 */
export function MobileContactSheet({ workspace, permissions, contact: opened, onBack }: MobileContactSheetProps) {
  const { t } = useLingui()
  const ws = workspace.id
  const canReadHistory = Boolean(permissions?.message_history?.read)
  const canReadLists = Boolean(permissions?.lists?.read)

  // By email under the desktop sheet's key, so opening a contact on either reads it once.
  const byID = isContactID(opened)
  const contactQuery = useQuery({
    queryKey: byID ? ['contact-by-id', ws, opened] : contactKey(ws, opened),
    queryFn: async () =>
      (byID
        ? await getContactByID({ workspace_id: ws, id: opened })
        : await getContactByEmail({ workspace_id: ws, email: opened })
      ).contact,
    retry: (count, error) => !isNotFound(error) && count < 2
  })
  // What the sheet reads about the contact goes by the email it holds, once known.
  const email = byID ? (contactQuery.data?.email ?? '') : opened
  const stats = useContactMessageStats(ws, email, canReadHistory && !!contactQuery.data, contactQuery.data?.id)
  const lists = useListsQuery(ws, canReadLists)

  const back = <MobileBack label={t`Contacts`} onBack={onBack} />
  const contact = contactQuery.data

  if (contactQuery.isLoading) {
    return (
      <div className="flex flex-col gap-3">
        {back}
        <div data-testid="mobile-contact-loading" aria-busy="true" className="flex items-center gap-3">
          <span className="size-12 rounded-full bg-line" />
          <span className="flex flex-col gap-2">
            <span className="h-4 w-40 rounded-sm bg-line" />
            <span className="h-3 w-52 rounded-sm bg-fill" />
          </span>
        </div>
      </div>
    )
  }

  if (contactQuery.isError || !contact) {
    const notFound = isNotFound(contactQuery.error)
    return (
      <div className="flex flex-col gap-3">
        {back}
        <MobileStateCard
          title={notFound ? t`Contact not found` : t`Couldn't load this contact`}
          action={
            notFound
              ? { label: t`Back to contacts`, onClick: onBack }
              : { label: t`Retry`, onClick: () => void contactQuery.refetch() }
          }
        />
      </div>
    )
  }

  const name = contactDisplayName(contact)
  const timezone = sheetTimezone(contact.timezone, workspaceTimezone(workspace))

  return (
    <div className="flex flex-col gap-3">
      {back}
      <div className="flex items-center gap-3">
        <span
          aria-hidden="true"
          className="grid size-12 shrink-0 place-items-center rounded-full bg-primary-100 text-base font-semibold text-primary-700"
        >
          {contactInitials(contact)}
        </span>
        <div className="flex min-w-0 flex-col">
          <h1 data-unreset className="m-0 truncate text-title font-semibold text-ink">
            {name || contact.email}
          </h1>
          {name ? <span className="truncate text-sm text-ink-3">{contact.email}</span> : null}
        </div>
      </div>

      <BlockedAddress workspaceId={ws} email={contact.email} timezone={timezone} />
      {canReadHistory && stats.data ? <Figures stats={stats.data} /> : null}
      <Profile contact={contact} timezone={timezone} />
      <Companies contact={contact} />
      {canReadLists ? <Lists contact={contact} listNames={lists.data?.lists} /> : null}
      <Activity workspaceId={ws} email={email} timezone={timezone} />
    </div>
  )
}

/** Why emails no longer go to the contact's address. Unblocking it is done on a computer. */
function BlockedAddress({ workspaceId, email, timezone }: { workspaceId: string; email: string; timezone: string }) {
  const { t } = useLingui()
  const { blocks, failed } = useBlockedAddress(workspaceId, email, timezone)
  if (failed) {
    return (
      <p data-unreset className="m-0 rounded-lg bg-warning-bg px-3.5 py-3 text-sm text-warning-fg">
        {t`Couldn't check whether this address is blocked`}
      </p>
    )
  }
  return blocks.map(({ cause, text }) => (
    <p key={cause} data-unreset className="m-0 rounded-lg bg-danger-bg px-3.5 py-3 text-sm break-words text-danger-fg">
      {text}
    </p>
  ))
}

interface FiguresProps {
  stats: { sent: number; opened: number; opensTracked: number; clicked: number; clicksTracked: number }
}

/** Received, opened and clicked, the rates over the emails that carried tracking. */
function Figures({ stats }: FiguresProps) {
  const { t } = useLingui()
  const { int, percent } = useNumberFormat()
  const rate = (count: number, tracked: number) => (tracked > 0 ? percent(count / tracked) : '—')
  return (
    <section aria-label={t`Key figures`} className="grid grid-cols-3 gap-2">
      <MobileFigure label={t`Received`} value={int(stats.sent)} />
      <MobileFigure label={t`Opened`} value={rate(stats.opened, stats.opensTracked)} />
      <MobileFigure label={t`Clicked`} value={rate(stats.clicked, stats.clicksTracked)} />
    </section>
  )
}

/**
 * A language's name in the console's language, capitalised as a name starts a row, else the code as
 * stored.
 */
function languageName(code: string, locale: string): string {
  let name: string | undefined
  try {
    name = new Intl.DisplayNames([locale], { type: 'language', fallback: 'none' }).of(code)
  } catch {
    name = undefined
  }
  return name ? name.charAt(0).toLocaleUpperCase(locale) + name.slice(1) : code
}

function Profile({ contact, timezone }: { contact: Contact; timezone: string }) {
  const { t, i18n } = useLingui()
  const labels = useStandardFieldLabels()
  const created = new Intl.DateTimeFormat(i18n.locale, { dateStyle: 'medium', timeZone: timezone }).format(
    new Date(contact.created_at)
  )
  const rows: { label: string; value: string }[] = []
  if (contact.country) rows.push({ label: labels.country, value: countryName(contact.country, i18n.locale) })
  if (contact.language) {
    rows.push({ label: labels.language, value: languageName(contact.language, i18n.locale) })
  }
  if (contact.timezone) rows.push({ label: labels.timezone, value: contact.timezone })
  if (contact.phone) rows.push({ label: labels.phone, value: contact.phone })
  if (contact.external_id) rows.push({ label: labels.external_id, value: contact.external_id })
  rows.push({ label: t`Created`, value: created })

  return (
    <section aria-labelledby="mobile-contact-profile" className={CARD}>
      <MobileSectionTitle id="mobile-contact-profile">{t`Profile`}</MobileSectionTitle>
      <dl data-unreset className="m-0 flex flex-col">
        {rows.map((row) => (
          <div key={row.label} className="flex items-baseline justify-between gap-3 border-t border-line py-2 first:border-t-0">
            <dt className="shrink-0 text-sm text-ink-3">{row.label}</dt>
            <dd className="m-0 min-w-0 text-right text-sm break-words text-ink">{row.value}</dd>
          </div>
        ))}
      </dl>
    </section>
  )
}

/** The contact's companies, the primary first as the API answers them; read only. */
function Companies({ contact }: { contact: Contact }) {
  const { t } = useLingui()
  const links = contact.companies ?? []
  return (
    <section aria-labelledby="mobile-contact-companies" className={CARD}>
      <MobileSectionTitle id="mobile-contact-companies">{t`Companies`}</MobileSectionTitle>
      {links.length === 0 ? (
        <p data-unreset className="m-0 text-sm text-ink-3">
          {t`Not linked to any company`}
        </p>
      ) : (
        <ul data-unreset className="m-0 flex list-none flex-col p-0">
          {links.map((link) => (
            <li
              key={link.company_id}
              data-mobile-company={link.company_id}
              className="flex items-center justify-between gap-3 border-t border-line py-2 first:border-t-0"
            >
              <span className="flex min-w-0 flex-col">
                <span className="truncate text-sm text-ink">{link.name}</span>
                {link.role ? <span className="truncate text-xs text-ink-3">{link.role}</span> : null}
              </span>
              {link.is_primary ? (
                <Pill tone="primary" dot={false}>
                  {t`Primary`}
                </Pill>
              ) : null}
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

function Lists({ contact, listNames }: { contact: Contact; listNames?: { id: string; name: string }[] }) {
  const { t, i18n } = useLingui()
  const subscriptions = contact.contact_lists ?? []
  return (
    <section aria-labelledby="mobile-contact-lists" className={CARD}>
      <MobileSectionTitle id="mobile-contact-lists">{t`Lists`}</MobileSectionTitle>
      {subscriptions.length === 0 ? (
        <p data-unreset className="m-0 text-sm text-ink-3">
          {t`Not in any list`}
        </p>
      ) : (
        <ul data-unreset className="m-0 flex list-none flex-col p-0">
          {subscriptions.map((subscription) => {
            const label = LIST_STATUS_LABEL[subscription.status]
            return (
              <li
                key={subscription.list_id}
                className="flex items-center justify-between gap-3 border-t border-line py-2 first:border-t-0"
              >
                <span className="min-w-0 truncate text-sm text-ink">
                  {listNames?.find((list) => list.id === subscription.list_id)?.name ?? subscription.list_id}
                </span>
                <Pill tone={LIST_STATUS_TONE[subscription.status] ?? 'neutral'}>
                  {label ? i18n._(label) : subscription.status}
                </Pill>
              </li>
            )
          })}
        </ul>
      )}
    </section>
  )
}

function Activity({ workspaceId, email, timezone }: { workspaceId: string; email: string; timezone: string }) {
  const { t, i18n } = useLingui()
  const dayLabel = useDayLabel(timezone)
  const timeline = useContactTimeline(workspaceId, email, 'all')
  const entries = timeline.data?.pages.flatMap((page) => page.timeline ?? []) ?? []

  return (
    <section aria-labelledby="mobile-contact-activity" className={CARD}>
      <MobileSectionTitle id="mobile-contact-activity">{t`Activity`}</MobileSectionTitle>
      {timeline.isLoading ? (
        <div aria-busy="true" className="flex flex-col gap-2 py-1">
          <span className="h-3 w-48 rounded-sm bg-line" />
          <span className="h-3 w-40 rounded-sm bg-fill" />
        </div>
      ) : timeline.isError && entries.length === 0 ? (
        <div className="flex flex-col items-start gap-2">
          <p data-unreset className="m-0 text-sm text-ink-3">
            {t`Couldn't load the activity`}
          </p>
          <button data-unreset type="button" onClick={() => void timeline.refetch()} className={SECONDARY_BUTTON}>
            {t`Retry`}
          </button>
        </div>
      ) : entries.length === 0 ? (
        <p data-unreset className="m-0 text-sm text-ink-3">
          {t`No activity yet`}
        </p>
      ) : (
        <>
          <ul data-unreset className="m-0 flex list-none flex-col p-0">
            {entries.map((entry) => (
              <li key={entry.id} className="flex items-baseline justify-between gap-3 border-t border-line py-2 first:border-t-0">
                <span className="min-w-0 text-sm break-words text-ink">{activityLabel(entry, i18n)}</span>
                <span className="shrink-0 text-xs text-ink-3">{dayLabel(entry.created_at)}</span>
              </li>
            ))}
          </ul>
          {timeline.hasNextPage ? (
            <button
              data-unreset
              type="button"
              disabled={timeline.isFetchingNextPage}
              onClick={() => void timeline.fetchNextPage()}
              className={`self-center ${SECONDARY_BUTTON}`}
            >
              {t`Load more`}
            </button>
          ) : null}
        </>
      )}
    </section>
  )
}
