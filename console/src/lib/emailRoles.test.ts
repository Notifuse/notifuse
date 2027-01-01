import { describe, expect, it } from 'vitest'
import type { Integration, Workspace } from '../services/api/types'
import { hasRoleProvider, roleChainIds } from './emailRoles'

const email = (id: string, kind: string, sending?: Integration['sending']) =>
  ({ id, name: id, type: 'email', email_provider: { kind, senders: [] }, sending }) as unknown as Integration

const workspace = (settings: Partial<Workspace['settings']>, integrations: Integration[] = []) =>
  ({ settings, integrations }) as unknown as Workspace

describe('roleChainIds', () => {
  it('gives the main provider of a role, then its backups in order', () => {
    const ws = workspace({
      marketing_email_provider_id: 'a',
      marketing_fallback_ids: ['b', 'c'],
      transactional_email_provider_id: 'd'
    })
    expect(roleChainIds(ws, 'marketing')).toEqual({ primary: 'a', fallbacks: ['b', 'c'] })
    expect(roleChainIds(ws, 'transactional')).toEqual({ primary: 'd', fallbacks: [] })
  })

  it('gives none without a workspace, or with an empty setting', () => {
    expect(roleChainIds(null, 'marketing')).toEqual({ primary: undefined, fallbacks: [] })
    expect(roleChainIds(workspace({ marketing_email_provider_id: '' }), 'marketing').primary).toBeUndefined()
  })
})

describe('hasRoleProvider', () => {
  const ses = email('ses', 'ses')
  const off = email('off', 'smtp', { disabled: true })
  const mailjet = email('mailjet', 'mailjet')

  it.each([
    ['its main provider sends', { marketing_email_provider_id: 'ses' }, true],
    ['a backup sends in place of a provider turned off', { marketing_email_provider_id: 'off', marketing_fallback_ids: ['ses'] }, true],
    ['its only provider is turned off', { marketing_email_provider_id: 'off' }, false],
    ['its only provider is one Notifuse no longer sends through', { marketing_email_provider_id: 'mailjet' }, false],
    ['its provider was deleted', { marketing_email_provider_id: 'gone' }, false],
    ['it has none', {}, false]
  ])('reads a role when %s', (_case, settings, expected) => {
    expect(hasRoleProvider(workspace(settings, [ses, off, mailjet]), 'marketing')).toBe(expected)
  })
})
