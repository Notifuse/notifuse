import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { App, ConfigProvider } from 'antd'
import { FileManagerProvider, useFileManager } from './context'

// The factory counts how often the file manager's module is evaluated: the provider sits on every
// workspace page, and the module (explorer, uploads, storage settings) must load only when a
// picker opens.
const loaded = vi.hoisted(() => ({ count: 0 }))
vi.mock('./fileManager', () => {
  loaded.count += 1
  return { FileManager: () => <div data-testid="file-manager">file manager</div> }
})

function Consumer() {
  const { SelectFileButton } = useFileManager()
  return <SelectFileButton buttonText="Browse" onSelect={vi.fn()} />
}

const renderProvider = () =>
  render(
    <ConfigProvider>
      <App>
        <FileManagerProvider workspaceId="ws" settings={undefined} onUpdateSettings={vi.fn()}>
          <Consumer />
        </FileManagerProvider>
      </App>
    </ConfigProvider>
  )

describe('FileManagerProvider loading', () => {
  it('loads the file manager only once a picker opens', async () => {
    renderProvider()
    expect(screen.getByRole('button', { name: /Browse/ })).toBeInTheDocument()
    expect(loaded.count).toBe(0)

    fireEvent.click(screen.getByRole('button', { name: /Browse/ }))

    expect(await screen.findByTestId('file-manager')).toBeInTheDocument()
    expect(loaded.count).toBe(1)
  })
})
