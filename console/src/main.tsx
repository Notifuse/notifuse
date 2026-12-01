import ReactDOM from 'react-dom/client'
import App from './App'
import { router } from './router'
import { installPreloadReload } from './lib/preloadError'
import { preloadCurrentPages } from './lib/preloadCurrentPages'
import './theme/fonts.css'
import 'antd/dist/reset.css'
import './index.css'
import './theme/antd-overrides.css'

installPreloadReload(router, window)

// The current page loads beside the translations instead of after them.
preloadCurrentPages(router, router.state.location)

ReactDOM.createRoot(document.getElementById('root')!).render(<App />)
