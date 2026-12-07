import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  INTERACTIVE_TIMEOUT_MS,
  TOKEN_TIMEOUT_MS,
  TURNSTILE_SCRIPT_URL,
  install,
  isSubscribePath,
  parseOrigins,
  readConfig,
  type Environment,
  type ProtectionConfig,
  type ProtectionWindow,
  type TurnstileApi,
  type TurnstileRenderOptions
} from './index'

const PAGE = 'https://blog.example.com/tech/hello'
const config: ProtectionConfig = {
  workspaceId: 'ws1',
  siteKey: '0x4AAA',
  origins: ['https://blog.example.com', 'https://api.example.com']
}

// A Turnstile stand-in: the test decides when and how each execution ends.
class FakeTurnstile implements TurnstileApi {
  options: TurnstileRenderOptions | null = null
  container: HTMLElement | null = null
  executions = 0
  resets = 0
  renders = 0
  removed: string[] = []

  render(container: HTMLElement, options: TurnstileRenderOptions): string {
    this.container = container
    this.options = options
    return `widget-${++this.renders}`
  }
  remove(widgetId: string): void {
    this.removed.push(widgetId)
  }
  execute(): void {
    this.executions++
  }
  reset(): void {
    this.resets++
  }
}

interface Harness {
  win: ProtectionWindow
  fetchCalls: Array<{ input: unknown; init?: RequestInit }>
  loads: Array<{ src: string; onError: () => void }>
  turnstile: FakeTurnstile
  env: Environment
}

function harness(): Harness {
  const fetchCalls: Harness['fetchCalls'] = []
  const loads: Harness['loads'] = []
  const win: ProtectionWindow = {
    fetch: ((input: unknown, init?: RequestInit) => {
      fetchCalls.push({ input, init })
      return Promise.resolve(new Response('{}'))
    }) as typeof fetch,
    location: { origin: 'https://blog.example.com', href: PAGE }
  }
  const env: Environment = {
    window: win,
    document,
    loadScript: (src, onError) => loads.push({ src, onError }),
    setTimeout: (fn, ms) => setTimeout(fn, ms),
    clearTimeout: (id) => clearTimeout(id as ReturnType<typeof setTimeout>)
  }
  return { win, fetchCalls, loads, turnstile: new FakeTurnstile(), env }
}

// cloudflareLoads makes Cloudflare's script finish loading, as its onload callback does.
function cloudflareLoads(h: Harness): void {
  expect(h.loads).toHaveLength(1)
  const onload = new URL(h.loads[0].src).searchParams.get('onload')
  expect(onload).toBeTruthy()
  h.win.turnstile = h.turnstile
  ;(h.win[onload as string] as () => void)()
}

const flush = () => new Promise<void>((resolve) => setTimeout(resolve, 0))

function body(workspaceId = 'ws1', extra: Record<string, unknown> = {}): string {
  return JSON.stringify({ workspace_id: workspaceId, contact: { email: 'a@example.com' }, list_ids: ['l1'], ...extra })
}

function sentBody(h: Harness, index = 0): Record<string, unknown> {
  return JSON.parse(h.fetchCalls[index].init?.body as string)
}

afterEach(() => {
  vi.useRealTimers()
  document.body.innerHTML = ''
})

