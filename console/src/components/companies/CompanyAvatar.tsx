import { companyInitials } from './companyInitials'

// Whole class strings: Tailwind only generates the classes it finds whole.
const SIZES = {
  sm: 'size-6 rounded-sm text-2xs',
  md: 'size-7 rounded-md text-2xs',
  lg: 'size-10 rounded-lg text-sm'
}

/** A company's mark: its initials in a square (a contact has a round one). No logo is fetched. */
export function CompanyAvatar({ name, size = 'sm' }: { name: string; size?: keyof typeof SIZES }) {
  return (
    <span
      aria-hidden="true"
      className={`flex shrink-0 items-center justify-center border border-line bg-subtle font-semibold text-ink-2 ${SIZES[size]}`}
    >
      {companyInitials(name)}
    </span>
  )
}
