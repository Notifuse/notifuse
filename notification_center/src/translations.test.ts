import { describe, it, expect, vi } from 'vitest'
import { getLanguage, getTranslation, translations, SUPPORTED_LANGUAGES } from './translations'

// The {{…}} placeholders a text interpolates, in a stable order
const placeholders = (text: string) => (text.match(/\{\{\w+\}\}/g) ?? []).sort()

describe('translations', () => {
  it.each(Object.keys(translations))('%s is translated in every language', (key) => {
    for (const language of SUPPORTED_LANGUAGES) {
      const text = translations[key][language]
      expect(text, `${key} in ${language}`).toBeTruthy()
      expect(text!.trim(), `${key} in ${language}`).not.toBe('')
    }
  })

  it.each(Object.keys(translations))(
    '%s keeps the placeholders of the English text in every language',
    (key) => {
      const english = placeholders(translations[key].en!)
      for (const language of SUPPORTED_LANGUAGES) {
        expect(placeholders(translations[key][language] ?? ''), `${key} in ${language}`).toEqual(
          english
        )
      }
    }
  )

  it('interpolates {{listName}} literally even when the list name contains $ replacement patterns', () => {
    expect(
      getTranslation('unsubscribeSuccessFromList', 'en', { listName: 'VIP $& $$ Deals' })
    ).toBe('You have been unsubscribed from VIP $& $$ Deals.')
    expect(
      getTranslation('resubscribeSuccessToList', 'fr', { listName: "Offres $' spéciales" })
    ).toBe("Vous avez été réabonné à Offres $' spéciales.")
  })

  it('interpolates the list name in Slovak and Czech', () => {
    expect(getTranslation('unsubscribeSuccessFromList', 'sk', { listName: 'Novinky' })).toContain(
      'Novinky'
    )
    expect(getTranslation('unsubscribeSuccessFromList', 'cs', { listName: 'Novinky' })).toContain(
      'Novinky'
    )
  })
})

describe('getLanguage', () => {
  it.each([
    ['sk-SK', 'sk'],
    ['sk', 'sk'],
    ['cs-CZ', 'cs'],
    ['cs', 'cs'],
    ['pl-PL', 'pl'],
    ['fr', 'fr'],
    ['xx', 'en'],
    ['', 'en']
  ])('reads %j from the browser as %s', (browserLanguage, expected) => {
    const spy = vi.spyOn(navigator, 'language', 'get').mockReturnValue(browserLanguage)
    try {
      expect(getLanguage()).toBe(expected)
    } finally {
      spy.mockRestore()
    }
  })
})
