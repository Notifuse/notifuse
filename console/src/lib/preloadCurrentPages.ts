interface PreloadableComponent {
  preload?: () => Promise<void>
}

interface RouterLike<TLocation> {
  state: { location: TLocation }
  matchRoutes: (location: TLocation) => ReadonlyArray<{ routeId: string }>
  routesById: Record<string, { options: { component?: unknown } }>
}

/**
 * Starts loading the code of the pages the current URL shows. The router only renders once the
 * translations are active, so without this the page's chunk would wait for the catalogue instead
 * of loading beside it. Resolves once every page is loaded, and rejects when one fails.
 */
export async function preloadCurrentPages<TLocation>(router: RouterLike<TLocation>): Promise<void> {
  const loads = router.matchRoutes(router.state.location).map(({ routeId }) => {
    const component = router.routesById[routeId]?.options.component as PreloadableComponent | undefined
    return component?.preload?.()
  })
  await Promise.all(loads)
}
