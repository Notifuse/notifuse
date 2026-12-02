import { describe, expect, it } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import {
  CONSOLE_VIEW_KEY,
  PHONE_QUERY,
  createConsoleModeStore,
  useConsoleMode,
  type ConsoleModeWindow
} from './consoleMode'

/** A device by what the phone query sees: pointer and screen size. */
interface Device {
  name: string
  coarse: boolean
  width: number
  height: number
}

const DEVICES: Device[] = [
  { name: 'portrait phone', coarse: true, width: 390, height: 844 },
  { name: 'landscape phone', coarse: true, width: 844, height: 390 },
  { name: 'tablet', coarse: true, width: 820, height: 1180 },
  { name: 'narrow desktop window', coarse: false, width: 500, height: 900 },
  { name: 'wide desktop', coarse: false, width: 1440, height: 900 }
]

/** Evaluates PHONE_QUERY the way a browser would, for the device given. */
function phoneQueryMatches(device: Device): boolean {
  return device.coarse && (device.width <= 767 || device.height <= 500)
}

type Stored = 'absent' | 'auto' | 'full' | 'garbage' | 'throws'

function fakeWindow(device: Device, stored: Stored, options: { writeThrows?: boolean } = {}) {
  let current = device
  let value: string | null = stored === 'absent' || stored === 'throws' ? null : stored
  const storageListeners: ((event: StorageEvent) => void)[] = []
  const queries: string[] = []
  const win: ConsoleModeWindow = {
    localStorage: {
      getItem: (key) => {
        if (stored === 'throws') throw new Error('blocked')
        return key === CONSOLE_VIEW_KEY ? value : null
      },
      setItem: (key, next) => {
        if (options.writeThrows) throw new Error('blocked')
        if (key === CONSOLE_VIEW_KEY) value = next
      }
    },
    matchMedia: (query) => {
      queries.push(query)
      return { matches: query === PHONE_QUERY && phoneQueryMatches(current) }
    },
    addEventListener: (_type, listener) => {
      storageListeners.push(listener)
    }
  }
  return {
    win,
    queries,
    stored: () => value,
    rotate: (next: Device) => {
      current = next
    },
    otherTabWrites: (newValue: string | null, key = CONSOLE_VIEW_KEY) => {
      const event = { key, newValue } as StorageEvent
      storageListeners.forEach((listener) => listener(event))
    }
  }
}

describe('createConsoleModeStore', () => {
  const STORED: Stored[] = ['absent', 'auto', 'full', 'garbage', 'throws']
  const cases = DEVICES.flatMap((device) =>
    STORED.map((stored) => ({
      device,
      stored,
      // Only a phone shows the mobile view, unless its user chose the full console.
      expected: phoneQueryMatches(device) && stored !== 'full' ? 'mobile' : 'desktop'
    }))
  )

  it.each(cases)('$device.name with stored $stored → $expected', ({ device, stored, expected }) => {
    const { win } = fakeWindow(device, stored)
    expect(createConsoleModeStore(win).getSnapshot().mode).toBe(expected)
  })

  it('asks the browser the phone query', () => {
    const fake = fakeWindow(DEVICES[0], 'absent')
    createConsoleModeStore(fake.win)
    expect(fake.queries).toContain(PHONE_QUERY)
  })

  it('keeps the mode when the phone rotates or the window resizes after load', () => {
    const fake = fakeWindow(DEVICES[0], 'absent')
    const store = createConsoleModeStore(fake.win)
    fake.rotate(DEVICES[2])
    expect(store.getSnapshot().mode).toBe('mobile')
  })

  it('switches to the desktop console and back, storing the choice', () => {
    const fake = fakeWindow(DEVICES[0], 'absent')
    const store = createConsoleModeStore(fake.win)
    store.preferFull()
    expect(store.getSnapshot().mode).toBe('desktop')
    expect(fake.stored()).toBe('full')
    store.preferAuto()
    expect(store.getSnapshot().mode).toBe('mobile')
    expect(fake.stored()).toBe('auto')
  })

  it('looks at the device again when the user asks for the mobile view', () => {
    const fake = fakeWindow(DEVICES[4], 'absent')
    const store = createConsoleModeStore(fake.win)
    fake.rotate(DEVICES[0])
    store.preferAuto()
    expect(store.getSnapshot()).toEqual({ mode: 'mobile', phone: true })
  })

  it('still switches for this visit when the choice cannot be stored', () => {
    const fake = fakeWindow(DEVICES[0], 'absent', { writeThrows: true })
    const store = createConsoleModeStore(fake.win)
    store.preferFull()
    expect(store.getSnapshot().mode).toBe('desktop')
  })

  it('follows a switch made in another tab, and ignores other keys', () => {
    const fake = fakeWindow(DEVICES[0], 'absent')
    const store = createConsoleModeStore(fake.win)
    fake.otherTabWrites('full', 'notifuse.sidebar.collapsed')
    expect(store.getSnapshot().mode).toBe('mobile')
    fake.otherTabWrites('full')
    expect(store.getSnapshot().mode).toBe('desktop')
    fake.otherTabWrites(null)
    expect(store.getSnapshot().mode).toBe('mobile')
  })

  it('reports whether the device was a phone at load', () => {
    expect(createConsoleModeStore(fakeWindow(DEVICES[0], 'full').win).getSnapshot().phone).toBe(true)
    expect(createConsoleModeStore(fakeWindow(DEVICES[4], 'absent').win).getSnapshot().phone).toBe(false)
  })
})

describe('useConsoleMode', () => {
  it('re-renders a mounted component on each switch', () => {
    const store = createConsoleModeStore(fakeWindow(DEVICES[0], 'absent').win)
    const { result } = renderHook(() => useConsoleMode(store))
    expect(result.current.mode).toBe('mobile')
    act(() => result.current.preferFull())
    expect(result.current.mode).toBe('desktop')
    act(() => result.current.preferAuto())
    expect(result.current.mode).toBe('mobile')
  })

  it('updates a mounted component when another tab switches', () => {
    const fake = fakeWindow(DEVICES[0], 'absent')
    const store = createConsoleModeStore(fake.win)
    const { result } = renderHook(() => useConsoleMode(store))
    act(() => fake.otherTabWrites('full'))
    expect(result.current.mode).toBe('desktop')
  })
})
