import type { Workspace } from '../../services/api/types'

/**
 * The workspace's logo, or its initial on the brand gradient. `large` is the 40px of the settings,
 * `medium` the 32px of the mobile view.
 */
export function WorkspaceBadge({
  workspace,
  small,
  medium,
  large
}: {
  workspace?: Pick<Workspace, 'name'> & { settings?: Pick<Workspace['settings'], 'logo_url'> }
  small?: boolean
  medium?: boolean
  large?: boolean
}) {
  const size = small
    ? 'size-4.5 rounded-sm text-overline'
    : large
      ? 'size-10 rounded-md text-base'
      : medium
        ? 'size-8 rounded-md text-xs'
        : 'size-5 rounded-sm text-2xs'
  const logo = workspace?.settings?.logo_url
  if (logo) {
    return (
      <img
        src={logo}
        alt=""
        data-workspace-logo
        className={`${size} shrink-0 border border-line bg-surface object-contain`}
      />
    )
  }
  return (
    <span
      aria-hidden="true"
      data-workspace-badge
      className={`${size} grid shrink-0 place-items-center bg-linear-135 from-primary-500 to-brand-pink font-semibold text-white`}
    >
      {Array.from(workspace?.name ?? '?')[0]?.toUpperCase()}
    </span>
  )
}
