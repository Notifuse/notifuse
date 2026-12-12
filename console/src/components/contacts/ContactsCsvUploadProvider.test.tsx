import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent, act } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const captured = vi.hoisted(() => ({
  onSuccess: undefined as undefined | (() => void),
  onClose: undefined as undefined | (() => void),
  // How often the drawer's module was evaluated, and how often a drawer mounted.
  loads: 0,
  mounts: 0
}))

vi.mock('./ContactsCsvUploadDrawer', async () => {
  const { useState } = await import('react')
  captured.loads += 1
  return {
    ContactsCsvUploadDrawer: ({ onSuccess, onClose }: { onSuccess?: () => void; onClose?: () => void }) => {
      // Runs once per mount: a drawer that stayed mounted would keep its first number.
      const [mount] = useState(() => ++captured.mounts)
      captured.onSuccess = onSuccess
      captured.onClose = onClose
      return <div>upload drawer {mount}</div>
    }
  }
})

import { ContactsCsvUploadProvider, useContactsCsvUpload } from './ContactsCsvUploadProvider'

function Opener() {
  const { openDrawerWithSelectedList } = useContactsCsvUpload()
  return (
    <button type="button" onClick={() => openDrawerWithSelectedList('ws', [], 'news')}>
      open
    </button>
  )
}

describe('ContactsCsvUploadProvider', () => {
  // First in the file: the provider sits on every workspace page, and the drawer (CSV parsing,
  // column mapping) must not load with it.
  it('does not load the drawer before an import opens', () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ContactsCsvUploadProvider>
          <Opener />
        </ContactsCsvUploadProvider>
      </QueryClientProvider>
    )
    expect(captured.loads).toBe(0)
  })

  it('refreshes the contacts, the lists, their counts and the total after an import', async () => {
    const queryClient = new QueryClient()
    const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
    render(
      <QueryClientProvider client={queryClient}>
        <ContactsCsvUploadProvider>
          <Opener />
        </ContactsCsvUploadProvider>
      </QueryClientProvider>
    )
    fireEvent.click(screen.getByRole('button', { name: 'open' }))
    expect(await screen.findByText(/upload drawer/)).toBeInTheDocument()
    act(() => captured.onSuccess?.())
    const keys = invalidate.mock.calls.map(([filters]) => filters?.queryKey)
    expect(keys).toEqual(
      expect.arrayContaining([
        ['contacts', 'ws'],
        ['lists', 'ws'],
        ['list-stats', 'ws'],
        ['lists-with-counts', 'ws'],
        ['total-contacts', 'ws']
      ])
    )
  })

  it('refreshes the companies, the contact sheets and the segments after an import, which can link companies', async () => {
    const queryClient = new QueryClient()
    const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
    render(
      <QueryClientProvider client={queryClient}>
        <ContactsCsvUploadProvider>
          <Opener />
        </ContactsCsvUploadProvider>
      </QueryClientProvider>
    )
    fireEvent.click(screen.getByRole('button', { name: 'open' }))
    expect(await screen.findByText(/upload drawer/)).toBeInTheDocument()
    act(() => captured.onSuccess?.())
    const keys = invalidate.mock.calls.map(([filters]) => filters?.queryKey)
    expect(keys).toEqual(
      expect.arrayContaining([
        ['companies', 'ws'],
        ['contact', 'ws'],
        ['contact-by-id', 'ws'],
        ['segments', 'ws']
      ])
    )
  })

  it('loads the drawer only once an import opens, and starts each opening afresh', async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ContactsCsvUploadProvider>
          <Opener />
        </ContactsCsvUploadProvider>
      </QueryClientProvider>
    )
    const mountsBefore = captured.mounts
    expect(screen.queryByText(/upload drawer/)).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'open' }))
    expect(await screen.findByText(`upload drawer ${mountsBefore + 1}`)).toBeInTheDocument()
    const loadsAfterFirstOpening = captured.loads

    act(() => captured.onClose?.())
    expect(screen.queryByText(/upload drawer/)).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'open' }))
    expect(await screen.findByText(`upload drawer ${mountsBefore + 2}`)).toBeInTheDocument()
    // The module is evaluated at most once in the whole file, and not again at a second opening.
    expect(captured.loads).toBe(1)
    expect(captured.loads).toBe(loadsAfterFirstOpening)
  })
})
