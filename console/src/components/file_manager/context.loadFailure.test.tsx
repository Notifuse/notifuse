import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { App, ConfigProvider } from 'antd'
import { FileManagerProvider, useFileManager } from './context'

// A deploy replaced the build since the page opened: the file manager's code is gone.
vi.mock('./fileManager', () => {
  throw new Error('Failed to fetch dynamically imported module')
})

function Consumer() {
  const { SelectFileButton } = useFileManager()
  return (
    <div>
      <p>work in progress</p>
      <SelectFileButton buttonText="Browse" onSelect={vi.fn()} />
    </div>
  )
}

describe('FileManagerProvider when the file manager cannot load', () => {
  it('says so in the picker and keeps the page', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    render(
      <ConfigProvider>
        <App>
          <FileManagerProvider workspaceId="ws" settings={undefined} onUpdateSettings={vi.fn()}>
            <Consumer />
          </FileManagerProvider>
        </App>
      </ConfigProvider>
    )

    fireEvent.click(screen.getByRole('button', { name: /Browse/ }))

    expect(await screen.findByText('This part could not load')).toBeInTheDocument()
    expect(screen.getByText('work in progress')).toBeInTheDocument()
  })
})
