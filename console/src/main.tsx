import ReactDOM from 'react-dom/client'
import App from './App'
import { router } from './router'
import { clearPreloadFlag, handlePreloadError } from './lib/preloadError'
import { preloadCurrentPages } from './lib/preloadCurrentPages'
import './theme/fonts.css'
import 'antd/dist/reset.css'
import './index.css'
import './theme/antd-overrides.css'

// Read through the methods, so a browser that refuses storage throws inside the guarded calls.
const sessionFlags = {
  getItem: (key: string) => window.sessionStorage.getItem(key),
  setItem: (key: string, value: string) => window.sessionStorage.setItem(key, value),
  removeItem: (key: string) => window.sessionStorage.removeItem(key)
}

window.addEventListener('vite:preloadError', (event) =>
  handlePreloadError(event, { storage: sessionFlags, reload: () => window.location.reload() })
)

// The current page loads beside the translations; once it has, a later failed chunk may reload again.
preloadCurrentPages(router).then(
  () => clearPreloadFlag(sessionFlags),
  (error: unknown) => console.error('Failed to preload the current page:', error)
)

ReactDOM.createRoot(document.getElementById('root')!).render(<App />)
