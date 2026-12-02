import { createElement, type ComponentType, type ReactElement } from 'react'
import { consoleModeStore, useConsoleMode, type ConsoleModeStore } from './consoleMode'
import { MobileDesktopOnly } from './MobileDesktopOnly'

/** A page component from `lazyRouteComponent`: its code loads on the first render or on `preload`. */
export type LazyPage = ComponentType & { preload?: () => Promise<void> | undefined }

export interface AdaptivePages {
  desktop: LazyPage
  /** The page's mobile view. Without one, a phone shows the "desktop only" notice. */
  mobile?: LazyPage
}

export type AdaptivePage = (() => ReactElement) & {
  preload: () => Promise<void>
  /** The two views, as given: the router test reads which routes have a mobile view. */
  pages: AdaptivePages
}

/**
 * A route component that shows the page's mobile view on a phone and the desktop page otherwise. Only the
 * code of the view shown is loaded, so a phone never downloads the desktop page.
 */
export function adaptiveRouteComponent(
  { desktop, mobile }: AdaptivePages,
  // For tests; the app uses the page's own store.
  store?: ConsoleModeStore
): AdaptivePage {
  const storeOf = () => store ?? consoleModeStore()

  function AdaptiveRoute() {
    const { mode, preferFull } = useConsoleMode(storeOf())
    if (mode === 'desktop') return createElement(desktop)
    return mobile ? createElement(mobile) : createElement(MobileDesktopOnly, { onFullConsole: preferFull })
  }

  AdaptiveRoute.preload = async (): Promise<void> => {
    if (storeOf().getSnapshot().mode === 'desktop') await desktop.preload?.()
    else await mobile?.preload?.()
  }

  AdaptiveRoute.pages = { desktop, mobile }

  return AdaptiveRoute
}