describe('readConfig', () => {
  function tag(attributes: Record<string, string>): HTMLScriptElement {
    const script = document.createElement('script')
    for (const [name, value] of Object.entries(attributes)) script.setAttribute(name, value)
    return script
  }

  it('reads the workspace, the site key and the origins', () => {
    const script = tag({
      'data-workspace-id': 'ws1',
      'data-site-key': '0x4AAA',
      'data-endpoint': 'https://api.example.com https://blog.example.com/'
    })
    expect(readConfig(script, 'https://page.example.com')).toEqual({
      workspaceId: 'ws1',
      siteKey: '0x4AAA',
      origins: ['https://api.example.com', 'https://blog.example.com']
    })
  })

  it('does nothing without a workspace or a site key', () => {
    expect(readConfig(null, 'https://page.example.com')).toBeNull()
    expect(readConfig(tag({ 'data-site-key': '0x4AAA' }), 'https://page.example.com')).toBeNull()
    expect(readConfig(tag({ 'data-workspace-id': 'ws1', 'data-site-key': ' ' }), 'https://page.example.com')).toBeNull()
  })

  it('falls back to the page origin for an empty or unreadable endpoint', () => {
    expect(parseOrigins('', 'https://page.example.com')).toEqual(['https://page.example.com'])
    expect(parseOrigins('not a url', 'https://page.example.com')).toEqual(['https://page.example.com'])
    expect(parseOrigins('nope https://api.example.com', 'https://page.example.com')).toEqual(['https://api.example.com'])
  })
})

describe('isSubscribePath', () => {
  it.each(['/subscribe', '//subscribe', '/subscribe/', '/subscribe//'])('recognises %s', (path) => {
    expect(isSubscribePath(path)).toBe(true)
  })
  it.each(['/', '/subscribe/x', '/api/lists.subscribe', '/subscriber'])('ignores %s', (path) => {
    expect(isSubscribePath(path)).toBe(false)
  })
})

describe('the fetch wrapper', () => {
  let h: Harness

  beforeEach(() => {
    h = harness()
    install(h.env, config)
  })

  async function submitWithToken(input: RequestInfo | URL, init: RequestInit, token = 'tok-1'): Promise<void> {
    const pending = h.win.fetch(input, init)
    await flush()
    if (!h.win.turnstile) cloudflareLoads(h)
    await flush()
    h.turnstile.options?.callback(token)
    await pending
  }

  it('adds a token to a JSON POST to /subscribe, then resets the widget', async () => {
    await submitWithToken('/subscribe', { method: 'POST', body: body() })
    expect(h.fetchCalls).toHaveLength(1)
    expect(sentBody(h)).toMatchObject({ workspace_id: 'ws1', bot_protection_token: 'tok-1' })
    expect(h.turnstile.options).toMatchObject({ sitekey: '0x4AAA', execution: 'execute', appearance: 'interaction-only' })
    expect(h.turnstile.resets).toBe(1)
  })

  it.each<[string, RequestInfo | URL]>([
    ['a relative URL', '/subscribe'],
    ['a doubled slash', '//blog.example.com//subscribe'],
    ['a trailing slash', 'https://blog.example.com/subscribe/'],
    ['the other origin', 'https://api.example.com/subscribe'],
    ['a URL object', new URL('https://api.example.com/subscribe')]
  ])('recognises %s', async (_name, input) => {
    await submitWithToken(input, { method: 'post', body: body() })
    expect(sentBody(h).bot_protection_token).toBe('tok-1')
  })

  it.each([
    ['an empty token', { bot_protection_token: '' }],
    ['an empty email_hmac', { contact: { email: 'a@example.com', email_hmac: '' } }]
  ])('treats %s as absent', async (_name, extra) => {
    await submitWithToken('/subscribe', { method: 'POST', body: body('ws1', extra) })
    expect(sentBody(h).bot_protection_token).toBe('tok-1')
  })

  it.each<[string, RequestInfo | URL, RequestInit | undefined]>([
    ['another origin', 'https://elsewhere.example.com/subscribe', { method: 'POST', body: body() }],
    ['another path', '/unsubscribe', { method: 'POST', body: body() }],
    ['a GET', '/subscribe', undefined],
    ['a body that is not JSON', '/subscribe', { method: 'POST', body: 'email=a@example.com' }],
    ['a FormData body', '/subscribe', { method: 'POST', body: new FormData() }],
    ['a Request', new Request('https://blog.example.com/subscribe', { method: 'POST', body: body() }), undefined],
    ['a token already set', '/subscribe', { method: 'POST', body: body('ws1', { bot_protection_token: 'mine' }) }],
    ['a signed request', '/subscribe', { method: 'POST', body: body('ws1', { contact: { email: 'a@example.com', email_hmac: 'h' } }) }],
    ['another workspace', '/subscribe', { method: 'POST', body: body('ws2') }]
  ])('passes %s through unchanged', async (_name, input, init) => {
    await h.win.fetch(input, init)
    expect(h.fetchCalls).toHaveLength(1)
    expect(h.fetchCalls[0].input).toBe(input)
    expect(h.fetchCalls[0].init).toBe(init)
    expect(h.loads).toHaveLength(0)
  })

  it('gets one token per submission', async () => {
    await submitWithToken('/subscribe', { method: 'POST', body: body() }, 'tok-1')
    await submitWithToken('/subscribe', { method: 'POST', body: body() }, 'tok-2')
    expect(sentBody(h, 0).bot_protection_token).toBe('tok-1')
    expect(sentBody(h, 1).bot_protection_token).toBe('tok-2')
    expect(h.turnstile.executions).toBe(2)
    expect(h.turnstile.resets).toBe(2)
  })

  it('serialises two submissions sent at once', async () => {
    const first = h.win.fetch('/subscribe', { method: 'POST', body: body() })
    const second = h.win.fetch('/subscribe', { method: 'POST', body: body() })
    await flush()
    cloudflareLoads(h)
    await flush()
    expect(h.turnstile.executions).toBe(1)
    h.turnstile.options?.callback('tok-1')
    await first
    await flush()
    expect(h.turnstile.executions).toBe(2)
    h.turnstile.options?.callback('tok-2')
    await second
    expect(h.fetchCalls.map((_, i) => sentBody(h, i).bot_protection_token)).toEqual(['tok-1', 'tok-2'])
  })

  it('does not load Cloudflare before a form is focused or a sign-up is sent', async () => {
    document.body.innerHTML = '<p><input id="outside"></p><form><input id="inside"></form>'
    document.getElementById('outside')?.dispatchEvent(new FocusEvent('focusin', { bubbles: true }))
    expect(h.loads).toHaveLength(0)
    document.getElementById('inside')?.dispatchEvent(new FocusEvent('focusin', { bubbles: true }))
    expect(h.loads).toHaveLength(1)
    expect(h.loads[0].src.startsWith(`${TURNSTILE_SCRIPT_URL}?render=explicit&onload=`)).toBe(true)
    document.getElementById('inside')?.dispatchEvent(new FocusEvent('focusin', { bubbles: true }))
    expect(h.loads).toHaveLength(1)
  })
})

