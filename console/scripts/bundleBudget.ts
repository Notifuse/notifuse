// Build guard: what the first load of the console may contain, and how much of it.
//
// Every page loads on demand, so the entry chunk holds only the layouts, the router and what they
// share. One static import of an editor from a shared file would bring megabytes back into it,
// with nothing failing: this check makes the build fail instead, and names the import chain.
import { readdirSync } from 'fs'
import type { Plugin } from 'vite'

export interface BudgetChunk {
  fileName: string
  isEntry: boolean
  facadeModuleId: string | null
  /** Chunks this one imports statically. */
  imports: string[]
  moduleIds: string[]
  bytes: number
}

export interface BudgetOptions {
  /** Modules that may be neither in the entry closure nor in a mobile page closure. */
  forbidden: RegExp[]
  /** Modules that may not be in a mobile page closure either (charts and maps load on demand there). */
  mobileForbidden: RegExp[]
  /** Bytes of the entry closure. */
  maxEntryBytes: number
  /** Absolute path of the folder whose files are the mobile pages, ending with a slash. */
  mobilePagesDir: string
  /** How many mobile pages exist: each must have its own chunk. */
  mobilePageCount: number
  /** Bytes of the entry closure plus one mobile page closure. */
  maxMobileBytes: number
}

/** Bytes of a chunk's code as written to disk. */
export function codeBytes(code: string): number {
  return Buffer.byteLength(code, 'utf8')
}

/** The chunk and every chunk it imports statically, transitively. */
function closure(start: BudgetChunk, byName: Map<string, BudgetChunk>): BudgetChunk[] {
  const seen = new Map<string, BudgetChunk>()
  const queue = [start]
  while (queue.length > 0) {
    const current = queue.pop() as BudgetChunk
    if (seen.has(current.fileName)) continue
    seen.set(current.fileName, current)
    for (const name of current.imports) {
      const next = byName.get(name)
      if (next) queue.push(next)
    }
  }
  return [...seen.values()]
}

const bytesOf = (chunks: BudgetChunk[]) => chunks.reduce((sum, chunk) => sum + chunk.bytes, 0)

const short = (id: string) => id.replace(/^.*?\/(node_modules|src)\//, '$1/')

/**
 * How a module got into the checked chunks: the shortest chain of importers from a module with no
 * importer inside them (the entry or a page), down to the module itself.
 */
function importChain(id: string, inside: Set<string>, importersOf: (id: string) => readonly string[]): string {
  const parent = new Map<string, string | null>([[id, null]])
  const queue = [id]
  let root = id
  while (queue.length > 0) {
    const current = queue.shift() as string
    const importers = importersOf(current).filter((importer) => inside.has(importer))
    if (importers.length === 0) {
      root = current
      break
    }
    for (const importer of importers) {
      if (parent.has(importer)) continue
      parent.set(importer, current)
      queue.push(importer)
    }
  }
  const chain: string[] = []
  for (let step: string | null = root; step !== null; step = parent.get(step) ?? null) chain.push(short(step))
  return chain.join(' → ')
}

function forbiddenProblems(
  label: string,
  chunks: BudgetChunk[],
  patterns: RegExp[],
  importersOf: (id: string) => readonly string[]
): string[] {
  const modules = chunks.flatMap((chunk) => chunk.moduleIds)
  const offending = modules.filter((id) => patterns.some((pattern) => pattern.test(id)))
  if (offending.length === 0) return []
  const listed = offending.slice(0, 20).map(short).join(', ')
  const more = offending.length > 20 ? ` and ${offending.length - 20} more` : ''
  const chain = importChain(offending[0], new Set(modules), importersOf)
  return [`${label} hold modules that must load on demand: ${listed}${more}. Imported through ${chain}.`]
}

/** The problems of a build, empty when it passes. */
export function checkBundle(
  chunks: BudgetChunk[],
  options: BudgetOptions,
  importersOf: (id: string) => readonly string[]
): string[] {
  const byName = new Map(chunks.map((chunk) => [chunk.fileName, chunk]))
  const problems: string[] = []

  for (const entry of chunks.filter((chunk) => chunk.isEntry)) {
    const entryClosure = closure(entry, byName)
    const label = `The entry chunk ${entry.fileName} and its static imports`
    problems.push(...forbiddenProblems(label, entryClosure, options.forbidden, importersOf))
    const bytes = bytesOf(entryClosure)
    if (bytes > options.maxEntryBytes) {
      problems.push(`${label} weigh ${bytes} bytes, over the budget of ${options.maxEntryBytes}.`)
    }

    const pages = chunks.filter((chunk) => chunk.facadeModuleId?.startsWith(options.mobilePagesDir))
    if (pages.length !== options.mobilePageCount) {
      problems.push(
        `${options.mobilePageCount} mobile page file(s) but ${pages.length} mobile page chunk(s): a mobile page imported statically somewhere lands in another chunk and goes unchecked.`
      )
    }
    for (const page of pages) {
      const pageClosure = closure(page, byName)
      const pageLabel = `The mobile page chunk ${page.fileName} and its static imports`
      const patterns = [...options.forbidden, ...options.mobileForbidden]
      problems.push(...forbiddenProblems(pageLabel, pageClosure, patterns, importersOf))
      const names = new Set(entryClosure.map((chunk) => chunk.fileName))
      const total = bytes + bytesOf(pageClosure.filter((chunk) => !names.has(chunk.fileName)))
      if (total > options.maxMobileBytes) {
        problems.push(`${pageLabel}, with the entry, weigh ${total} bytes, over the budget of ${options.maxMobileBytes}.`)
      }
    }
  }
  return problems
}

function countFiles(dir: string): number {
  try {
    return readdirSync(dir).filter((name) => /\.tsx?$/.test(name) && !/\.test\.tsx?$/.test(name)).length
  } catch {
    return 0
  }
}

/** The Vite plugin: checks the bundle as written, on `vite build` only. */
export function bundleBudget(options: Omit<BudgetOptions, 'mobilePageCount'>): Plugin {
  return {
    name: 'notifuse:bundle-budget',
    apply: 'build',
    writeBundle(_outputOptions, bundle) {
      const chunks: BudgetChunk[] = []
      for (const output of Object.values(bundle)) {
        if (output.type !== 'chunk') continue
        chunks.push({
          fileName: output.fileName,
          isEntry: output.isEntry,
          facadeModuleId: output.facadeModuleId,
          imports: output.imports,
          moduleIds: output.moduleIds,
          bytes: codeBytes(output.code)
        })
      }
      const problems = checkBundle(
        chunks,
        { ...options, mobilePageCount: countFiles(options.mobilePagesDir) },
        (id) => this.getModuleInfo(id)?.importers ?? []
      )
      if (problems.length > 0) this.error(problems.join('\n'))
    }
  }
}
