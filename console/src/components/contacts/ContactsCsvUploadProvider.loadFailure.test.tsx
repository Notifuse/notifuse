import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ContactsCsvUploadProvider, useContactsCsvUpload } from './ContactsCsvUploadProvider'

// A deploy replaced the build since the page opened: the import drawer's code is gone.
vi.mock('./ContactsCsvUploadDrawer', () => {
  throw new Error('Failed to fetch dynamically imported module')
})

function Opener() {
  const { openDrawerWithSelectedList } = useContactsCsvUpload()
  return (
    <div>
      <p>work in progress</p>
      <button type="button" onClick={() => openDrawerWithSelectedList('ws', [], 'news')}>
        open
      </button>
    </div>
  )
}

describe('ContactsCsvUploadProvider when the import drawer cannot load', () => {
  it('says so in a dialog and keeps the page', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ContactsCsvUploadProvider>
          <Opener />
        </ContactsCsvUploadProvider>
      </QueryClientProvider>
    )

    fireEvent.click(screen.getByRole('button', { name: 'open' }))

    expect(await screen.findByText('This part could not load')).toBeInTheDocument()
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(screen.getByText('work in progress')).toBeInTheDocument()
  })
})