describe('getToken', () => {
  let h: Harness

  beforeEach(() => {
    h = harness()
    install(h.env, config)
  })

  // started asks for a token and lets Cloudflare load; the token is wrapped so that awaiting
  // this does not wait for it.
  async function started(): Promise<{ token: Promise<string> }> {
    const token = h.win.NotifuseSubscribeProtection!.getToken()
    await flush()
    cloudflareLoads(h)
    await flush()
    return { token }
  }

  it('is exposed for forms that do not post with fetch', async () => {
    const { token } = await started()
    h.turnstile.options?.callback('tok-1')
    await expect(token).resolves.toBe('tok-1')
  })

  it.each(['error-callback', 'timeout-callback', 'expired-callback'] as const)(
    'resolves without a token and resets on %s',
    async (name) => {
      const { token } = await started()
      h.turnstile.options?.[name]()
      await expect(token).resolves.toBe('')
      expect(h.turnstile.resets).toBe(1)
    }
  )

  it('resolves without a token when Cloudflare cannot be loaded, and tries again next time', async () => {
    const token = h.win.NotifuseSubscribeProtection!.getToken()
    await flush()
    h.loads[0].onError()
    await expect(token).resolves.toBe('')
    const second = h.win.NotifuseSubscribeProtection!.getToken()
    await flush()
    expect(h.loads).toHaveLength(2)
    h.win.turnstile = h.turnstile
    const onload = new URL(h.loads[1].src).searchParams.get('onload') as string
    ;(h.win[onload] as () => void)()
    await flush()
    h.turnstile.options?.callback('tok-2')
    await expect(second).resolves.toBe('tok-2')
  })

  it('gives up after the delay when Cloudflare never answers, and renders no widget for the closed attempt', async () => {
    vi.useFakeTimers()
    const token = h.win.NotifuseSubscribeProtection!.getToken()
    await vi.advanceTimersByTimeAsync(TOKEN_TIMEOUT_MS - 1)
    let settled = false
    void token.then(() => (settled = true))
    await vi.advanceTimersByTimeAsync(0)
    expect(settled).toBe(false)
    await vi.advanceTimersByTimeAsync(1)
    await expect(token).resolves.toBe('')

    // Cloudflare loads after all: no widget was rendered for the closed attempt, and the next
    // attempt gets its own token.
    cloudflareLoads(h)
    await vi.advanceTimersByTimeAsync(0)
    expect(h.turnstile.options ?? null).toBeNull()
    const next = h.win.NotifuseSubscribeProtection!.getToken()
    await vi.advanceTimersByTimeAsync(0)
    h.turnstile.options?.callback('tok-2')
    await expect(next).resolves.toBe('tok-2')
  })

  it('shows the widget for an interaction, waits longer, then hides it', async () => {
    vi.useFakeTimers()
    const token = h.win.NotifuseSubscribeProtection!.getToken()
    await vi.advanceTimersByTimeAsync(0)
    cloudflareLoads(h)
    await vi.advanceTimersByTimeAsync(0)
    const container = h.turnstile.container as HTMLElement
    expect(container.isConnected).toBe(true)
    expect(container.style.display).toBe('none')

    h.turnstile.options?.['before-interactive-callback']()
    expect(container.style.display).toBe('block')
    let settled = false
    void token.then(() => (settled = true))
    await vi.advanceTimersByTimeAsync(TOKEN_TIMEOUT_MS + 1)
    expect(settled).toBe(false)

    h.turnstile.options?.['after-interactive-callback']()
    expect(container.style.display).toBe('none')
    h.turnstile.options?.callback('tok-1')
    await expect(token).resolves.toBe('tok-1')
  })

  it('shows the widget in the bottom right corner when no form is being sent', async () => {
    const token = h.win.NotifuseSubscribeProtection!.getToken()
    await flush()
    cloudflareLoads(h)
    await flush()
    const container = h.turnstile.container as HTMLElement
    expect(container.parentElement).toBe(document.body)
    expect(container.style.position).toBe('fixed')
    h.turnstile.options?.callback('tok-1')
    await expect(token).resolves.toBe('tok-1')
  })

  it('gives up on an interaction after the longer delay', async () => {
    vi.useFakeTimers()
    const token = h.win.NotifuseSubscribeProtection!.getToken()
    await vi.advanceTimersByTimeAsync(0)
    cloudflareLoads(h)
    await vi.advanceTimersByTimeAsync(0)
    h.turnstile.options?.['before-interactive-callback']()
    await vi.advanceTimersByTimeAsync(INTERACTIVE_TIMEOUT_MS)
    await expect(token).resolves.toBe('')
    expect((h.turnstile.container as HTMLElement).style.display).toBe('none')

    // The token of the closed attempt arrives late: it is given to nobody.
    h.turnstile.options?.callback('late')
    const next = h.win.NotifuseSubscribeProtection!.getToken()
    await vi.advanceTimersByTimeAsync(0)
    h.turnstile.options?.callback('tok-2')
    await expect(next).resolves.toBe('tok-2')
  })
})

