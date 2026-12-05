import { describe, it, expect, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { App, Button } from 'antd'
import { DeleteBroadcastConfirm } from './DeleteBroadcastConfirm'
import type { Broadcast } from '../../services/api/broadcast'

const broadcastOf = (over: Partial<Broadcast> = {}): Broadcast =>
  ({ id: 'b1', name: 'November news', status: 'cancelled', ...over }) as Broadcast

const renderConfirm = (broadcast: Broadcast | null, onDelete = vi.fn().mockResolvedValue(true)) => {
  const onClose = vi.fn()
  const view = render(
    <App>
      <DeleteBroadcastConfirm broadcast={broadcast} onClose={onClose} onDelete={onDelete}>
        <Button>More actions</Button>
      </DeleteBroadcastConfirm>
    </App>
  )
  return { ...view, onClose, onDelete }
}

describe('DeleteBroadcastConfirm', () => {
  it('shows only its anchor while closed, and a click on it does not open it', () => {
    const { onClose } = renderConfirm(null)
    fireEvent.click(screen.getByRole('button', { name: 'More actions' }))
    expect(screen.queryByText('Delete this broadcast?')).toBeNull()
    expect(onClose).not.toHaveBeenCalled()
  })

  it('says a draft cannot be brought back', () => {
    renderConfirm(broadcastOf({ status: 'draft' }))
    expect(screen.getByText('Delete this broadcast?')).toBeInTheDocument()
    expect(screen.getByText('This cannot be undone.')).toBeInTheDocument()
  })

  it('says the same of a broadcast cancelled before it sent anything', () => {
    renderConfirm(broadcastOf({ status: 'cancelled', started_at: undefined }))
    expect(screen.getByText('This cannot be undone.')).toBeInTheDocument()
  })

  it('says what stays and what goes once the broadcast has sent', () => {
    renderConfirm(broadcastOf({ status: 'cancelled', started_at: '2026-11-15T09:00:00Z' }))
    expect(
      screen.getByText(
        'The emails already sent and their logs are kept, but the broadcast and its statistics are deleted for good.'
      )
    ).toBeInTheDocument()
  })

  it('deletes the broadcast, then closes', async () => {
    const order: string[] = []
    const onDelete = vi.fn(async () => {
      order.push('delete')
      return true
    })
    const { onClose } = renderConfirm(broadcastOf(), onDelete)
    onClose.mockImplementation(() => order.push('close'))
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(order).toEqual(['delete', 'close']))
    expect(onDelete).toHaveBeenCalledWith(expect.objectContaining({ id: 'b1' }))
  })

  it('closes without deleting on Cancel', () => {
    const { onClose, onDelete } = renderConfirm(broadcastOf())
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(onClose).toHaveBeenCalled()
    expect(onDelete).not.toHaveBeenCalled()
  })

  it('closes without deleting on Escape', () => {
    const { onClose, onDelete } = renderConfirm(broadcastOf())
    fireEvent.keyDown(screen.getByText('Delete this broadcast?'), { key: 'Escape', code: 'Escape', keyCode: 27 })
    expect(onClose).toHaveBeenCalled()
    expect(onDelete).not.toHaveBeenCalled()
  })

  it('keeps itself open and its button loading while the delete runs', async () => {
    let finish: (value: boolean) => void = () => {}
    const onDelete = vi.fn(() => new Promise<boolean>((resolve) => (finish = resolve)))
    const { onClose } = renderConfirm(broadcastOf(), onDelete)
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(screen.getByRole('button', { name: /Delete/ })).toHaveClass('ant-btn-loading'))
    fireEvent.keyDown(screen.getByText('Delete this broadcast?'), { key: 'Escape', code: 'Escape', keyCode: 27 })
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(onClose).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: /Delete/ }))
    expect(onDelete).toHaveBeenCalledTimes(1)
    await act(async () => finish(true))
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
  })
})
