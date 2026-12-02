import { useState, type ReactNode } from 'react'
import { Link } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import {
  ChartLine,
  Check,
  ChevronDown,
  ChevronRight,
  Ellipsis,
  GitBranch,
  Languages,
  LayoutDashboard,
  List,
  LogOut,
  Mail,
  Monitor,
  Send,
  Users,
  X,
  type LucideIcon
} from 'lucide-react'
import type { UserPermissions } from '../services/api/types'
import type { Workspace } from '../services/api/workspace'
import { withBannerOffset } from '../components/license/bannerOffset'
import { WorkspaceBadge } from '../layouts/app-shell/WorkspaceSwitcher'
import { initialsFor } from '../layouts/app-shell/gravatar'
import { useLocale } from '../contexts/LocaleContext'
import { LANGUAGES, changeLanguage } from '../i18n/languages'
import type { Locale } from '../i18n'
import { currentNavKey, mobileNav, type MobileMoreKey, type MobileNavKey } from './mobileNav'
import { MobileSheet, MobileSheetHeader } from './MobileSheet'

/** The bottom bar's height above the safe area, which the page leaves free at its end. */
const BOTTOM_BAR_HEIGHT = '64px'

export interface MobileShellProps {
  workspaces: Workspace[]
  workspaceId: string
  onSelectWorkspace: (workspaceId: string) => void
  user: { email: string; name?: string } | null
  onSignout: () => void
  /** Switches this device to the desktop console. */
  onFullConsole: () => void
  hasAccess: (resource: keyof UserPermissions) => boolean
  /** Whether one of the Logs tabs can open, as for the desktop menu. */
  canOpenLogs: boolean
  loadingPermissions: boolean
  currentPath: string
  children: ReactNode
}

type Sheet = 'more' | 'account' | 'workspaces' | null

const NAV_ICONS: Record<MobileNavKey | MobileMoreKey, LucideIcon> = {
  dashboard: LayoutDashboard,
  broadcasts: Send,
  contacts: Users,
  'web-analytics': ChartLine,
  more: Ellipsis,
  automations: GitBranch,
  transactional: Mail,
  logs: List
}

type PageKey = Exclude<MobileNavKey | MobileMoreKey, 'more'>

/** The page each entry opens. */
function NavLink({
  page,
  workspaceId,
  className,
  current,
  label,
  onClick,
  children
}: {
  page: PageKey
  workspaceId: string
  className: string
  current?: boolean
  /** The accessible name, when the visible text is a shorter form of it. */
  label?: string
  onClick?: () => void
  children: ReactNode
}) {
  // data-plain-link: inside antd's App an anchor takes the link colour over its classes (antd-overrides.css).
  const common = {
    className,
    onClick,
    'aria-current': current ? ('page' as const) : undefined,
    'aria-label': label,
    'data-plain-link': '',
    children
  }
  const params = { workspaceId }
  switch (page) {
    case 'dashboard':
      return <Link to="/console/workspace/$workspaceId" params={params} {...common} />
    case 'broadcasts':
      return <Link to="/console/workspace/$workspaceId/broadcasts" params={params} {...common} />
    case 'contacts':
      return <Link to="/console/workspace/$workspaceId/contacts" params={params} {...common} />
    case 'web-analytics':
      return (
        <Link
          to="/console/workspace/$workspaceId/web-analytics/$tab"
          params={{ workspaceId, tab: 'dashboard' }}
          {...common}
        />
      )
    case 'automations':
      return <Link to="/console/workspace/$workspaceId/automations" params={params} {...common} />
    case 'transactional':
      return <Link to="/console/workspace/$workspaceId/transactional-notifications" params={params} {...common} />
    case 'logs':
      return <Link to="/console/workspace/$workspaceId/logs" params={params} {...common} />
  }
}

const FOCUS_RING = 'focus-visible:ring-2 focus-visible:ring-primary-500/18 focus-visible:outline-none'

