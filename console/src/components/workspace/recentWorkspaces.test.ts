import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { readRecentWorkspaces, RECENT_WORKSPACES_KEY, rememberWorkspace } from './recentWorkspaces'

describe('recent workspaces', () => {
  beforeEach(() => window.localStorage.clear())
  afterEach(() => vi.restoreAllMocks())

  // Requirements: PICKER-005.
  it('keeps the latest first, each one once', () => {
    for (const id of ['a', 'b', 'c', 'a']) rememberWorkspace(id)
    expect(readRecentWorkspaces()).toEqual(['a', 'c', 'b'])
  })

  it('does not grow without end', () => {
    for (let i = 0; i < 50; i++) rememberWorkspace(`ws${i}`)
    expect(readRecentWorkspaces().length).toBeLessThan(20)
    expect(readRecentWorkspaces()[0]).toBe('ws49')
  })

  it.each(['not json', '{"a":1}', 'null', '[1,null,{"id":"a"}]'])('reads %s as no recent workspace', (stored) => {
    window.localStorage.setItem(RECENT_WORKSPACES_KEY, stored)
    expect(readRecentWorkspaces()).toEqual([])
  })

  // Requirements: PICKER-011.
  it('goes on without a storage', () => {
    const denied = () => {
      throw new Error('blocked')
    }
    vi.spyOn(window.localStorage, 'getItem').mockImplementation(denied)
    vi.spyOn(window.localStorage, 'setItem').mockImplementation(denied)
    expect(() => rememberWorkspace('a')).not.toThrow()
    expect(readRecentWorkspaces()).toEqual([])
  })
})
