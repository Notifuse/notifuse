import { describe, it, expect } from 'vitest'
import { render } from '@testing-library/react'
import { CompanyAvatar } from './CompanyAvatar'
import { companyInitials } from './companyInitials'

describe('companyInitials', () => {
  it('takes two letters of a one-word name', () => {
    expect(companyInitials('Acme')).toBe('AC')
  })

  it('takes the first letters of the first two words, skipping short lowercase particles', () => {
    expect(companyInitials('Clinique du Parc')).toBe('CP')
    expect(companyInitials('Groupe hospitalier Rhône Santé')).toBe('GH')
    expect(companyInitials('Communauté de communes du Val Doré')).toBe('CC')
    expect(companyInitials('Hôtels Azur & Co')).toBe('HA')
    expect(companyInitials('Bank of the West')).toBe('BW')
  })

  it('keeps accented letters, upper-cased', () => {
    expect(companyInitials('éditions Ãlpha')).toBe('ÉÃ')
    expect(companyInitials('Île')).toBe('ÎL')
  })

  it('shows a mark for an empty name', () => {
    expect(companyInitials('')).toBe('?')
    expect(companyInitials('  & ')).toBe('?')
  })
})

describe('CompanyAvatar', () => {
  it('is a square with the initials, hidden from screen readers', () => {
    const { container } = render(<CompanyAvatar name="Clinique du Parc" size="lg" />)
    const avatar = container.firstElementChild as HTMLElement
    expect(avatar.textContent).toBe('CP')
    expect(avatar.getAttribute('aria-hidden')).toBe('true')
    expect(avatar.className).toContain('rounded-lg')
  })
})