/** The phone's frame around a workspace page: workspace and account on top, navigation at the bottom. */
export function MobileShell({
  workspaces,
  workspaceId,
  onSelectWorkspace,
  user,
  onSignout,
  onFullConsole,
  hasAccess,
  canOpenLogs,
  loadingPermissions,
  currentPath,
  children
}: MobileShellProps) {
  const { t } = useLingui()
  const { locale, setLocale } = useLocale()
  const [sheet, setSheet] = useState<Sheet>(null)
  const close = () => setSheet(null)

  const nav = loadingPermissions ? { bar: [], more: [] } : mobileNav(hasAccess, canOpenLogs)
  const currentKey = currentNavKey(currentPath)
  const current = workspaces.find((workspace) => workspace.id === workspaceId)
  const labels: Record<MobileNavKey | MobileMoreKey, string> = {
    dashboard: t`Dashboard`,
    broadcasts: t`Broadcasts`,
    contacts: t`Contacts`,
    'web-analytics': t`Web Analytics`,
    more: t`More`,
    automations: t`Automations`,
    transactional: t`Transactional`,
    logs: t`Logs`
  }
  // Five entries share a phone's width: "Web Analytics" does not fit in one, so the bar shows a short form.
  const barLabels: Record<MobileNavKey, string> = { ...labels, 'web-analytics': t`Analytics` }

  const barItem = (active: boolean) =>
    `flex min-h-13 min-w-0 cursor-pointer flex-col items-center justify-center gap-0.75 rounded-lg border-0 bg-transparent px-0.5 text-center text-2xs ${
      active ? 'font-semibold text-primary-600' : 'font-medium text-ink-2'
    } ${FOCUS_RING}`

  return (
    <div className="min-h-screen bg-canvas" style={{ paddingTop: withBannerOffset('0px') }}>
      {/* With viewport-fit=cover the page reaches under the notch: in landscape on the sides, and at
          the top wherever iOS draws edge to edge. */}
      <header
        className="sticky z-20 flex items-center justify-between gap-2 border-b border-line bg-surface"
        style={{
          top: withBannerOffset('0px'),
          height: 'calc(56px + env(safe-area-inset-top))',
          paddingTop: 'max(0px, env(safe-area-inset-top))',
          paddingLeft: 'calc(12px + env(safe-area-inset-left))',
          paddingRight: 'calc(8px + env(safe-area-inset-right))'
        }}
      >
        <button
          data-unreset
          type="button"
          aria-label={t`Switch workspace`}
          onClick={() => setSheet('workspaces')}
          className={`flex h-11 min-w-0 cursor-pointer items-center gap-2 rounded-lg border-0 bg-transparent px-2 text-ink ${FOCUS_RING}`}
        >
          <WorkspaceBadge workspace={current} medium />
          <span className="truncate text-subtitle font-semibold">{current?.name ?? t`Workspace`}</span>
          <ChevronDown size={16} aria-hidden="true" className="shrink-0 text-ink-3" />
        </button>
        <button
          data-unreset
          type="button"
          aria-label={t`Account menu`}
          onClick={() => setSheet('account')}
          className={`grid size-11 shrink-0 cursor-pointer place-items-center rounded-full border-0 bg-transparent ${FOCUS_RING}`}
        >
          <span
            aria-hidden="true"
            className="grid size-8 place-items-center rounded-full bg-primary-100 text-sm font-semibold text-primary-700"
          >
            {initialsFor(user)}
          </span>
        </button>
      </header>

      <main
        className="pt-4"
        style={{
          paddingLeft: 'calc(16px + env(safe-area-inset-left))',
          paddingRight: 'calc(16px + env(safe-area-inset-right))',
          paddingBottom: `calc(${BOTTOM_BAR_HEIGHT} + 16px + env(safe-area-inset-bottom))`
        }}
      >
        {children}
      </main>

      <nav
        aria-label={t`Main navigation`}
        className="fixed inset-x-0 bottom-0 z-20 flex border-t border-line bg-surface pt-1.5"
        style={{
          paddingLeft: 'calc(4px + env(safe-area-inset-left))',
          paddingRight: 'calc(4px + env(safe-area-inset-right))',
          paddingBottom: 'max(8px, env(safe-area-inset-bottom))'
        }}
      >
        {nav.bar.map(({ key }) => {
          const Icon = NAV_ICONS[key]
          const active = currentKey === key
          const content = (
            <>
              <Icon size={22} aria-hidden="true" />
              <span className="max-w-full truncate">{barLabels[key]}</span>
            </>
          )
          return (
            <div key={key} className="min-w-0 flex-1">
              {key === 'more' ? (
                <button
                  data-unreset
                  type="button"
                  aria-current={active ? 'page' : undefined}
                  aria-haspopup="dialog"
                  onClick={() => setSheet('more')}
                  className={`w-full ${barItem(active)}`}
                >
                  {content}
                </button>
              ) : (
                <NavLink
                  page={key}
                  workspaceId={workspaceId}
                  current={active}
                  label={barLabels[key] === labels[key] ? undefined : labels[key]}
                  className={barItem(active)}
                >
                  {content}
                </NavLink>
              )}
            </div>
          )
        })}
      </nav>

      {sheet === 'more' ? (
        <MobileSheet labelledBy="mobile-more-title" onClose={close}>
          <MobileSheetHeader id="mobile-more-title" title={labels.more} onClose={close} />
          {nav.more.map(({ key }) => {
            const Icon = NAV_ICONS[key]
            return (
              <NavLink
                key={key}
                page={key}
                workspaceId={workspaceId}
                onClick={close}
                className={`flex min-h-14 items-center gap-3 rounded-lg px-2 text-ink ${FOCUS_RING}`}
              >
                <span aria-hidden="true" className="grid size-9 place-items-center rounded-lg bg-fill text-ink-2">
                  <Icon size={18} />
                </span>
                <span className="flex-1 text-subtitle font-medium">{labels[key]}</span>
                <ChevronRight size={18} aria-hidden="true" className="text-ink-4" />
              </NavLink>
            )
          })}
          <p data-unreset className="mx-2 mt-2 mb-0 text-xs text-ink-3">
            {t`Entries follow your rights: a page you cannot open is not listed.`}
          </p>
        </MobileSheet>
      ) : null}

      {sheet === 'workspaces' ? (
        <MobileSheet labelledBy="mobile-workspaces-title" onClose={close}>
          <MobileSheetHeader id="mobile-workspaces-title" title={t`Workspaces`} onClose={close} />
          {workspaces.map((workspace) => {
            const selected = workspace.id === workspaceId
            return (
              <button
                data-unreset
                key={workspace.id}
                type="button"
                aria-current={selected ? 'page' : undefined}
                onClick={() => {
                  close()
                  if (!selected) onSelectWorkspace(workspace.id)
                }}
                className={`flex min-h-14 cursor-pointer items-center gap-3 rounded-lg border-0 px-2 text-left text-ink ${
                  selected ? 'bg-primary-50' : 'bg-transparent'
                } ${FOCUS_RING}`}
              >
                <WorkspaceBadge workspace={workspace} medium />
                <span className="flex-1 truncate text-subtitle font-medium">{workspace.name}</span>
                {selected ? <Check size={18} aria-label={t`Current workspace`} className="text-primary-600" /> : null}
              </button>
            )
          })}
          <p data-unreset className="mx-2 mt-2 mb-0 text-xs text-ink-3">{t`New workspaces are created from a computer.`}</p>
        </MobileSheet>
      ) : null}

      {sheet === 'account' ? (
        <MobileSheet labelledBy="mobile-account-title" onClose={close}>
          <div className="flex items-center gap-3 border-b border-line-soft px-2 pt-1 pb-3">
            <span
              aria-hidden="true"
              className="grid size-10 shrink-0 place-items-center rounded-full bg-primary-100 text-base font-semibold text-primary-700"
            >
              {initialsFor(user)}
            </span>
            <div className="flex min-w-0 flex-col gap-0.5">
              <h2 data-unreset id="mobile-account-title" className="m-0 text-subtitle font-semibold text-ink">
                {t`Your account`}
              </h2>
              <span className="truncate text-sm text-ink-2">{user?.email}</span>
            </div>
            {/* VoiceOver has no backdrop to tap: the sheet closes from its own button too. */}
            <button
              data-unreset
              type="button"
              aria-label={t`Close`}
              onClick={close}
              className={`ml-auto grid size-11 shrink-0 cursor-pointer place-items-center self-start rounded-full border-0 bg-transparent text-ink-2 ${FOCUS_RING}`}
            >
              <X size={20} aria-hidden="true" />
            </button>
          </div>
          <label className="flex min-h-14 items-center gap-3 px-2">
            <Languages size={20} aria-hidden="true" className="text-ink-2" />
            <span className="flex-1 text-subtitle font-medium text-ink">{t`Language`}</span>
            <select
              data-unreset
              value={locale}
              onChange={(event) => changeLanguage(setLocale, event.target.value as Locale)}
              // text-touch (16px): iOS zooms into a field written smaller.
              className="min-h-10 rounded-md border border-line bg-surface px-2 text-touch text-ink"
            >
              {LANGUAGES.map((language) => (
                <option key={language.locale} value={language.locale}>
                  {language.name}
                </option>
              ))}
            </select>
          </label>
          <button
            data-unreset
            type="button"
            onClick={() => {
              close()
              onFullConsole()
            }}
            className={`flex min-h-16 cursor-pointer items-center gap-3 rounded-lg border-0 bg-transparent px-2 text-left text-ink ${FOCUS_RING}`}
          >
            <Monitor size={20} aria-hidden="true" className="shrink-0 text-ink-2" />
            <span className="flex flex-col gap-0.5">
              <span className="text-subtitle font-medium">{t`Full console`}</span>
              <span className="text-sm text-ink-2">
                {t`The desktop console on this phone. Come back with “Mobile view” in the account menu.`}
              </span>
            </span>
          </button>
          <button
            data-unreset
            type="button"
            onClick={onSignout}
            className={`flex min-h-14 cursor-pointer items-center gap-3 rounded-lg border-0 bg-transparent px-2 text-left text-danger-fg ${FOCUS_RING}`}
          >
            <LogOut size={20} aria-hidden="true" />
            <span className="text-subtitle font-medium">{t`Sign out`}</span>
          </button>
        </MobileSheet>
      ) : null}
    </div>
  )
}
