import { ContactColumnsSelector } from '../contacts/ContactColumnsSelector'

/** The « Select columns » button of the companies table. */
export function CompanyColumnsSelector({
  choices,
  onChange
}: {
  choices: { key: string; title: string; visible: boolean }[]
  onChange: (key: string, visible: boolean) => void
}) {
  return <ContactColumnsSelector columns={choices} onColumnVisibilityChange={onChange} />
}
