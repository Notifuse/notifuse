import '../../__tests__/resizeObserverMock'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { App } from 'antd'
import type { Contact } from '../../services/api/contacts'
import type { List, Workspace } from '../../services/api/types'

vi.mock('../../services/api/contacts', async () => ({
  ...(await vi.importActual<typeof import('../../services/api/contacts')>('../../services/api/contacts')),
  contactsApi: { upsert: vi.fn(), getByID: vi.fn(), list: vi.fn() }
}))

vi.mock('../../services/api/list', () => ({ listsApi: { subscribe: vi.fn() } }))

import { ContactUpsertDrawer } from './ContactUpsertDrawer'
import { contactsApi, UpsertContactOperationAction } from '../../services/api/contacts'
import { listsApi } from '../../services/api/list'
import { ApiError } from '../../services/api/errors'

const workspace = { id: 'ws', settings: { timezone: 'UTC', custom_field_labels: {} } } as unknown as Workspace
const overwrite = /If a contact with this email already exists/

function renderDrawer(contact?: Contact, onContactUpdate?: (contact: Contact) => void) {
  render(
    <App>
      <ContactUpsertDrawer
        workspace={workspace}
        contact={contact}
        open
        onClose={vi.fn()}
        onContactUpdate={onContactUpdate}
      />
    </App>
  )
}

const ann = { id: 'id-ann', email: 'ann@example.com', first_name: 'Ann' } as Contact
const typeEmail = (from: string, to: string) =>
  fireEvent.change(screen.getByDisplayValue(from), { target: { value: to } })
const save = () => fireEvent.click(screen.getByRole('button', { name: 'Save' }))

