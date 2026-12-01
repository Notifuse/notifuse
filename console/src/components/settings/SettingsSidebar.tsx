import type { ReactNode } from 'react'
import type { MessageDescriptor } from '@lingui/core'
import { msg } from '@lingui/core/macro'
import { useLingui } from '@lingui/react/macro'
import { BadgeCheck, Blocks, BookOpen, Braces, ChartLine, Hourglass, Mail, Plug, ScrollText, Send, ShieldAlert, ShieldCheck, SlidersHorizontal, Sparkles, Users, Webhook } from 'lucide-react'
import { RailItem, RailSection } from '../layout'

/**
 * The rail's groups, in their order. The menu keys are cast to SettingsSection on click, so a
 * stale key here would reach the router unchallenged: the sections stay a runtime value a test
 * walks, and the type derives from it.
 */
export const SETTINGS_GROUPS = [
  { title: msg`Workspace`, sections: ['general', 'team'] },
  { title: msg({ message: 'Integrations', context: 'section' }), sections: ['email-sending', 'webhooks', 'smtp-bridge', 'apps'] },
  { title: msg`Content`, sections: ['custom-fields', 'blog', 'web-analytics'] },
  { title: msg`AI`, sections: ['ai-assistant', 'mcp'] },
  // Licence is deployment-wide rather than workspace-wide, and rendered only for a root user —
  // but listed here unconditionally, because this list is what makes a URL valid and a root user
  // must be able to reach /settings/licence from the banner whatever workspace they are in.
  { title: msg`Security`, sections: ['signup-protection', 'audit-logs', 'data-retention', 'licence', 'danger-zone'] }
] as const satisfies ReadonlyArray<{ title: MessageDescriptor; sections: readonly string[] }>

export type SettingsSection = (typeof SETTINGS_GROUPS)[number]['sections'][number]

export const SETTINGS_SECTIONS: readonly SettingsSection[] = SETTINGS_GROUPS.flatMap(
  (group) => group.sections
)

/**
 * Sections that moved, and where their old URL now leads: bookmarks, the docs of earlier versions
 * and links in emails keep working. Domains became the DKIM section of Email sending. Integrations
 * leads to Email sending too: its links and bookmarks were almost all about an email provider, and
 * Apps (Supabase, Zapier) is new.
 */
// eslint-disable-next-line react-refresh/only-export-components -- read by the settings page, which redirects the old URLs
export const LEGACY_SETTINGS_SECTIONS: Readonly<Record<string, { section: SettingsSection; hash?: string }>> = {
  domains: { section: 'email-sending', hash: 'dkim' },
  integrations: { section: 'email-sending' }
}

/** The section `/settings` and an unknown section open. */
export const DEFAULT_SETTINGS_SECTION: SettingsSection = 'general'

const ICON_SIZE = 15

const ICONS: Record<SettingsSection, ReactNode> = {
  general: <SlidersHorizontal size={ICON_SIZE} />,
  team: <Users size={ICON_SIZE} />,
  'email-sending': <Send size={ICON_SIZE} />,
  webhooks: <Webhook size={ICON_SIZE} />,
  'smtp-bridge': <Mail size={ICON_SIZE} />,
  apps: <Blocks size={ICON_SIZE} />,
  'custom-fields': <Braces size={ICON_SIZE} />,
  blog: <BookOpen size={ICON_SIZE} />,
  'web-analytics': <ChartLine size={ICON_SIZE} />,
  'ai-assistant': <Sparkles size={ICON_SIZE} />,
  mcp: <Plug size={ICON_SIZE} />,
  'signup-protection': <ShieldCheck size={ICON_SIZE} />,
  'audit-logs': <ScrollText size={ICON_SIZE} />,
  'data-retention': <Hourglass size={ICON_SIZE} />,
  licence: <BadgeCheck size={ICON_SIZE} />,
  'danger-zone': <ShieldAlert size={ICON_SIZE} />
}

const LABELS: Record<SettingsSection, MessageDescriptor> = {
  general: msg`General`,
  team: msg`Team & API keys`,
  'email-sending': msg`Email sending`,
  webhooks: msg`Webhooks`,
  'smtp-bridge': msg`SMTP bridge`,
  apps: msg`Apps`,
  'custom-fields': msg`Custom fields`,
  blog: msg`Blog`,
  'web-analytics': msg`Web analytics`,
  'ai-assistant': msg`Assistant`,
  mcp: msg`MCP`,
  'signup-protection': msg`Sign-up protection`,
  'audit-logs': msg`Audit log`,
  'data-retention': msg`Data retention`,
  licence: msg`Licence`,
  'danger-zone': msg`Danger zone`
}

interface SettingsSidebarProps {
  activeSection: SettingsSection
  onSectionChange: (section: SettingsSection) => void
  isOwner: boolean
  // Root, not owner: the licence covers the deployment, and the server's own licence endpoints
  // are gated on requireRootUser rather than on workspace ownership.
  isRoot: boolean
}

export function SettingsSidebar({ activeSection, onSectionChange, isOwner, isRoot }: SettingsSidebarProps) {
  const { i18n } = useLingui()

  const visible = (section: SettingsSection) => {
    // Retention and deletion are an owner's decisions; the log itself is read under Logs.
    if (
      section === 'signup-protection' ||
      section === 'audit-logs' ||
      section === 'data-retention' ||
      section === 'danger-zone'
    )
      return isOwner
    if (section === 'licence') return isRoot
    return true
  }

  // The rail's title ("Settings") is drawn by RailLayout, which names the navigation after it.
  // A spacer between the groups, on top of each heading's own room.
  return (
    <div className="flex flex-col gap-3">
      {SETTINGS_GROUPS.map((group) => {
        const sections = group.sections.filter(visible)
        // A group without a visible entry disappears (Security for a member who is not root).
        if (sections.length === 0) return null
        return (
          <RailSection key={group.sections[0]} title={i18n._(group.title)}>
            {sections.map((section) => (
              <RailItem
                key={section}
                icon={ICONS[section]}
                label={i18n._(LABELS[section])}
                active={section === activeSection}
                tone={section === 'danger-zone' ? 'danger' : undefined}
                onClick={() => onSectionChange(section)}
              />
            ))}
          </RailSection>
        )
      })}
    </div>
  )
}
