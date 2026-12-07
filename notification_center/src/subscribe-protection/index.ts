// Notifuse sign-up protection.
//
// Served at /notification-center/subscribe-protection.js and added to blog pages when the
// workspace protects its public sign-ups with Cloudflare Turnstile. It adds a Turnstile token
// to the JSON POSTs a page sends to /subscribe, and exposes
// window.NotifuseSubscribeProtection.getToken() for forms that post another way. When
// Cloudflare asks the visitor to interact, its widget shows under the form being sent.
//
// Configuration is read from the script tag:
//   data-workspace-id  the workspace whose sign-ups are protected
//   data-site-key      the Turnstile site key
//   data-endpoint      the origins whose /subscribe is protected, separated by spaces
//                      (the page's own origin when none can be read)
//
// A token that cannot be had (Cloudflare unreachable, challenge failed, delay passed) leaves
// the request without one: the server then refuses it with a message, and the page never hangs.

export const TURNSTILE_SCRIPT_URL = 'https://challenges.cloudflare.com/turnstile/v0/api.js'
/** How long a token may take when Cloudflare shows nothing. */
export const TOKEN_TIMEOUT_MS = 10_000
/** How long a token may take once Cloudflare asks the visitor to interact. */
export const INTERACTIVE_TIMEOUT_MS = 120_000

const ONLOAD_CALLBACK = '__notifuseTurnstileOnload'

export interface TurnstileRenderOptions {
  sitekey: string
  execution: 'execute'
  appearance: 'interaction-only'
  callback: (token: string) => void
  'error-callback': () => boolean
  'timeout-callback': () => void
  'expired-callback': () => void
  'before-interactive-callback': () => void
  'after-interactive-callback': () => void
}

export interface TurnstileApi {
  render(container: HTMLElement, options: TurnstileRenderOptions): string | undefined
  execute(widgetId: string): void
  reset(widgetId: string): void
  remove?(widgetId: string): void
}

export interface ProtectionApi {
  /** Resolves to a Turnstile token, or to an empty string when none can be had. */
  getToken(): Promise<string>
}

export interface ProtectionConfig {
  workspaceId: string
  siteKey: string
  origins: string[]
}

export interface ProtectionWindow {
  fetch: typeof fetch
  location: { origin: string; href: string }
  turnstile?: TurnstileApi
  NotifuseSubscribeProtection?: ProtectionApi
  [key: string]: unknown
}

export interface Environment {
  window: ProtectionWindow
  document: Document
  /** Adds a script tag for src; onError runs when it cannot be loaded. */
  loadScript: (src: string, onError: () => void) => void
  setTimeout: (fn: () => void, ms: number) => unknown
  clearTimeout: (id: unknown) => void
}

/** The origins of a data-endpoint value; unreadable ones are skipped. */
export function parseOrigins(value: string, pageOrigin: string): string[] {
  const origins: string[] = []
  for (const part of value.split(/\s+/)) {
    if (!part) continue
    try {
      const origin = new URL(part).origin
      if (origin !== 'null' && !origins.includes(origin)) origins.push(origin)
    } catch {
      // An unreadable origin is ignored.
    }
  }
  return origins.length > 0 ? origins : [pageOrigin]
}

/** The configuration on the script tag, or null when it names no workspace or site key. */
export function readConfig(script: Element | null, pageOrigin: string): ProtectionConfig | null {
  if (!script) return null
  const workspaceId = (script.getAttribute('data-workspace-id') ?? '').trim()
  const siteKey = (script.getAttribute('data-site-key') ?? '').trim()
  if (!workspaceId || !siteKey) return null
  return {
    workspaceId,
    siteKey,
    origins: parseOrigins(script.getAttribute('data-endpoint') ?? '', pageOrigin)
  }
}

/** Whether a path is /subscribe, with repeated slashes collapsed and a final one dropped. */
export function isSubscribePath(pathname: string): boolean {
  return pathname.replace(/\/+/g, '/').replace(/\/$/, '') === '/subscribe'
}

function isFilled(value: unknown): boolean {
  if (typeof value === 'string') return value !== ''
  return value !== undefined && value !== null
}

