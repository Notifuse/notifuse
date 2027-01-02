/** The IDs of the workspaces opened last on this browser, the latest first. */
export const RECENT_WORKSPACES_KEY = 'notifuse.workspaces.recent'

/** More than the lists show: the current workspace, or one since deleted, leaves its place to the next. */
const KEPT = 10

export function readRecentWorkspaces(): string[] {
  try {
    const stored: unknown = JSON.parse(window.localStorage.getItem(RECENT_WORKSPACES_KEY) ?? '[]')
    return Array.isArray(stored) ? stored.filter((id): id is string => typeof id === 'string') : []
  } catch {
    // Storage blocked, or a value that is not ours: the lists show no recent workspace.
    return []
  }
}

export function rememberWorkspace(workspaceId: string) {
  const ids = [workspaceId, ...readRecentWorkspaces().filter((id) => id !== workspaceId)].slice(0, KEPT)
  try {
    window.localStorage.setItem(RECENT_WORKSPACES_KEY, JSON.stringify(ids))
  } catch {
    // Not kept: the workspace still opens.
  }
}
