// The module patterns the build guard (bundleBudget.ts) refuses, shared with the test that scans the
// mobile pages' own imports (src/mobile/mobileImports.test.ts). Module ids are absolute paths.

/** Neither in the entry closure nor in a mobile page closure. */
export const FORBIDDEN_MODULES: RegExp[] = [
  /\/node_modules\/(@tiptap|prosemirror-[^/]+|@xyflow|monaco-editor|@monaco-editor|emoji-mart|@emoji-mart|yjs|highlight\.js|lowlight)\//,
  /\/src\/components\/(email_builder|blog_editor)\//,
  /\/src\/components\/file_manager\/(fileManager|FileExplorer)\.tsx$/,
  // templateCategories.ts is what the router's search parsing needs from templates.
  /\/src\/components\/templates\/(?!templateCategories\.ts$)/,
  /\/src\/components\/automations\/(AutomationEditor|AutomationFlowEditor|NodeConfigPanel|NodePalette)\.tsx$/,
  /\/src\/components\/automations\/(nodes|config)\//
]

/** Not in a mobile page closure either: charts and maps load on demand there. */
export const MOBILE_FORBIDDEN_MODULES: RegExp[] = [
  /\/node_modules\/(echarts|zrender|echarts-for-react)\//,
  /\/src\/lib\/echarts\.ts$/,
  /\/src\/components\/web_analytics\/(CountryMapView|LiveSessionMap)\.tsx$/,
  /\/worldGeo\.json$/
]
