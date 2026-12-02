import { afterEach, describe, expect, it, vi } from 'vitest'
import { Liquid } from 'liquidjs'
import { getThemePresets } from './themePresets'

// The default theme's newsletter form and its submit script, rendered with the data a page
// receives and run in the test document.
const files = getThemePresets()[0].files as unknown as Record<string, string>
const engine = new Liquid({
  templates: Object.fromEntries(Object.entries(files).map(([name, body]) => [name.replace(/\.[a-z]+$/, ''), body]))
})
const data = {
  base_url: 'https://blog.acme.com',
  workspace: { id: 'ws1', name: 'Acme' },
  public_lists: [{ id: 'l1' }],
  categories: []
}

async function mountNewsletter(): Promise<HTMLFormElement> {
  document.body.innerHTML = await engine.parseAndRender(`{% render 'shared', widget: 'newsletter' %}`, data)
  const script = await engine.parseAndRender(files['scripts.js'], data)
  new Function(script)()
  return document.querySelector('.newsletter-form form') as HTMLFormElement
}

describe('the default theme honeypot', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    document.body.innerHTML = ''
  })

  it('renders a hidden field people never fill', async () => {
    const form = await mountNewsletter()
    const field = form.querySelector('input[name="nf_hp"]') as HTMLInputElement
    expect(field).not.toBeNull()
    expect(field.getAttribute('tabindex')).toBe('-1')
    expect(field.getAttribute('autocomplete')).toBe('off')
    expect(field.getAttribute('aria-hidden')).toBe('true')
    // Off screen, not display:none.
    expect(files['styles.css']).toMatch(/\.newsletter-hp \{[^}]*position: absolute;[^}]*left: -10000px;/)
    expect(files['styles.css']).not.toMatch(/\.newsletter-hp \{[^}]*display: none/)
  })

  it.each([
    ['empty for a person', '', ''],
    ['as a bot filled it', 'https://spam.example', 'https://spam.example']
  ])('sends the field %s', async (_name, filled, sent) => {
    const fetchSpy = vi
      .spyOn(window, 'fetch')
      .mockResolvedValue(new Response('{"success":true}', { status: 200 }))
    const form = await mountNewsletter()
    ;(form.querySelector('input[type="email"]') as HTMLInputElement).value = 'a@example.com'
    ;(form.querySelector('input[name="nf_hp"]') as HTMLInputElement).value = filled
    form.dispatchEvent(new Event('submit', { cancelable: true }))
    await vi.waitFor(() => expect(fetchSpy).toHaveBeenCalledTimes(1))

    const [url, init] = fetchSpy.mock.calls[0]
    expect(url).toBe('https://blog.acme.com/subscribe')
    expect(JSON.parse(init?.body as string)).toMatchObject({
      workspace_id: 'ws1',
      contact: { email: 'a@example.com' },
      list_ids: ['l1'],
      honeypot: sent
    })
  })
})
