import { describe, it, expect, vi } from 'vitest'
import { clearPreloadFlag, handlePreloadError, PRELOAD_RELOAD_FLAG } from '../lib/preloadError'

interface FakeStorage {
  getItem: (key: string) => string | null
  setItem: (key: string, value: string) => void
  removeItem: (key: string) => void
}

function memoryStorage(initial: Record<string, string> = {}): FakeStorage & { data: Record<string, string> } {
  const data = { ...initial }
  return {
    data,
    getItem: (key) => (key in data ? data[key] : null),
    setItem: (key, value) => {
      data[key] = value
    },
    removeItem: (key) => {
      delete data[key]
    }
  }
}

function throwingStorage(): FakeStorage {
  const fail = () => {
    throw new Error('storage disabled')
  }
  return { getItem: fail, setItem: fail, removeItem: fail }
}

const preloadEvent = () => new Event('vite:preloadError', { cancelable: true })

describe('handlePreloadError', () => {
  it.each([
    { flag: 'absent', storage: () => memoryStorage(), reloads: true },
    { flag: 'set', storage: () => memoryStorage({ [PRELOAD_RELOAD_FLAG]: '1' }), reloads: false },
    // Without storage nothing would stop a reload loop, so the error goes to the error boundary.
    { flag: 'storage throws', storage: throwingStorage, reloads: false }
  ])('when the flag is $flag, reloads: $reloads', ({ storage, reloads }) => {
    const reload = vi.fn()
    const event = preloadEvent()
    handlePreloadError(event, { storage: storage(), reload })

    expect(reload).toHaveBeenCalledTimes(reloads ? 1 : 0)
    // A prevented event resolves the import instead of throwing, so it is prevented only when the
    // page is about to reload.
    expect(event.defaultPrevented).toBe(reloads)
  })

  it('sets the flag before reloading', () => {
    const storage = memoryStorage()
    const reload = vi.fn(() => {
      expect(storage.data[PRELOAD_RELOAD_FLAG]).toBe('1')
    })
    handlePreloadError(preloadEvent(), { storage, reload })
    expect(reload).toHaveBeenCalled()
  })

  it('reloads again after a successful load cleared the flag', () => {
    const storage = memoryStorage()
    const reload = vi.fn()
    handlePreloadError(preloadEvent(), { storage, reload })
    clearPreloadFlag(storage)
    handlePreloadError(preloadEvent(), { storage, reload })
    expect(reload).toHaveBeenCalledTimes(2)
  })
})

describe('clearPreloadFlag', () => {
  it('removes the flag', () => {
    const storage = memoryStorage({ [PRELOAD_RELOAD_FLAG]: '1' })
    clearPreloadFlag(storage)
    expect(storage.data).toEqual({})
  })

  it('ignores a storage that throws', () => {
    expect(() => clearPreloadFlag(throwingStorage())).not.toThrow()
  })
})
