import { describe, it, expect, vi } from 'vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { IntegrationCatalogue, type CatalogueSelection } from './IntegrationCatalogue'

i18n.loadAndActivate({ locale: 'en', messages: {} })

const renderCatalogue = () => {
  const onSelect = vi.fn<(selection: CatalogueSelection) => void>()
  render(
    <I18nProvider i18n={i18n}>
      <IntegrationCatalogue open onClose={vi.fn()} onSelect={onSelect} />
    </I18nProvider>
  )
  return { onSelect, catalogue: screen.getByRole('dialog', { name: 'Add provider' }) }
}

describe('IntegrationCatalogue', () => {
  // Supabase and Zapier are connected from Settings › Apps, the AI models and Firecrawl from
  // Settings › AI › Assistant.
  it('offers the email providers it still sends through alone, under Add provider', () => {
    const { catalogue } = renderCatalogue()

    const keys = Array.from(catalogue.querySelectorAll('[data-catalogue-entry]')).map((entry) =>
      entry.getAttribute('data-catalogue-entry')
    )
    expect(keys).toEqual([
      'email-ses',
      'email-smtp',
      'email-postmark',
      'email-mailgun',
      'email-sendgrid'
    ])
    for (const name of [/^Supabase/, /^Zapier/, /^Anthropic/, /^OpenAI/, /^Google Gemini/, /^Firecrawl/, /^SparkPost/, /^Mailjet/]) {
      expect(within(catalogue).queryByRole('button', { name })).toBeNull()
    }
  })

  it('reports the provider picked', () => {
    const { catalogue, onSelect } = renderCatalogue()

    fireEvent.click(within(catalogue).getByRole('button', { name: /^Postmark/ }))
    expect(onSelect).toHaveBeenCalledWith({ type: 'email', kind: 'postmark' })
  })
})
