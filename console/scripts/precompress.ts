import { existsSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { extname, join, resolve } from 'node:path'
import { constants, gzipSync } from 'node:zlib'
import type { Plugin } from 'vite'

// The Go server (RootHandler.serveConsole) sends `<file>.gz` to a client that accepts gzip,
// so a self-hosted binary with no compressing proxy in front of it still sends the console
// compressed. Compressing once at build time lets it use the highest level, which would
// cost too much per request.

/** Extensions of the text files the build compresses. */
export const PRECOMPRESS_EXTENSIONS: ReadonlySet<string> = new Set(['.js', '.css', '.svg', '.json', '.html'])

/** A file must be over this many bytes to get a .gz: below it, gzip's own overhead eats the gain. */
export const PRECOMPRESS_MIN_BYTES = 1024

function walk(dir: string): string[] {
  const files: string[] = []
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name)
    if (entry.isDirectory()) files.push(...walk(full))
    else if (entry.isFile()) files.push(full)
  }
  return files
}

/**
 * Writes `<file>.gz` (zlib level 9) beside every text file of `dir` over
 * PRECOMPRESS_MIN_BYTES, overwriting an older one, and returns the paths written.
 *
 * The server sends whatever .gz it finds beside a file, so a .gz that would not match
 * its original is removed rather than left: one beside a file that is now too small,
 * or whose compressed form would be no smaller than the file itself.
 */
export function precompressDir(dir: string): string[] {
  if (!existsSync(dir)) return []
  const written: string[] = []
  for (const file of walk(dir)) {
    if (!PRECOMPRESS_EXTENSIONS.has(extname(file))) continue
    const target = `${file}.gz`
    const original = readFileSync(file)
    const compressed =
      original.length > PRECOMPRESS_MIN_BYTES ? gzipSync(original, { level: constants.Z_BEST_COMPRESSION }) : null
    if (compressed && compressed.length < original.length) {
      writeFileSync(target, compressed)
      written.push(target)
    } else if (existsSync(target) && statSync(target).isFile()) {
      rmSync(target)
    }
  }
  return written
}

/** Build-only Vite plugin running precompressDir over the output directory. */
export function precompress(): Plugin {
  let outDir = ''
  // closeBundle also runs after a failed build: compress only an output this build wrote.
  let written = false
  return {
    name: 'notifuse:precompress',
    apply: 'build',
    configResolved(config) {
      outDir = resolve(config.root, config.build.outDir)
    },
    writeBundle() {
      written = true
    },
    closeBundle() {
      if (written) precompressDir(outDir)
    },
  }
}
