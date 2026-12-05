import { describe, it, expect } from 'vitest'
import { render, screen } from '@testing-library/react'
import { LicenseContext, LicenseContextValue, UNKNOWN_LICENSE } from '../../contexts/licenseState'
import { LicenceGateNotice } from './LicenceGateNotice'
import {
  LICENSE_FEATURES,
  LICENSE_PRICING_URL,
  LICENSE_REQUIRED_TIER,
  type Entitlements,
  type LicenseFeature
} from '../../types/license'

const entitlements = (features: Entitlements['features']): Entitlements => ({
  tier: 'Studio',
  org: 'ACME SAS',
  sub: 'billing@acme.com',
  max_workspaces: 5,
  features,
  state: 'active',
  expires_at: '2027-01-01T00:00:00Z'
})

const renderNotice = (
  feature: LicenseFeature,
  value: Partial<LicenseContextValue> = {},
  extra?: string
) =>
  render(
    <LicenseContext.Provider value={{ ...UNKNOWN_LICENSE, ...value }}>
      <LicenceGateNotice feature={feature} extra={extra} />
    </LicenseContext.Provider>
  )

describe('LicenceGateNotice', () => {
  it('names the capability and the plan, and leads with what still works', () => {
    renderNotice('rbac', { entitlements: entitlements(['template_i18n']) })

    expect(screen.getByText('Custom permissions need a Studio licence.')).toBeInTheDocument()
    expect(screen.getByText(/Full access is always available\./i)).toBeInTheDocument()
  })

  it.each(LICENSE_FEATURES)(
    'renders a single external See licences link and names the tier from LICENSE_REQUIRED_TIER for %s',
    (feature) => {
      renderNotice(feature, { entitlements: entitlements([]), canManageLicense: false })

      const tier = LICENSE_REQUIRED_TIER[feature]
      expect(screen.getByRole('note').textContent).toContain(`${tier} licence.`)
      const link = screen.getByRole('link', { name: 'See licences' })
      expect(link).toHaveAttribute('href', LICENSE_PRICING_URL)
      expect(link).toHaveAttribute('target', '_blank')
      expect(link).toHaveAttribute('rel', 'noopener noreferrer')
      expect(screen.queryByRole('button', { name: 'Licence settings' })).not.toBeInTheDocument()
    }
  )

  it('sells custom branding from the Agency plan and says the saved brand is kept', () => {
    renderNotice('branding', { entitlements: entitlements(['rbac', 'template_i18n']) })

    expect(screen.getByText('Custom branding needs an Agency licence.')).toBeInTheDocument()
    expect(screen.getByText(/saved brand comes back/i)).toBeInTheDocument()
  })

  it('renders an optional extra line inside the block', () => {
    renderNotice(
      'rbac',
      { entitlements: entitlements([]) },
      'This grant is narrower than full access. Choose Full access to save it.'
    )

    expect(
      screen.getByText('This grant is narrower than full access. Choose Full access to save it.')
    ).toBeInTheDocument()
  })

  it('says nothing when the licence covers the capability', () => {
    renderNotice('rbac', { entitlements: entitlements(['rbac']) })

    expect(screen.queryByText(/licence/i)).not.toBeInTheDocument()
  })

  // Unknown entitlements read as licensed, like every other advisory check in this console. A
  // deployment that has paid must never be told it has not because the console was told nothing.
  it('says nothing when the console has not been told what the licence is', () => {
    renderNotice('rbac')

    expect(screen.queryByText(/licence/i)).not.toBeInTheDocument()
  })
})
