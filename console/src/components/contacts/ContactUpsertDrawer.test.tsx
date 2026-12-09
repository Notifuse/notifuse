import '../../__tests__/resizeObserverMock'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { App } from 'antd'
import type { Contact } from '../../services/api/contacts'
import type { Workspace } from '../../services/api/types'

vi.mock('../../services/api/contacts', async () => ({
  ...(await vi.importActual<typeof import('../../services/api/contacts')>('../../services/api/contacts')),
  contactsApi: { upsert: vi.fn(), getByID: vi.fn(), list: vi.fn() }
}))

import { ContactUpsertDrawer } from './ContactUpsertDrawer'
import { contactsApi, UpsertContactOperationAction } from '../../services/api/contacts'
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
