import { test, expect } from './fixtures/auth'
import type { Locator, Page } from '@playwright/test'
import { waitForLoading } from './fixtures/test-utils'
import { openTemplateEditor } from './fixtures/template-editor'
import { mockTemplates } from './fixtures/mock-data'

const WORKSPACE = '/console/workspace/test-workspace'

// The editors' stylesheets load with their page, after the console's own (reset, Tailwind, antd
// overrides), where they used to come before them. A rule that wins only by coming later would
// change how an editor looks. Each editor's computed styles are compared with those of the build
// that loaded everything at once: the snapshots were written by that build.
//
// Only properties that do not depend on how wide the text is. The browser's own stylesheet changes
// between Chromium versions, so the snapshots hold for the Chromium this Playwright version installs
// (`npx playwright install chromium`, as CI does), on Linux: their names end in -chromium-linux.
const PROPERTIES = [
  'display',
  'position',
  'color',
  'background-color',
  'background-image',
  'font-family',
  'font-size',
  'font-weight',
  'font-style',
  'line-height',
  'text-align',
  'text-decoration-line',
  'border-top-width',
  'border-right-width',
  'border-bottom-width',
  'border-left-width',
  'border-top-style',
  'border-top-color',
  'border-top-left-radius',
  'box-shadow',
  'outline-style',
  'cursor',
  'z-index',
  'overflow-x',
  'overflow-y',
  'visibility',
  'list-style-type',
  'white-space',
  'box-sizing',
  'padding-top',
  'padding-right',
  'padding-bottom',
  'padding-left',
  'row-gap',
  'column-gap',
  'opacity'
]

/** One line per element: its path under the root, then the values of PROPERTIES. */
async function computedStyles(root: Locator): Promise<string> {
  return root.evaluate((element, properties) => {
    const lines: string[] = []
    // The automation canvas's "add a step" placeholder under the last step, and its edge: whether
    // the canvas measures it varies from one opening to the next, in either build.
    const placeholder = '[data-id^="placeholder-"]'
    const skipped = (node: Element) =>
      node.matches(placeholder) || node.querySelector(`:scope > ${placeholder}`) !== null
    const walk = (node: Element, path: string) => {
      const style = getComputedStyle(node)
      lines.push(`${path} ${properties.map((property) => style.getPropertyValue(property)).join('|')}`)
      // The email preview is an iframe: its styles are its own.
      if (node.tagName === 'IFRAME') return
      Array.from(node.children)
        .filter((child) => !skipped(child))
        .forEach((child, index) => walk(child, `${path}/${child.tagName.toLowerCase()}${index}`))
    }
    walk(element, element.tagName.toLowerCase())
    return lines.join('\n')
  }, PROPERTIES)
}

/** The styles once every finite animation is over: the drawers and the step switch slide in. */
async function settledStyles(page: Page, root: Locator): Promise<string> {
  await expect
    .poll(
      () =>
        page.evaluate(
          () =>
            document
              .getAnimations()
              .filter((animation) => animation.playState === 'running')
              // Scroll-driven ones (the sidebar's fades, the scrollbars) follow a scroll, not time.
              .filter((animation) => animation.timeline === document.timeline)
              .filter((animation) => animation.effect?.getComputedTiming().iterations !== Infinity).length
        ),
      { intervals: [100], timeout: 10_000 }
    )
    .toBe(0)
  // Then until three reads in a row agree: the canvas draws its edges once it has measured the nodes.
  const reads = [await computedStyles(root)]
  await expect
    .poll(
      async () => {
        reads.push(await computedStyles(root))
        return reads.length >= 3 && reads.slice(-3).every((read) => read === reads[reads.length - 1])
      },
      { intervals: [250], timeout: 10_000 }
    )
    .toBe(true)
  return reads[reads.length - 1]
}

async function emailBuilder(page: Page): Promise<Locator> {
  const drawer = await openTemplateEditor(page, mockTemplates[0])
  await expect(drawer.locator('.ant-tree').first()).toBeVisible()
  return drawer
}

async function blogEditor(page: Page): Promise<Locator> {
  await page.goto(`${WORKSPACE}/blog`)
  await waitForLoading(page)
  await page.getByRole('button', { name: 'New post' }).click()
  const drawer = page.getByRole('dialog', { name: 'New post', exact: true })
  await drawer.getByRole('radiogroup', { name: 'Steps' }).getByText('Write', { exact: true }).click()
  await expect(drawer.locator('.ProseMirror')).toBeVisible()
  return drawer
}

async function automationEditor(page: Page): Promise<Locator> {
  await page.goto(`${WORKSPACE}/automations`)
  await waitForLoading(page)
  await page.locator('.ant-table-tbody tr').filter({ hasText: 'Tag trial users' }).click()
  const editor = page.locator('[data-automation-editor]')
  await expect(editor.locator('[data-automation-node]').first()).toBeVisible()
  // The canvas hides each node until it has measured it, then draws the edges between them.
  await expect
    .poll(() =>
      editor.evaluate((element) =>
        Array.from(element.querySelectorAll('.react-flow__node:not([data-id^="placeholder-"])')).every(
          (node) => getComputedStyle(node).visibility === 'visible'
        )
      )
    )
    .toBe(true)
  await expect(editor.locator('.react-flow__edge').first()).toBeAttached()
  return editor
}

const EDITORS = [
  ['email-builder', emailBuilder],
  ['blog-editor', blogEditor],
  ['automation-editor', automationEditor]
] as const

test.describe('Editors', () => {
  for (const [name, open] of EDITORS) {
    test(`the ${name} looks as it did when it loaded with the console`, async ({ authenticatedPageWithData: page }) => {
      await page.setViewportSize({ width: 1440, height: 900 })
      // The editor's page loads on demand, then the styles settle: more than the default 30 s allows
      // on a busy dev server.
      test.setTimeout(60_000)
      const root = await open(page)
      expect(await settledStyles(page, root)).toMatchSnapshot(`${name}.txt`)
    })
  }
})
