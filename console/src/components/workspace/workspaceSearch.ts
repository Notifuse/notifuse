import type { Workspace } from '../../services/api/types'

/** From this many workspaces, the list gets a search field and the workspaces opened last. */
export const WORKSPACE_SEARCH_FROM = 8

/** One character of a name as the search compares it: no accent, lower case. */
const fold = (value: string) => value.normalize('NFD').replace(/\p{M}/gu, '').toLowerCase()

/** The part of `text` that `query` matches, as indexes in `text`, ignoring case and accents; null for none. */
export function matchRange(text: string, query: string): [number, number] | null {
  const wanted = fold(query.trim())
  if (!wanted) return null
  // Folding can change the length of a character, so each folded one remembers where it came from.
  let folded = ''
  const origins: [number, number][] = []
  let index = 0
  for (const character of text) {
    const end = index + character.length
    const value = fold(character)
    for (let i = 0; i < value.length; i++) origins.push([index, end])
    // A combining accent belongs to the letter before it.
    if (!value && origins.length > 0) origins[origins.length - 1][1] = end
    folded += value
    index = end
  }
  const start = folded.indexOf(wanted)
  return start < 0 ? null : [origins[start][0], origins[start + wanted.length - 1][1]]
}

/** The workspaces by name, in the order of the console's language. */
export function sortWorkspaces(workspaces: Workspace[], locale: string): Workspace[] {
  const { compare } = new Intl.Collator(locale, { sensitivity: 'base', numeric: true })
  return [...workspaces].sort((a, b) => compare(a.name, b.name) || compare(a.id, b.id))
}

/** The workspaces whose name or ID holds the query: names that start with it first, then the other names, then IDs. */
export function searchWorkspaces(sorted: Workspace[], query: string): Workspace[] {
  const rank = (workspace: Workspace) => {
    const name = matchRange(workspace.name, query)
    if (name) return name[0] === 0 ? 0 : 1
    return matchRange(workspace.id, query) ? 2 : 3
  }
  return sorted
    .map((workspace) => ({ workspace, rank: rank(workspace) }))
    .filter((entry) => entry.rank < 3)
    .sort((a, b) => a.rank - b.rank)
    .map((entry) => entry.workspace)
}
