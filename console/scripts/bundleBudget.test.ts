import { describe, it, expect } from 'vitest'
import { checkBundle, codeBytes, type BudgetChunk, type BudgetOptions } from './bundleBudget'

const chunk = (fileName: string, over: Partial<BudgetChunk> = {}): BudgetChunk => ({
  fileName,
  isEntry: false,
  facadeModuleId: null,
  imports: [],
  moduleIds: [],
  bytes: 100,
  ...over
})

const options = (over: Partial<BudgetOptions> = {}): BudgetOptions => ({
  forbidden: [/node_modules\/@tiptap\//, /src\/components\/templates\/(?!templateCategories\.ts$)/],
  mobileForbidden: [/node_modules\/echarts\//],
  maxEntryBytes: 1000,
  mobilePagesDir: '/app/src/mobile/pages/',
  mobilePageCount: 0,
  maxMobileBytes: 1500,
  ...over
})

const noImporters = () => []

describe('checkBundle', () => {
  it('passes a clean bundle', () => {
    const chunks = [chunk('index.js', { isEntry: true, moduleIds: ['/app/src/main.tsx'] })]
    expect(checkBundle(chunks, options(), noImporters)).toEqual([])
  })

  it('fails on a forbidden module in the entry chunk', () => {
    const chunks = [chunk('index.js', { isEntry: true, moduleIds: ['/app/node_modules/@tiptap/core/index.js'] })]
    const problems = checkBundle(chunks, options(), noImporters)
    expect(problems).toHaveLength(1)
    expect(problems[0]).toContain('@tiptap/core')
    expect(problems[0]).toContain('index.js')
  })

  it('fails on a forbidden module in a chunk the entry imports statically', () => {
    const chunks = [
      chunk('index.js', { isEntry: true, imports: ['vendor.js'] }),
      chunk('vendor.js', { imports: ['deep.js'] }),
      chunk('deep.js', { moduleIds: ['/app/node_modules/@tiptap/core/index.js'] })
    ]
    expect(checkBundle(chunks, options(), noImporters)).toHaveLength(1)
  })

  it('lets a forbidden module live in a chunk loaded on demand', () => {
    const chunks = [
      chunk('index.js', { isEntry: true }),
      chunk('Editor.js', { facadeModuleId: '/app/src/pages/TemplatesPage.tsx', moduleIds: ['/app/node_modules/@tiptap/core/index.js'] })
    ]
    expect(checkBundle(chunks, options(), noImporters)).toEqual([])
  })

  it('allows the light templates file the router needs and refuses the rest of templates', () => {
    const allowed = [chunk('index.js', { isEntry: true, moduleIds: ['/app/src/components/templates/templateCategories.ts'] })]
    expect(checkBundle(allowed, options(), noImporters)).toEqual([])
    const refused = [chunk('index.js', { isEntry: true, moduleIds: ['/app/src/components/templates/TemplateEditor.tsx'] })]
    expect(checkBundle(refused, options(), noImporters)).toHaveLength(1)
  })

  it('fails over budget and gives both sizes', () => {
    const chunks = [chunk('index.js', { isEntry: true, imports: ['vendor.js'], bytes: 600 }), chunk('vendor.js', { bytes: 500 })]
    const problems = checkBundle(chunks, options(), noImporters)
    expect(problems).toHaveLength(1)
    expect(problems[0]).toContain('1100')
    expect(problems[0]).toContain('1000')
  })

  it('counts a chunk shared by the entry and a mobile page once', () => {
    const chunks = [
      chunk('index.js', { isEntry: true, imports: ['shared.js'], bytes: 600 }),
      chunk('shared.js', { bytes: 300 }),
      chunk('MobileX.js', { facadeModuleId: '/app/src/mobile/pages/MobileX.tsx', imports: ['shared.js', 'own.js'], bytes: 200 }),
      chunk('own.js', { bytes: 300 })
    ]
    // 600 + 300 + 200 + 300 = 1400, under 1500; counting shared.js twice would make it 1700.
    expect(checkBundle(chunks, options({ mobilePageCount: 1 }), noImporters)).toEqual([])
    expect(checkBundle(chunks, options({ mobilePageCount: 1, maxMobileBytes: 1399 }), noImporters)).toHaveLength(1)
  })

  it('applies the mobile list to mobile pages and not to the entry', () => {
    const chunks = [
      chunk('index.js', { isEntry: true }),
      chunk('MobileX.js', { facadeModuleId: '/app/src/mobile/pages/MobileX.tsx', moduleIds: ['/app/node_modules/echarts/core.js'] })
    ]
    const problems = checkBundle(chunks, options({ mobilePageCount: 1 }), noImporters)
    expect(problems).toHaveLength(1)
    expect(problems[0]).toContain('MobileX.js')
  })

  it('fails when a mobile page has no chunk of its own, so it cannot go unchecked', () => {
    const chunks = [chunk('index.js', { isEntry: true, moduleIds: ['/app/src/mobile/pages/MobileX.tsx'] })]
    const problems = checkBundle(chunks, options({ mobilePageCount: 1 }), noImporters)
    expect(problems).toHaveLength(1)
    expect(problems[0]).toMatch(/mobile page/)
  })

  it('reports the import chain of a forbidden module, inside the checked chunks only', () => {
    const chunks = [
      chunk('index.js', {
        isEntry: true,
        facadeModuleId: '/app/src/main.tsx',
        moduleIds: ['/app/src/main.tsx', '/app/src/layout.tsx', '/app/node_modules/@tiptap/core/index.js']
      })
    ]
    const importers: Record<string, string[]> = {
      '/app/node_modules/@tiptap/core/index.js': ['/app/src/pages/Lazy.tsx', '/app/src/layout.tsx'],
      '/app/src/layout.tsx': ['/app/src/main.tsx']
    }
    const [problem] = checkBundle(chunks, options(), (id) => importers[id] ?? [])
    expect(problem).toContain('src/main.tsx → src/layout.tsx → node_modules/@tiptap/core/index.js')
    expect(problem).not.toContain('Lazy.tsx')
  })
})

describe('codeBytes', () => {
  it('measures UTF-8 bytes, as written to disk, not UTF-16 units', () => {
    expect(codeBytes('ab')).toBe(2)
    expect(codeBytes('日本')).toBe(6)
  })
})
