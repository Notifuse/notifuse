import { describe, expect, it } from 'vitest'
import { FORBIDDEN_MODULES, MOBILE_FORBIDDEN_MODULES } from '../../scripts/bundleRules'

// The mobile sources as text, tests and the read door itself left out.
const sources = Object.entries(
  import.meta.glob<string>(['./**/*.{ts,tsx}', '!./**/*.test.{ts,tsx}', '!./readApi.ts'], {
    query: '?raw',
    import: 'default',
    eager: true
  })
)

interface ImportStatement {
  file: string
  typeOnly: boolean
  specifier: string
}

/** Every import and re-export of a file, dynamic `import()` included; `import type` and `export type` erase at build. */
function importsOf(file: string, code: string): ImportStatement[] {
  const pattern = /(?:^|\n)\s*(import|export)\s+(type\s+)?(?:[^'";]*?\s+from\s+)?['"]([^'"]+)['"]/g
  const statements = [...code.matchAll(pattern)].map((match) => ({
    file,
    typeOnly: Boolean(match[2]),
    specifier: match[3]
  }))
  const dynamic = [...code.matchAll(/\bimport\(\s*['"]([^'"]+)['"]\s*\)/g)].map((match) => ({
    file,
    typeOnly: false,
    specifier: match[1]
  }))
  return [...statements, ...dynamic]
}

/** The module id the bundler would see, close enough for the patterns: absolute from the console, or node_modules. */
function moduleId(file: string, specifier: string): string {
  if (!specifier.startsWith('.')) return `/node_modules/${specifier}/`
  // The glob keys are relative to src/mobile.
  const parts = ['src', 'mobile', ...file.split('/').slice(0, -1)]
  for (const part of specifier.split('/')) {
    if (part === '..') parts.pop()
    else if (part !== '.') parts.push(part)
  }
  return `/${parts.join('/')}`
}

const all = sources.flatMap(([file, code]) => importsOf(file.replace(/^\.\//, ''), code))
const values = all.filter((statement) => !statement.typeOnly)

describe('mobile imports', () => {
  it('reads value and type imports apart', () => {
    const sample = [
      "import { a, type B } from '../services/api/x'",
      "import type { C } from '../services/api/y'",
      "export { d } from '../../pages/Z'",
      "import '../side-effect'",
      "const Lazy = lazy(() => import('../services/api/w'))"
    ].join('\n')
    expect(importsOf('pages/P.tsx', sample).map((s) => [s.typeOnly, moduleId('pages/P.tsx', s.specifier)])).toEqual([
      [false, '/src/mobile/services/api/x'],
      [true, '/src/mobile/services/api/y'],
      [false, '/src/pages/Z'],
      [false, '/src/mobile/side-effect'],
      [false, '/src/mobile/services/api/w']
    ])
  })

  it('finds the mobile sources', () => {
    expect(sources.length).toBeGreaterThan(0)
    expect(values.length).toBeGreaterThan(0)
  })

  it('reaches services/api only through readApi, types aside', () => {
    const offenders = values.filter((statement) => /\/services\/api\//.test(moduleId(statement.file, statement.specifier)))
    expect(offenders).toEqual([])
  })

  it('runs no mutation', () => {
    const offenders = sources.filter(([, code]) => /\buseMutation\b/.test(code)).map(([file]) => file)
    expect(offenders).toEqual([])
  })

  it('sends no request of its own: no fetch, XMLHttpRequest or sendBeacon', () => {
    const offenders = sources
      .filter(([, code]) => /\bfetch\s*\(|\bXMLHttpRequest\b|\bsendBeacon\b/.test(code))
      .map(([file]) => file)
    expect(offenders).toEqual([])
  })

  it('imports no desktop page', () => {
    const offenders = values.filter((statement) => /^\/src\/pages\//.test(moduleId(statement.file, statement.specifier)))
    expect(offenders).toEqual([])
  })

  it('imports no module the build guard keeps out of a mobile page', () => {
    const patterns = [...FORBIDDEN_MODULES, ...MOBILE_FORBIDDEN_MODULES]
    const offenders = values.filter((statement) => {
      const id = moduleId(statement.file, statement.specifier)
      return patterns.some((pattern) => pattern.test(id) || pattern.test(`${id}.ts`) || pattern.test(`${id}.tsx`))
    })
    expect(offenders).toEqual([])
  })
})
