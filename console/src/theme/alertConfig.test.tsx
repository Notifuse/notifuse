import { describe, it, expect } from 'vitest'
import { readdirSync, readFileSync } from 'fs'
import { resolve } from 'path'
import type { ReactNode } from 'react'
import { render } from '@testing-library/react'
import { Alert, Button, ConfigProvider } from 'antd'
import { antdTheme } from './antdTheme'
import { alertConfig } from './alertConfig'

function renderNote(note: ReactNode) {
  return render(
    <ConfigProvider theme={antdTheme} alert={alertConfig}>
      {note}
    </ConfigProvider>
  )
}

function noteOf(container: HTMLElement): HTMLElement {
  const note = container.querySelector<HTMLElement>('.ant-alert')
  expect(note).not.toBeNull()
  return note!
}

function iconOf(container: HTMLElement): HTMLElement {
  const icon = container.querySelector<HTMLElement>('.ant-alert-icon')
  expect(icon).not.toBeNull()
  expect(icon!.querySelector('svg')).toBeNull()
  return icon!
}

describe('notes', () => {
  it.each([
    ['info', 'i', 'rgb(244, 253, 255)', 'rgb(220, 250, 254)', 'rgb(0, 117, 149)'],
    ['success', '✓', 'rgb(246, 254, 248)', 'rgb(226, 252, 233)', 'rgb(0, 128, 51)'],
    ['warning', '!', 'rgb(255, 249, 243)', 'rgb(255, 237, 219)', 'rgb(201, 52, 0)'],
    ['error', '!', 'rgb(255, 247, 247)', 'rgb(255, 231, 231)', 'rgb(191, 0, 4)']
  ] as const)('draw a %s note: soft background, no border, "%s" on its tile', (type, glyph, background, tile, colour) => {
    const { container } = renderNote(<Alert type={type} showIcon title="Note" />)
    expect(noteOf(container).style).toMatchObject({ backgroundColor: background, borderColor: 'transparent' })
    const icon = iconOf(container)
    expect(icon.style.marginInlineEnd).toBe('10px')
    expect(icon.style.marginTop).toBe('')
    const mark = icon.firstElementChild as HTMLElement
    expect(mark.textContent).toBe(glyph)
    expect(mark.getAttribute('aria-hidden')).toBe('true')
    expect(mark.style).toMatchObject({
      backgroundColor: tile,
      color: colour,
      width: '18px',
      height: '18px',
      borderRadius: '4px',
      fontSize: '12px',
      fontWeight: '600'
    })
  })

  it('lower the mark 1px next to a title and a description, the gap unchanged', () => {
    const { container } = renderNote(<Alert type="warning" showIcon title="Title" description="Description" />)
    const icon = iconOf(container)
    expect(icon.style).toMatchObject({ marginInlineEnd: '10px', marginTop: '1px' })
    expect(icon.firstElementChild!.textContent).toBe('!')
    // The title may still come through antd's older prop.
    const older = renderNote(<Alert type="warning" showIcon message="Title" description="Description" />)
    expect(iconOf(older.container).style.marginTop).toBe('1px')
  })

  it('leave the mark where antd puts it next to a description alone', () => {
    const { container } = renderNote(<Alert type="info" showIcon description="Description" />)
    expect(iconOf(container).style).toMatchObject({ marginInlineEnd: '10px', marginTop: '' })
  })

  it('colour a banner with no type as the warning antd gives it, and a note with no type as info', () => {
    const banner = renderNote(<Alert banner title="Banner" />)
    expect(noteOf(banner.container).style.backgroundColor).toBe('rgb(255, 249, 243)')
    expect(iconOf(banner.container).firstElementChild!.textContent).toBe('!')
    const plain = renderNote(<Alert title="Note" />)
    expect(noteOf(plain.container).style.backgroundColor).toBe('rgb(244, 253, 255)')
  })

  it('keep their background without a mark', () => {
    const { container } = renderNote(<Alert type="error" title="No mark" />)
    expect(container.querySelector('.ant-alert-icon')).toBeNull()
    expect(noteOf(container).style.backgroundColor).toBe('rgb(255, 247, 247)')
  })

  it('leave the status colours of what they hold to the global theme', () => {
    renderNote(
      <Alert
        type="warning"
        showIcon
        title="Waiting"
        action={
          <Button size="small" danger>
            Cancel this change
          </Button>
        }
      />
    )
    // antd writes an Alert theme token as a CSS variable on the Alert (".css-var-r0.ant-alert{--ant-color-error:…}"),
    // which every element inside it inherits: a danger button would turn the note's red.
    const css = [...document.querySelectorAll('style')].map((style) => style.textContent).join('\n')
    expect(css).toMatch(/\.ant-alert\{/)
    expect(css).not.toMatch(/\.ant-alert\{[^}]*--ant-color-(info|success|warning|error)/)
  })

  it('keep their marks under a nested ConfigProvider that sets something else', () => {
    const { container } = renderNote(
      <ConfigProvider componentDisabled>
        <Alert type="success" showIcon title="Note" />
      </ConfigProvider>
    )
    expect(iconOf(container).firstElementChild!.textContent).toBe('✓')
    expect(noteOf(container).style.backgroundColor).toBe('rgb(246, 254, 248)')
  })

  it('show their mark everywhere in the console: a note without one has only a near-white background', () => {
    const src = resolve(__dirname, '..')
    const files = (readdirSync(src, { recursive: true }) as string[]).filter(
      (file) => file.endsWith('.tsx') && !file.includes('.test.')
    )
    const unmarked: string[] = []
    let seen = 0
    for (const file of files) {
      const source = readFileSync(resolve(src, file), 'utf8')
      for (const match of source.matchAll(/<Alert(?=[\s/>])/g)) {
        // The opening tag ends at the first ">" outside braces. Only what sits outside braces is kept, and quoted
        // values are dropped, so a title that says "banner" or an arrow function's ">" counts for nothing.
        let depth = 0
        let end = match.index + match[0].length
        let props = ''
        for (; end < source.length; end++) {
          const char = source[end]
          if (char === '{') depth++
          else if (char === '}') depth--
          else if (char === '>' && depth === 0) break
          else if (depth === 0) props += char
        }
        props = props.replace(/"[^"]*"/g, '""')
        seen++
        // The props themselves, bare: showIcon={something} would depend on something.
        if (!/(^|\s)(showIcon|banner)(?=\s|\/|$)/.test(props)) {
          unmarked.push(`${file}:${source.slice(0, match.index).split('\n').length}`)
        }
      }
    }
    expect(seen).toBeGreaterThan(0)
    expect(unmarked).toEqual([])
  })

  it('are set on the root ConfigProvider, beside the theme', () => {
    const app = readFileSync(resolve(__dirname, '../App.tsx'), 'utf8')
    expect(app).toMatch(/<ConfigProvider theme=\{antdTheme\} alert=\{alertConfig\}/)
  })
})
