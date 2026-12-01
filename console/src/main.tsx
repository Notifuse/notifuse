import ReactDOM from 'react-dom/client'
import App from './App'
import { router } from './router'
import { handlePreloadError, routerIsNavigating } from './lib/preloadError'
import { preloadCurrentPages } from './lib/preloadCurrentPages'
import './theme/fonts.css'
import 'antd/dist/reset.css'
import './index.css'
import './theme/antd-overrides.css'

// Read through the methods, so a browser that refuses storage throws inside the guarded calls.
const sessionFlags = {
  getItem: (key: string) => window.sessionStorage.getItem(key),
  setItem: (key: string, value: string) => window.sessionStorage.setItem(key, value)
}

window.addEventListener('vite:preloadError', () =>
  handlePreloadError({
    storage: sessionFlags,
    reload: () => window.location.reload(),
    isNavigating: () => routerIsNavigating(router),
    now: Date.now
  })
)

// The current page loads beside the translations instead of after them.
preloadCurrentPages(router, router.state.location)

ReactDOM.createRoot(document.getElementById('root')!).render(<App />)
