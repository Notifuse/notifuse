import { Spin } from 'antd'

/**
 * What a page shows while its code loads, the first time it is visited. Inside the page area, so the
 * sidebar stays usable: a full-screen spinner would cover it.
 */
export function PagePending() {
  return (
    <div className="flex justify-center py-16" data-page-pending>
      <Spin />
    </div>
  )
}
