import { describe, it, expect, vi, afterEach } from 'vitest'
import { Suspense, lazy } from 'react'
import { render, screen } from '@testing-library/react'
import { LazyLoadBoundary } from './LazyLoadBoundary'

describe('LazyLoadBoundary', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('keeps the page and says the part could not load when its code fails', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const Broken = lazy(() => Promise.reject(new Error('Failed to fetch dynamically imported module')))
    render(
      <div>
        <p>work in progress</p>
        <LazyLoadBoundary>
          <Suspense fallback={null}>
            <Broken />
          </Suspense>
        </LazyLoadBoundary>
      </div>
    )
    expect(await screen.findByText('This part could not load')).toBeInTheDocument()
    expect(screen.getByText('work in progress')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Reload' })).toBeInTheDocument()
  })

  it('shows the given fallback instead', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const Broken = lazy(() => Promise.reject(new Error('gone')))
    render(
      <LazyLoadBoundary fallback={<p>custom fallback</p>}>
        <Suspense fallback={null}>
          <Broken />
        </Suspense>
      </LazyLoadBoundary>
    )
    expect(await screen.findByText('custom fallback')).toBeInTheDocument()
  })

  it('shows nothing with a null fallback', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const Broken = lazy(() => Promise.reject(new Error('gone')))
    const { container } = render(
      <LazyLoadBoundary fallback={null}>
        <Suspense fallback={<p>loading</p>}>
          <Broken />
        </Suspense>
      </LazyLoadBoundary>
    )
    await screen.findByText('loading')
    await new Promise((resolve) => setTimeout(resolve, 0))
    await vi.waitFor(() => expect(screen.queryByText('loading')).toBeNull())
    expect(container).toBeEmptyDOMElement()
  })

  it('renders its children when they load', async () => {
    const Fine = lazy(() => Promise.resolve({ default: () => <p>loaded</p> }))
    render(
      <LazyLoadBoundary>
        <Suspense fallback={null}>
          <Fine />
        </Suspense>
      </LazyLoadBoundary>
    )
    expect(await screen.findByText('loaded')).toBeInTheDocument()
  })
})
