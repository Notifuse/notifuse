import { describe, expect, it, vi } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import type { ComponentType } from 'react'
import { adaptiveRouteComponent, type LazyPage } from './adaptiveRoute'
import { createConsoleModeStore, type ConsoleModeStore } from './consoleMode'

vi.mock('./MobileDesktopOnly', () => ({
  MobileDesktopOnly: ({ onFullConsole }: { onFullConsole?: () => void }) => (
    <button type="button" onClick={onFullConsole}>
      desktop only
    </button>
  )
}))

type MockedPage = LazyPage & { preload: ReturnType<typeof vi.fn<() => Promise<void>>> }

function lazyPage(text: string): MockedPage {
  const preload = vi.fn<() => Promise<void>>(() => Promise.resolve())
  return Object.assign((() => <p>{text}</p>) as ComponentType, { preload })
}

function storeIn(mode: 'mobile' | 'desktop'): ConsoleModeStore {
  return createConsoleModeStore({
    localStorage: { getItem: () => null, setItem: () => undefined },
    matchMedia: () => ({ matches: mode === 'mobile' }),
    addEventListener: () => undefined
  })
}

describe('adaptiveRouteComponent', () => {
  const cases = [
    { mode: 'mobile', mobileView: true, shows: 'mobile page' },
    { mode: 'mobile', mobileView: false, shows: 'desktop only' },
    { mode: 'desktop', mobileView: true, shows: 'desktop page' },
    { mode: 'desktop', mobileView: false, shows: 'desktop page' }
  ] as const

  it.each(cases)('$mode mode, mobile view given: $mobileView → $shows', ({ mode, mobileView, shows }) => {
    const desktop = lazyPage('desktop page')
    const mobile = lazyPage('mobile page')
    const Adaptive = adaptiveRouteComponent({ desktop, mobile: mobileView ? mobile : undefined }, storeIn(mode))
    render(<Adaptive />)
    expect(screen.getByText(shows)).toBeInTheDocument()
    for (const other of ['mobile page', 'desktop page', 'desktop only'].filter((text) => text !== shows)) {
      expect(screen.queryByText(other)).toBeNull()
    }
  })

  it.each([
    { mode: 'mobile', called: 'mobile' },
    { mode: 'desktop', called: 'desktop' }
  ] as const)('preloads only the $called view in $mode mode', async ({ mode, called }) => {
    const desktop = lazyPage('desktop page')
    const mobile = lazyPage('mobile page')
    await adaptiveRouteComponent({ desktop, mobile }, storeIn(mode)).preload()
    expect(desktop.preload).toHaveBeenCalledTimes(called === 'desktop' ? 1 : 0)
    expect(mobile.preload).toHaveBeenCalledTimes(called === 'mobile' ? 1 : 0)
  })

  it('preloads nothing on a phone when the page has no mobile view', async () => {
    const desktop = lazyPage('desktop page')
    await adaptiveRouteComponent({ desktop }, storeIn('mobile')).preload()
    expect(desktop.preload).not.toHaveBeenCalled()
  })

  it('renders the desktop page in place when the notice switches to the full console', () => {
    const store = storeIn('mobile')
    const Adaptive = adaptiveRouteComponent({ desktop: lazyPage('desktop page') }, store)
    render(<Adaptive />)
    act(() => screen.getByRole('button', { name: 'desktop only' }).click())
    expect(screen.getByText('desktop page')).toBeInTheDocument()
  })
})
