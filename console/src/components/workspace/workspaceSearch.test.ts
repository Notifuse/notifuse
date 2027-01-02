import { describe, expect, it } from 'vitest'
import type { Workspace } from '../../services/api/types'
import { matchRange, searchWorkspaces, sortWorkspaces } from './workspaceSearch'

const workspace = (id: string, name: string) => ({ id, name, settings: {} }) as Workspace
const names = (workspaces: Workspace[]) => workspaces.map(({ name }) => name)

describe('matchRange', () => {
  it.each([
    ['ignores case', 'Nordwind Coffee', 'COFFEE', 'Coffee'],
    ['ignores accents in the name', 'Café Lumen', 'cafe', 'Café'],
    ['ignores accents in the query', 'Cafe Lumen', 'café', 'Cafe'],
    ['reads an accent written as its own character', 'Cafe\u0301 Lumen', 'cafe', 'Cafe\u0301'],
    ['ignores the spaces around the query', 'Blue Harbor', '  harbor ', 'Harbor'],
    ['keeps its place after a character that folds to several', '한글 Studio', 'studio', 'Studio'],
    ['keeps its place after an emoji', '🚀 Rocket', 'rocket', 'Rocket'],
    ['finds Japanese text', '東京カフェ', 'カフェ', 'カフェ']
  ])('%s', (_, text, query, found) => {
    const range = matchRange(text, query)
    expect(range && text.slice(...range)).toBe(found)
  })

  it('finds nothing for an empty query or another name', () => {
    expect(matchRange('Nordwind', '   ')).toBeNull()
    expect(matchRange('Nordwind', 'north')).toBeNull()
    // Typed as text, never read as a pattern
    expect(matchRange('Nordwind', '.*')).toBeNull()
  })
})

describe('sortWorkspaces', () => {
  // Requirements: PICKER-003.
  it('sorts by name, whatever the case, the accents and the order received', () => {
    const received = [workspace('z', 'zephyr'), workspace('10', 'Shop 10'), workspace('e', 'Éclair'), workspace('2', 'Shop 2'), workspace('f', 'Fable')]
    expect(names(sortWorkspaces(received, 'en'))).toEqual(['Éclair', 'Fable', 'Shop 2', 'Shop 10', 'zephyr'])
    expect(received[0].name).toBe('zephyr')
  })

  it('orders two workspaces of the same name by ID', () => {
    const sorted = sortWorkspaces([workspace('b', 'Acme'), workspace('a', 'acme')], 'en')
    expect(sorted.map(({ id }) => id)).toEqual(['a', 'b'])
  })
})

describe('searchWorkspaces', () => {
  // Requirements: PICKER-004.
  it('puts the names that start with the query first, then the other names, then the IDs', () => {
    const list = sortWorkspaces(
      [workspace('lumenold', 'Archive'), workspace('cafe', 'Café Lumen'), workspace('optics', 'Lumen Optics'), workspace('x', 'Other')],
      'en'
    )
    expect(names(searchWorkspaces(list, 'lumen'))).toEqual(['Lumen Optics', 'Café Lumen', 'Archive'])
    expect(searchWorkspaces(list, 'zzz')).toEqual([])
  })
})
