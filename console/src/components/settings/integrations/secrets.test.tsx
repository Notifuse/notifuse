import { describe, it, expect } from 'vitest'
import { renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import { credentialHint, isConfigured, placeholderHint, useSecretPlaceholder } from './secrets'
import type { Integration } from '../../../services/api/types'

i18n.loadAndActivate({ locale: 'en', messages: {} })

const wrapper = ({ children }: { children: ReactNode }) => <I18nProvider i18n={i18n}>{children}</I18nProvider>

// The server names every stored secret, and gives the end of those long enough.
const integration = {
  credential_hints: { 'anthropic.api_key': 'x9Qe' },
  configured_credentials: ['anthropic.api_key', 'firecrawl.api_key']
} as unknown as Integration

describe('credentialHint', () => {
  it('reads the end of a secret the server revealed, and nothing without one', () => {
    expect(credentialHint(integration, 'anthropic.api_key')).toBe('x9Qe')
    expect(credentialHint(integration, 'firecrawl.api_key')).toBeUndefined()
    expect(credentialHint(undefined, 'anthropic.api_key')).toBeUndefined()
  })
})

describe('isConfigured', () => {
  it('is true for a stored secret, with a hint or not', () => {
    expect(isConfigured(integration, 'anthropic.api_key')).toBe(true)
    expect(isConfigured(integration, 'firecrawl.api_key')).toBe(true)
    expect(isConfigured(integration, 'openai.api_key')).toBe(false)
    expect(isConfigured({} as Integration, 'openai.api_key')).toBe(false)
    expect(isConfigured(undefined, 'openai.api_key')).toBe(false)
  })
})

describe('useSecretPlaceholder', () => {
  it('shows the example on a new integration', () => {
    const { result } = renderHook(() => useSecretPlaceholder(undefined), { wrapper })
    expect(result.current('anthropic.api_key', 'sk-ant-...')).toBe('sk-ant-...')
  })

  it('shows the end of the stored secret on an edit', () => {
    const { result } = renderHook(() => useSecretPlaceholder(integration), { wrapper })
    expect(result.current('anthropic.api_key', 'sk-ant-...')).toBe(placeholderHint('x9Qe'))
    expect(placeholderHint('x9Qe')).toBe('••••••••x9Qe')
  })

  it('says a stored secret without a hint is kept, and never claims one that is not stored', () => {
    const { result } = renderHook(() => useSecretPlaceholder(integration), { wrapper })
    expect(result.current('firecrawl.api_key', 'fc-...')).toBe('Leave blank to keep the current value')
    expect(result.current('openai.api_key', 'sk-...')).toBe('sk-...')
  })
})
