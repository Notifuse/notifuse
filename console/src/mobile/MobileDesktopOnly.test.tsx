import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import { MobileDesktopOnly } from './MobileDesktopOnly'

const location = vi.hoisted(() => ({ pathname: '/console/workspace/ws1/templates' }))

vi.mock('@tanstack/react-router', () => ({
  Link: ({ children, to, params }: { children: ReactNode; to: string; params: { workspaceId: string } }) => (
    <a href={to.replace('$workspaceId', params.workspaceId)}>{children}</a>
  ),
  useLocation: () => location,
  useParams: () => ({ workspaceId: 'ws1' })
}))

describe('MobileDesktopOnly', () => {
  it('names the page and says it opens on a computer', () => {
    render(<MobileDesktopOnly onFullConsole={() => undefined} />)
    expect(screen.getByRole('heading', { level: 1, name: 'Templates' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { level: 2, name: 'This page is available on a computer' })).toBeInTheDocument()
  })

  it('switches to the full console', async () => {
    const onFullConsole = vi.fn()
    render(<MobileDesktopOnly onFullConsole={onFullConsole} />)
    await userEvent.click(screen.getByRole('button', { name: 'Open the full console' }))
    expect(onFullConsole).toHaveBeenCalledTimes(1)
  })

  it('links back to the workspace dashboard', () => {
    render(<MobileDesktopOnly onFullConsole={() => undefined} />)
    expect(screen.getByRole('link', { name: 'Back to the dashboard' })).toHaveAttribute('href', '/console/workspace/ws1')
  })
})