describe('where the widget shows', () => {
  let h: Harness

  beforeEach(() => {
    h = harness()
    install(h.env, config)
  })

  afterEach(() => {
    document.body.innerHTML = ''
  })

  function form(id: string, align = ''): { form: HTMLFormElement; input: HTMLInputElement; after: HTMLElement } {
    const section = document.createElement('section')
    section.style.textAlign = align
    const f = document.createElement('form')
    f.id = id
    const input = document.createElement('input')
    input.type = 'email'
    f.appendChild(input)
    const after = document.createElement('p')
    after.textContent = 'No spam'
    section.append(f, after)
    document.body.appendChild(section)
    return { form: f, input, after }
  }

  // Sends a sign-up and lets the wrapper ask for a token; the request itself is returned in an
  // object, since an async function would wait for a promise it returns.
  async function send(): Promise<{ sent: Promise<Response> }> {
    const sent = h.win.fetch('https://blog.example.com/subscribe', { method: 'POST', body: body() })
    await flush()
    return { sent }
  }

  it('shows it right under the form being sent, lined up like its text', async () => {
    const page = form('newsletter', 'center')
    page.input.focus()
    const { sent: sent } = await send()
    cloudflareLoads(h)
    await flush()

    const container = h.turnstile.container as HTMLElement
    expect(page.form.nextElementSibling).toBe(container)
    expect(container.nextElementSibling).toBe(page.after)
    expect(container.style.position).toBe('')
    expect(container.style.justifyContent).toBe('center')
    expect(container.style.display).toBe('none')

    h.turnstile.options?.['before-interactive-callback']()
    expect(container.style.display).toBe('flex')
    h.turnstile.options?.['after-interactive-callback']()
    expect(container.style.display).toBe('none')
    h.turnstile.options?.callback('tok-1')
    await sent
    expect(sentBody(h).bot_protection_token).toBe('tok-1')
  })

  it('keeps the last form the visitor used when the focus has left it', async () => {
    const page = form('newsletter')
    page.input.focus()
    page.input.blur()
    expect(document.activeElement).toBe(document.body)
    const { sent: sent } = await send()
    cloudflareLoads(h)
    await flush()

    const container = h.turnstile.container as HTMLElement
    expect(page.form.nextElementSibling).toBe(container)
    expect(container.style.justifyContent).toBe('flex-start')
    h.turnstile.options?.callback('tok-1')
    await sent
  })

  it('moves under another form when that one is sent, removing the first widget', async () => {
    const top = form('top')
    const footer = form('footer', 'right')
    top.input.focus()
    const { sent: first } = await send()
    cloudflareLoads(h)
    await flush()
    const firstContainer = h.turnstile.container as HTMLElement
    h.turnstile.options?.callback('tok-1')
    await first

    footer.input.focus()
    const { sent: second } = await send()
    const secondContainer = h.turnstile.container as HTMLElement
    expect(h.turnstile.removed).toEqual(['widget-1'])
    expect(firstContainer.isConnected).toBe(false)
    expect(footer.form.nextElementSibling).toBe(secondContainer)
    expect(secondContainer.style.justifyContent).toBe('flex-end')
    h.turnstile.options?.callback('tok-2')
    await second
    expect(sentBody(h, 1).bot_protection_token).toBe('tok-2')
  })

  it('reuses the widget for the same form', async () => {
    const page = form('newsletter')
    page.input.focus()
    const { sent: first } = await send()
    cloudflareLoads(h)
    await flush()
    h.turnstile.options?.callback('tok-1')
    await first

    const { sent: second } = await send()
    expect(h.turnstile.renders).toBe(1)
    expect(h.turnstile.removed).toEqual([])
    h.turnstile.options?.callback('tok-2')
    await second
  })
})

describe('install', () => {
  it('does nothing twice on a page that includes the script twice', () => {
    const h = harness()
    install(h.env, config)
    const wrapped = h.win.fetch
    const api = h.win.NotifuseSubscribeProtection
    install(h.env, config)
    expect(h.win.fetch).toBe(wrapped)
    expect(h.win.NotifuseSubscribeProtection).toBe(api)
  })

  it('exposes a getToken that resolves empty when the tag has no settings', async () => {
    const h = harness()
    const original = h.win.fetch
    install(h.env, null)
    expect(h.win.fetch).toBe(original)
    await expect(h.win.NotifuseSubscribeProtection!.getToken()).resolves.toBe('')
  })
})