describe('ContactUpsertDrawer', () => {
  beforeEach(() => vi.clearAllMocks())

  it('warns that an existing contact is overwritten when the email is typed', () => {
    renderDrawer()
    expect(screen.getByText(overwrite)).toBeInTheDocument()
  })

  it('lets the email of an edited contact be changed, and does not speak of overwriting another contact', () => {
    renderDrawer(ann)
    expect(screen.getByDisplayValue('ann@example.com')).toBeEnabled()
    expect(screen.queryByText(overwrite)).toBeNull()
  })

  it('saves an edited contact by its id with the email typed, then hands over the contact as stored', async () => {
    vi.mocked(contactsApi.upsert).mockResolvedValue({
      email: 'ann.lee@example.org',
      contact_id: 'id-ann',
      action: UpsertContactOperationAction.Update
    })
    const stored = { ...ann, email: 'ann.lee@example.org', contact_lists: [] } as Contact
    vi.mocked(contactsApi.getByID).mockResolvedValue({ contact: stored })
    const onContactUpdate = vi.fn()
    renderDrawer(ann, onContactUpdate)
    typeEmail('ann@example.com', 'ann.lee@example.org')
    save()
    await waitFor(() => expect(contactsApi.upsert).toHaveBeenCalledTimes(1))
    // The id designates the contact: an email alone would create another one.
    expect(vi.mocked(contactsApi.upsert).mock.calls[0][0]).toMatchObject({
      workspace_id: 'ws',
      contact: { id: 'id-ann', email: 'ann.lee@example.org' }
    })
    await waitFor(() => expect(onContactUpdate).toHaveBeenCalledWith(stored))
    expect(contactsApi.getByID).toHaveBeenCalledWith({ workspace_id: 'ws', id: 'id-ann' })
    expect(contactsApi.list).not.toHaveBeenCalled()
  })

  it('sends no id for a new contact', async () => {
    vi.mocked(contactsApi.upsert).mockResolvedValue({
      email: 'bo@example.com',
      contact_id: 'id-bo',
      action: UpsertContactOperationAction.Create
    })
    renderDrawer()
    fireEvent.change(screen.getByPlaceholderText('Enter email address'), { target: { value: 'bo@example.com' } })
    save()
    await waitFor(() => expect(contactsApi.upsert).toHaveBeenCalledTimes(1))
    const sent = vi.mocked(contactsApi.upsert).mock.calls[0][0].contact
    expect(sent).toMatchObject({ email: 'bo@example.com' })
    expect(sent).not.toHaveProperty('id')
  })

  it('says another contact has the email or the external ID when the save conflicts', async () => {
    vi.mocked(contactsApi.upsert).mockRejectedValue(new ApiError('conflict', 409))
    const onContactUpdate = vi.fn()
    renderDrawer(ann, onContactUpdate)
    typeEmail('ann@example.com', 'bo@example.com')
    save()
    expect(await screen.findByText('Another contact already has this email or external ID.')).toBeInTheDocument()
    expect(onContactUpdate).not.toHaveBeenCalled()
    // The drawer stays open on what was typed.
    expect(screen.getByDisplayValue('bo@example.com')).toBeInTheDocument()
  })

  describe('adding a new contact to lists', () => {
    const lists = [
      { id: 'news', name: 'Newsletter' },
      { id: 'events', name: 'Events' }
    ] as List[]
    const onClose = vi.fn()
    const renderWithLists = (props: { canWriteLists?: boolean; contact?: Contact; onSuccess?: () => void } = {}) =>
      render(
        <App>
          <ContactUpsertDrawer workspace={workspace} lists={lists} canWriteLists open onClose={onClose} {...props} />
        </App>
      )
    const pick = async (name: string) => {
      fireEvent.mouseDown(screen.getByRole('combobox', { name: 'Lists' }))
      const option = await waitFor(() => {
        const found = [...document.querySelectorAll('.ant-select-item-option')].find((el) => el.textContent === name)
        expect(found).toBeDefined()
        return found!
      })
      fireEvent.click(option)
    }
    const createBo = () => {
      vi.mocked(contactsApi.upsert).mockResolvedValue({
        email: 'bo@example.com',
        contact_id: 'id-bo',
        action: UpsertContactOperationAction.Create
      })
      vi.mocked(contactsApi.getByID).mockResolvedValue({ contact: { id: 'id-bo', email: 'bo@example.com' } as Contact })
      fireEvent.change(screen.getByPlaceholderText('Enter email address'), { target: { value: 'bo@example.com' } })
    }

    it('subscribes the contact to the lists picked once it is saved, then reads it back', async () => {
      vi.mocked(listsApi.subscribe).mockResolvedValue({
        success: true,
        contact_lists: [{ list_id: 'news', status: 'active' }]
      })
      const onSuccess = vi.fn()
      renderWithLists({ onSuccess })
      createBo()
      await pick('Newsletter')
      save()

      await waitFor(() => expect(onSuccess).toHaveBeenCalled())
      expect(listsApi.subscribe).toHaveBeenCalledExactlyOnceWith({
        workspace_id: 'ws',
        // By its id alone: an email sent with it could change the contact's email back.
        contact: { id: 'id-bo' },
        list_ids: ['news']
      })
      // The lists are not a field of the contact.
      expect(vi.mocked(contactsApi.upsert).mock.calls[0][0].contact).toEqual({ workspace_id: 'ws', email: 'bo@example.com' })
      // Read after the subscription, so that the table shows the lists.
      expect(vi.mocked(contactsApi.getByID).mock.invocationCallOrder[0]).toBeGreaterThan(
        vi.mocked(listsApi.subscribe).mock.invocationCallOrder[0]
      )
    })

    it('subscribes to nothing when no list is picked', async () => {
      renderWithLists()
      createBo()
      save()
      await waitFor(() => expect(onClose).toHaveBeenCalled())
      expect(listsApi.subscribe).not.toHaveBeenCalled()
    })

    it('names the lists an existing contact had left, and keeps them out', async () => {
      vi.mocked(listsApi.subscribe).mockResolvedValue({
        success: true,
        contact_lists: [
          { list_id: 'news', status: 'unsubscribed' },
          { list_id: 'events', status: 'active' }
        ]
      })
      renderWithLists()
      createBo()
      await pick('Newsletter')
      await pick('Events')
      save()
      expect(
        await screen.findByText('Not added to Newsletter: the contact had unsubscribed, bounced or reported spam there.')
      ).toBeInTheDocument()
      expect(vi.mocked(listsApi.subscribe).mock.calls[0][0]).not.toHaveProperty('resubscribe')
    })

    it('says the contact is saved when the subscription fails, and closes', async () => {
      vi.mocked(listsApi.subscribe).mockRejectedValue(new ApiError('boom', 500))
      renderWithLists()
      createBo()
      await pick('Events')
      save()
      expect(await screen.findByText(/The contact is saved, but may not be in all the lists you picked/)).toBeInTheDocument()
      expect(screen.queryByText('Failed to save contact. Please try again.')).toBeNull()
      expect(onClose).toHaveBeenCalled()
    })

    it('stays open until the save ends, whatever closes it', async () => {
      let finish: (value: { success: boolean }) => void = () => {}
      vi.mocked(listsApi.subscribe).mockReturnValue(new Promise((resolve) => (finish = resolve)))
      renderWithLists()
      createBo()
      await pick('Events')
      save()
      await waitFor(() => expect(listsApi.subscribe).toHaveBeenCalled())
      fireEvent.click(document.querySelector('.ant-drawer-close')!)
      expect(onClose).not.toHaveBeenCalled()
      finish({ success: true })
      await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
    })

    it('is not offered on an edit, nor open to a member who cannot write lists', () => {
      const { unmount } = renderWithLists({ contact: ann })
      expect(screen.queryByRole('combobox', { name: 'Lists' })).toBeNull()
      unmount()
      renderWithLists({ canWriteLists: false })
      expect(screen.getByRole('combobox', { name: 'Lists' })).toBeDisabled()
    })
  })

  it('moves the focus to an optional field once it is added', async () => {
    renderDrawer()
    const picker = screen.getByRole('combobox')
    fireEvent.mouseDown(picker)
    fireEvent.change(picker, { target: { value: 'Job' } })
    await waitFor(() => expect(document.querySelector('.ant-select-item-option')).not.toBeNull())
    const option = [...document.querySelectorAll('.ant-select-item-option')].find((el) => el.textContent === 'Job Title')
    fireEvent.click(option!)
    await waitFor(() => expect(document.getElementById('job_title')).not.toBeNull())
    await waitFor(() => expect(document.activeElement).toBe(document.getElementById('job_title')))
  })
})