/**
 * The parsed body of a call that must carry a token: a JSON POST to /subscribe on a protected
 * origin, for this workspace, with no token and no email_hmac of its own. Null for any other
 * call, a Request object included.
 */
function protectedBody(
  input: RequestInfo | URL,
  init: RequestInit | undefined,
  config: ProtectionConfig,
  pageHref: string
): Record<string, unknown> | null {
  if (typeof input !== 'string' && !(input instanceof URL)) return null
  let url: URL
  try {
    url = new URL(input, pageHref)
  } catch {
    return null
  }
  if (!config.origins.includes(url.origin) || !isSubscribePath(url.pathname)) return null
  if ((init?.method ?? 'GET').toUpperCase() !== 'POST') return null
  if (typeof init?.body !== 'string') return null

  let parsed: unknown
  try {
    parsed = JSON.parse(init.body)
  } catch {
    return null
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null
  const body = parsed as Record<string, unknown>
  if (body.workspace_id !== config.workspaceId) return null
  if (isFilled(body.bot_protection_token)) return null
  const contact = body.contact
  if (contact && typeof contact === 'object' && isFilled((contact as Record<string, unknown>).email_hmac)) {
    return null
  }
  return body
}

interface Attempt {
  id: number
  resolve: (token: string) => void
  timer: unknown
}

/** How a widget placed under a form lines up: like the form's text. */
function alignment(form: Element): string {
  const align = form.ownerDocument.defaultView?.getComputedStyle(form).textAlign ?? ''
  if (align === 'center') return 'center'
  if (align === 'right' || align === 'end') return 'flex-end'
  return 'flex-start'
}

/**
 * Gets one Turnstile token at a time from a single invisible widget. targetForm names the
 * form being sent: the widget, when Cloudflare asks the visitor to interact, shows under it,
 * and in the bottom right corner of the page when there is none.
 */
function createTokenProvider(config: ProtectionConfig, env: Environment, targetForm: () => Element | null) {
  let loading: Promise<TurnstileApi | null> | null = null
  let api: TurnstileApi | null = null
  let widgetId: string | null = null
  let container: HTMLElement | null = null
  let widgetForm: Element | null = null
  let attempts = 0
  let current: Attempt | null = null
  // The attempt the widget is executing for; a callback for any other is ignored.
  let executing: number | null = null
  let queue: Promise<unknown> = Promise.resolve()

  function load(): Promise<TurnstileApi | null> {
    if (loading) return loading
    loading = new Promise((resolve) => {
      if (env.window.turnstile) {
        resolve(env.window.turnstile)
        return
      }
      env.window[ONLOAD_CALLBACK] = () => resolve(env.window.turnstile ?? null)
      env.loadScript(`${TURNSTILE_SCRIPT_URL}?render=explicit&onload=${ONLOAD_CALLBACK}`, () => {
        // The next attempt tries again.
        loading = null
        resolve(null)
      })
    })
    return loading
  }

  function show(visible: boolean): void {
    if (container) container.style.display = visible ? (widgetForm ? 'flex' : 'block') : 'none'
  }

  function reset(): void {
    if (api && widgetId !== null) {
      try {
        api.reset(widgetId)
      } catch {
        // Nothing left to reset.
      }
    }
  }

  function close(id: number, token: string): void {
    if (!current || current.id !== id) return
    const { resolve, timer } = current
    env.clearTimeout(timer)
    current = null
    executing = null
    show(false)
    reset()
    resolve(token)
  }

  // closeExecuting ends the attempt the widget is executing for, if any.
  function closeExecuting(token: string): void {
    if (current && executing === current.id) {
      close(current.id, token)
    } else {
      reset()
    }
  }

  function ensureWidget(turnstile: TurnstileApi, form: Element | null): string | null {
    if (widgetId !== null && widgetForm === form) return widgetId
    if (widgetId !== null) {
      // Another form is sent: the widget moves under it. An iframe cannot be moved without
      // reloading, so the old widget is removed and a new one rendered.
      try {
        turnstile.remove?.(widgetId)
      } catch {
        // Nothing left to remove.
      }
      container?.remove()
      widgetId = null
    }
    container = env.document.createElement('div')
    container.setAttribute('data-notifuse-subscribe-protection', '')
    widgetForm = form
    if (form) {
      container.style.cssText = `display:none;justify-content:${alignment(form)};margin-top:12px`
      form.insertAdjacentElement('afterend', container)
    } else {
      container.style.cssText = 'position:fixed;right:16px;bottom:16px;z-index:2147483647;display:none'
      env.document.body.appendChild(container)
    }
    widgetId =
      turnstile.render(container, {
        sitekey: config.siteKey,
        execution: 'execute',
        appearance: 'interaction-only',
        callback: (token) => closeExecuting(token),
        'error-callback': () => {
          closeExecuting('')
          return true
        },
        'timeout-callback': () => closeExecuting(''),
        'expired-callback': () => closeExecuting(''),
        'before-interactive-callback': () => {
          show(true)
          if (current && executing === current.id) {
            const id = current.id
            env.clearTimeout(current.timer)
            current.timer = env.setTimeout(() => close(id, ''), INTERACTIVE_TIMEOUT_MS)
          }
        },
        'after-interactive-callback': () => show(false)
      }) ?? null
    return widgetId
  }

  function run(): Promise<string> {
    return new Promise((resolve) => {
      const id = ++attempts
      current = { id, resolve, timer: env.setTimeout(() => close(id, ''), TOKEN_TIMEOUT_MS) }
      void load().then((turnstile) => {
        if (!current || current.id !== id) return
        if (!turnstile) {
          close(id, '')
          return
        }
        try {
          api = turnstile
          const widget = ensureWidget(turnstile, targetForm())
          if (widget === null) {
            close(id, '')
            return
          }
          executing = id
          turnstile.execute(widget)
        } catch {
          close(id, '')
        }
      })
    })
  }

  return {
    preload(): void {
      void load()
    },
    // Serialised: executing a widget that is already running gives no second token.
    getToken(): Promise<string> {
      const next = queue.then(run, run)
      queue = next
      return next
    }
  }
}

/**
 * Installs the protection: wraps fetch, loads Cloudflare at the first focus in a form, and
 * exposes getToken(). Without a configuration only an empty getToken() is exposed.
 */
export function install(env: Environment, config: ProtectionConfig | null): void {
  if (env.window.NotifuseSubscribeProtection) return
  if (!config) {
    env.window.NotifuseSubscribeProtection = { getToken: () => Promise.resolve('') }
    return
  }

  // The form being sent: the one holding the focus, or else the last one the visitor used (a
  // click on a button does not focus it in every browser, and a page may blur its form).
  let lastForm: Element | null = null
  const targetForm = (): Element | null => {
    const active = env.document.activeElement?.closest('form') ?? null
    if (active) return active
    return lastForm?.isConnected ? lastForm : null
  }
  const provider = createTokenProvider(config, env, targetForm)
  const originalFetch = env.window.fetch
  // Called with the window as its receiver, which the browser's fetch requires.
  const send = (input: RequestInfo | URL, init?: RequestInit) => originalFetch.call(env.window, input, init)
  env.window.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
    const body = protectedBody(input, init, config, env.window.location.href)
    if (!body) return send(input, init)
    return provider.getToken().then((token) =>
      send(input, token ? { ...init, body: JSON.stringify({ ...body, bot_protection_token: token }) } : init)
    )
  }) as typeof fetch

  let preloaded = false
  env.document.addEventListener('focusin', (event: Event) => {
    const form = event.target instanceof Element ? event.target.closest('form') : null
    if (!form) return
    lastForm = form
    if (!preloaded) {
      preloaded = true
      provider.preload()
    }
  })

  env.window.NotifuseSubscribeProtection = { getToken: provider.getToken }
}

function browserEnvironment(): Environment {
  return {
    window: window as unknown as ProtectionWindow,
    document,
    loadScript: (src, onError) => {
      const tag = document.createElement('script')
      tag.src = src
      tag.async = true
      tag.onerror = () => {
        tag.remove()
        onError()
      }
      document.head.appendChild(tag)
    },
    setTimeout: (fn, ms) => window.setTimeout(fn, ms),
    clearTimeout: (id) => window.clearTimeout(id as number)
  }
}

if (typeof document !== 'undefined' && document.currentScript) {
  install(browserEnvironment(), readConfig(document.currentScript, window.location.origin))
}
