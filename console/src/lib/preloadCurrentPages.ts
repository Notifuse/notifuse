interface PreloadableComponent {
  preload?: () => Promise<void>
}

interface RouterLike<TLocation> {
  matchRoutes: (location: TLocation) => ReadonlyArray<{ routeId: string }>
  routesById: Record<string, { options: { component?: unknown } }>
}

/**
 * Starts loading the code of the pages a location shows. The router only renders once the
 * translations are active, so without this the page's chunk would wait for the catalogue instead
 * of loading beside it. A page that fails to load is left to the router, which shows its error or
 * reloads when it renders the page.
 */
export function preloadCurrentPages<TLocation>(router: RouterLike<TLocation>, location: TLocation): void {
  for (const { routeId } of router.matchRoutes(location)) {
    const component = router.routesById[routeId]?.options.component as PreloadableComponent | undefined
    // The router's own loader keeps the error: nothing to handle here.
    component?.preload?.()?.catch(() => undefined)
  }
}
