import type { ReactNode } from 'react'
import { Modal } from 'antd'
import { useLingui } from '@lingui/react/macro'
import type { EmailProviderKind } from '../../../services/api/types'
import { emailProviders } from '../../integrations/EmailProviders'
import { Pill } from '../../layout'
import { IntegrationIcon } from './IntegrationCard'
import { isDeprecatedEmailProvider, transactionalEmailOnly } from './providerDetails'
import { DeprecatedPill } from './DeprecatedPill'

/** What the owner picked in the catalogue: the drawer of that email provider. */
export interface CatalogueSelection {
  type: 'email'
  kind: EmailProviderKind
}

interface CatalogueEntry {
  key: string
  icon: ReactNode
  name: string
  description: string
  /** Under the description, wrapping: a restriction. */
  pill?: ReactNode
  selection: CatalogueSelection
}

export interface IntegrationCatalogueProps {
  open: boolean
  onClose: () => void
  onSelect: (selection: CatalogueSelection) => void
}

// The order of the mockup: the most used first.
const EMAIL_ORDER: EmailProviderKind[] = ['ses', 'smtp', 'sparkpost', 'postmark', 'mailgun', 'mailjet', 'sendgrid']

/**
 * "Add provider" on Settings › Email sending: the email providers. Supabase and Zapier are connected
 * from Settings › Apps, the AI models and Firecrawl from Settings › AI › Assistant.
 */
export function IntegrationCatalogue({ open, onClose, onSelect }: IntegrationCatalogueProps) {
  const { t } = useLingui()

  const emailDescriptions: Record<EmailProviderKind, string> = {
    ses: t`AWS keys, optional tenant isolation`,
    smtp: t`Any SMTP server, basic or OAuth2 login`,
    sparkpost: t`API key, US or EU`,
    postmark: t`Server token, message stream`,
    mailgun: t`Domain and API key, US or EU`,
    mailjet: t`API and secret keys`,
    sendgrid: t`API key`
  }

  const email: CatalogueEntry[] = EMAIL_ORDER.flatMap((kind) => {
    const provider = emailProviders.find((p) => p.kind === kind)
    if (!provider) return []
    return [
      {
        key: `email-${kind}`,
        icon: provider.getIcon('', 14),
        name: provider.name,
        description: emailDescriptions[kind],
        pill:
          transactionalEmailOnly.includes(kind) || isDeprecatedEmailProvider(kind) ? (
            <>
              {transactionalEmailOnly.includes(kind) ? (
                <Pill tone="neutral" dot={false}>
                  {t`Transactional only`}
                </Pill>
              ) : null}
              <DeprecatedPill kind={kind} />
            </>
          ) : undefined,
        selection: { type: 'email', kind }
      }
    ]
  })


  const entryButtons = (entries: CatalogueEntry[]) =>
    entries.map((entry) => (
      <button
        key={entry.key}
        type="button"
        data-catalogue-entry={entry.key}
        onClick={() => onSelect(entry.selection)}
        className="flex w-full items-center gap-3 rounded-lg border border-line bg-surface px-3 py-2.5 text-left cursor-pointer hover:border-primary-300 focus-visible:ring-2 focus-visible:ring-primary-500/18 focus-visible:outline-none"
      >
        {/* A column as wide as the widest wordmark, so the names line up. */}
        <span className="flex w-[88px] shrink-0">
          <IntegrationIcon>{entry.icon}</IntegrationIcon>
        </span>
        <span className="flex min-w-0 flex-1 flex-col">
          <span className="text-sm font-medium text-ink">{entry.name}</span>
          <span className="text-xs text-ink-3">{entry.description}</span>
          {/* Under the text: two pills beside the description squeeze it to one word per line. */}
          {entry.pill ? <span className="mt-1 flex flex-wrap items-center gap-1.5">{entry.pill}</span> : null}
        </span>
      </button>
    ))

  return (
    <Modal
      open={open}
      onCancel={onClose}
      footer={null}
      title={t`Add provider`}
      width={820}
      destroyOnHidden
    >
      <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">{entryButtons(email)}</div>
    </Modal>
  )
}
