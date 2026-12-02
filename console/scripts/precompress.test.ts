// @vitest-environment node
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { randomBytes } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { gunzipSync, gzipSync } from 'node:zlib'
import type { Plugin } from 'vite'
import { PRECOMPRESS_MIN_BYTES, precompress, precompressDir } from './precompress'

let dir: string

beforeEach(() => {
  dir = mkdtempSync(join(tmpdir(), 'precompress-'))
})

afterEach(() => {
  rmSync(dir, { recursive: true, force: true })
})

function write(name: string, data: string | Buffer): Buffer {
  const full = join(dir, name)
  mkdirSync(join(full, '..'), { recursive: true })
  const bytes = typeof data === 'string' ? Buffer.from(data) : data
  writeFileSync(full, bytes)
  return bytes
}

// Text that compresses well and is a little over the threshold.
const compressible = (bytes: number) => 'export const x = 1;\n'.repeat(Math.ceil(bytes / 20)).slice(0, bytes)

describe('precompressDir', () => {
  it.each(['app.js', 'style.css', 'logo.svg', 'data.json', 'index.html', 'assets/nested/chunk.js'])(
    'writes a .gz beside %s whose gunzip is the original',
    (name) => {
      const original = write(name, compressible(PRECOMPRESS_MIN_BYTES + 1))
      precompressDir(dir)
      const gz = readFileSync(join(dir, name + '.gz'))
      expect(gunzipSync(gz).equals(original)).toBe(true)
    }
  )

  it('compresses at the highest zlib level', () => {
    const original = write('app.js', compressible(20_000))
    precompressDir(dir)
    const gz = readFileSync(join(dir, 'app.js.gz'))
    expect(gz.equals(gzipSync(original, { level: 9 }))).toBe(true)
  })

  it('leaves a file at or under the threshold uncompressed', () => {
    write('exact.js', compressible(PRECOMPRESS_MIN_BYTES))
    write('small.css', 'body{}')
    precompressDir(dir)
    expect(existsSync(join(dir, 'exact.js.gz'))).toBe(false)
    expect(existsSync(join(dir, 'small.css.gz'))).toBe(false)
  })

  it.each(['font.woff2', 'image.png', 'favicon.ico', 'map.js.map', 'already.js.gz', 'README'])(
    'leaves %s uncompressed',
    (name) => {
      write(name, compressible(10_000))
      precompressDir(dir)
      expect(existsSync(join(dir, name + '.gz'))).toBe(false)
    }
  )

  it('overwrites a stale .gz', () => {
    const original = write('app.js', compressible(5_000))
    writeFileSync(join(dir, 'app.js.gz'), gzipSync(Buffer.from('stale content')))
    precompressDir(dir)
    expect(gunzipSync(readFileSync(join(dir, 'app.js.gz'))).equals(original)).toBe(true)
  })

  // The server sends any .gz it finds beside a file, so one that no longer
  // matches its original would be served in its place.
  it('removes a stale .gz beside a file that no longer qualifies', () => {
    write('small.js', 'export {}')
    writeFileSync(join(dir, 'small.js.gz'), gzipSync(Buffer.from('stale content')))
    precompressDir(dir)
    expect(existsSync(join(dir, 'small.js.gz'))).toBe(false)
  })

  it('writes no .gz that would be larger than the original', () => {
    write('random.js', randomBytes(4_096))
    precompressDir(dir)
    expect(existsSync(join(dir, 'random.js.gz'))).toBe(false)
  })

  it('returns the files it wrote', () => {
    write('a.js', compressible(5_000))
    write('b/c.css', compressible(5_000))
    write('small.js', 'x')
    expect(precompressDir(dir).sort()).toEqual([join(dir, 'a.js.gz'), join(dir, 'b/c.css.gz')])
  })

  it('does nothing on a missing directory', () => {
    expect(precompressDir(join(dir, 'absent'))).toEqual([])
  })
})

type Hook = (...args: unknown[]) => unknown
function hook(plugin: Plugin, name: 'configResolved' | 'writeBundle' | 'closeBundle'): Hook {
  const h = plugin[name] as unknown as Hook | { handler: Hook }
  return typeof h === 'function' ? h : h.handler
}

describe('precompress plugin', () => {
  it('runs only on vite build', () => {
    expect(precompress().apply).toBe('build')
  })

  it('compresses the resolved outDir once the bundle is written', () => {
    const original = write('dist/assets/index-abc.js', compressible(5_000))
    const plugin = precompress()
    hook(plugin, 'configResolved').call({}, { root: dir, build: { outDir: 'dist' } })
    hook(plugin, 'writeBundle').call({})
    hook(plugin, 'closeBundle').call({})
    const gz = readFileSync(join(dir, 'dist/assets/index-abc.js.gz'))
    expect(gunzipSync(gz).equals(original)).toBe(true)
  })

  // closeBundle also runs after a failed build, whose outDir holds whatever the
  // previous build or the failure left there.
  it('writes nothing when the bundle was never written', () => {
    write('dist/assets/index-abc.js', compressible(5_000))
    const plugin = precompress()
    hook(plugin, 'configResolved').call({}, { root: dir, build: { outDir: 'dist' } })
    hook(plugin, 'closeBundle').call({})
    expect(existsSync(join(dir, 'dist/assets/index-abc.js.gz'))).toBe(false)
  })
})
