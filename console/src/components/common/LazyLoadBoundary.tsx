import { Component, type ReactNode } from 'react'
import { Button, Result } from 'antd'
import { useLingui } from '@lingui/react/macro'

/** Said where a part of the console that loads on demand could not load. */
export function LazyLoadFailed() {
  const { t } = useLingui()
  return (
    <Result
      status="warning"
      title={t`This part could not load`}
      subTitle={t`The console may have been updated since this page opened. Save your work, then reload the page.`}
      extra={
        <Button type="primary" onClick={() => window.location.reload()}>
          {t`Reload`}
        </Button>
      }
    />
  )
}

interface LazyLoadBoundaryProps {
  children: ReactNode
  /** Shown instead of the children when their code fails to load; LazyLoadFailed when left out, nothing when null. */
  fallback?: ReactNode
}

interface LazyLoadBoundaryState {
  failed: boolean
}

/**
 * Catches the failure of a part loaded on demand inside a page (a tab, a dialog, a drawer), so that
 * the page around it, and the work in it, stay on screen. Outside a navigation the console never
 * reloads by itself (lib/preloadError.ts). Like any error boundary it catches every error its
 * children throw while rendering, not only a failed load.
 */
export class LazyLoadBoundary extends Component<LazyLoadBoundaryProps, LazyLoadBoundaryState> {
  state: LazyLoadBoundaryState = { failed: false }

  static getDerivedStateFromError(): LazyLoadBoundaryState {
    return { failed: true }
  }

  render() {
    if (this.state.failed) return this.props.fallback === undefined ? <LazyLoadFailed /> : this.props.fallback
    return this.props.children
  }
}
