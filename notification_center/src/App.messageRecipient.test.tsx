import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import App from './App'
import * as notificationCenterApi from './api/notification_center'
import { mockURLSearchParams, testData } from './test/utils'

vi.mock('./api/notification_center', () => ({
  getContactPreferences: vi.fn(),
  subscribeToLists: vi.fn().mockResolvedValue({ success: true }),
  resubscribeToList: vi.fn().mockResolvedValue({ success: true }),
  unsubscribeOneClick: vi.fn().mockResolvedValue({ success: true }),
  updateContactPreferences: vi.fn().mockResolvedValue({ success: true }),
  parseNotificationCenterParams: vi.fn(),
}))

const row = (listId: string, status: string) => ({
  email: testData.contact.email,
  list_id: listId,
  list_name: 'Newsletter',
  status,
  created_at: '2024-01-01T00:00:00Z',
  updated_at: '2024-01-01T00:00:00Z',
})

// The message of the link was sent to a contact that has changed its email since. The
// server tells the page the list of that message, and whether that contact can still be
// unsubscribed from it.
describe.each([['unsubscribe'], ['confirm_unsubscribe']])(
  'Link of a message sent to a contact that changed its email, action=%s',
  (action) => {
    const params = { ...testData.validParams, action }

    beforeEach(() => {
      vi.clearAllMocks()
      vi.mocked(notificationCenterApi.unsubscribeOneClick).mockResolvedValue({ success: true })
      vi.mocked(notificationCenterApi.resubscribeToList).mockResolvedValue({ success: true })
      vi.mocked(notificationCenterApi.parseNotificationCenterParams).mockReturnValue(params)
      mockURLSearchParams(params)
    })

    describe('nobody holds the address of the link', () => {
      it('asks the message of the link, and shows the unsubscribe alone', async () => {
        vi.mocked(notificationCenterApi.getContactPreferences).mockResolvedValue({
          message_recipient: { list_id: 'newsletter', can_unsubscribe: true },
        })
        render(<App />)

        const prompt = await screen.findByTestId('confirm-unsubscribe')
        expect(notificationCenterApi.getContactPreferences).toHaveBeenCalledWith({
          workspace_id: params.wid,
          email: params.email,
          email_hmac: params.email_hmac,
          mid: params.mid,
        })
        // A private list is not named
        expect(within(prompt).getByRole('button', { name: 'Unsubscribe' })).toBeInTheDocument()
        expect(within(prompt).queryByText(/newsletter/i)).not.toBeInTheDocument()
        // Nothing of a contact: no greeting, no list, no tracking, and nothing written
        expect(screen.queryByText(/welcome/i)).not.toBeInTheDocument()
        expect(screen.queryByText(params.email)).not.toBeInTheDocument()
        expect(document.querySelector('[data-list-id]')).toBeNull()
        expect(screen.queryByText(/no subscriptions settings available/i)).not.toBeInTheDocument()
        expect(screen.queryByTestId('email-tracking')).not.toBeInTheDocument()
        expect(notificationCenterApi.unsubscribeOneClick).not.toHaveBeenCalled()
      })

      it('names a public list', async () => {
        vi.mocked(notificationCenterApi.getContactPreferences).mockResolvedValue({
          message_recipient: { list_id: 'newsletter', list_name: 'Newsletter', can_unsubscribe: true },
        })
        render(<App />)

        const prompt = await screen.findByTestId('confirm-unsubscribe')
        expect(within(prompt).getByText('Newsletter')).toBeInTheDocument()
        expect(within(prompt).getByRole('button', { name: 'Unsubscribe: Newsletter' })).toBeInTheDocument()
      })

      it('unsubscribes when the visitor confirms, and undoes it with the token', async () => {
        const user = userEvent.setup()
        vi.mocked(notificationCenterApi.getContactPreferences).mockResolvedValue({
          message_recipient: { list_id: 'newsletter', can_unsubscribe: true },
        })
        vi.mocked(notificationCenterApi.unsubscribeOneClick).mockResolvedValue({
          success: true,
          unsubscribed_lists: [{ id: 'newsletter', name: '', resubscribe_token: 'undo-token' }],
        })
        render(<App />)

        const prompt = await screen.findByTestId('confirm-unsubscribe')
        await user.click(within(prompt).getByRole('button', { name: 'Unsubscribe' }))

        expect(notificationCenterApi.unsubscribeOneClick).toHaveBeenCalledWith({
          wid: params.wid,
          email: params.email,
          email_hmac: params.email_hmac,
          lids: ['newsletter'],
          mid: params.mid,
        })
        expect(await screen.findByText(/unsubscribed successfully/i)).toBeInTheDocument()
        expect(screen.queryByTestId('confirm-unsubscribe')).not.toBeInTheDocument()
        expect(document.querySelector('[data-list-id]')).toBeNull()

        const undo = screen.getByTestId('undo-unsubscribe')
        await user.click(within(undo).getByRole('button', { name: /^resubscribe$/i }))

        expect(notificationCenterApi.resubscribeToList).toHaveBeenCalledWith({
          wid: params.wid,
          email: params.email,
          email_hmac: params.email_hmac,
          lid: 'newsletter',
          token: 'undo-token',
        })
        expect(await screen.findByText(/resubscribed successfully/i)).toBeInTheDocument()
        expect(screen.queryByTestId('undo-unsubscribe')).not.toBeInTheDocument()
        // Still nothing of a contact, and no subscribe sent for an address nobody holds
        expect(document.querySelector('[data-list-id]')).toBeNull()
        expect(notificationCenterApi.subscribeToLists).not.toHaveBeenCalled()
        expect(notificationCenterApi.updateContactPreferences).not.toHaveBeenCalled()
      })

      it('offers no undo without a token', async () => {
        const user = userEvent.setup()
        vi.mocked(notificationCenterApi.getContactPreferences).mockResolvedValue({
          message_recipient: { list_id: 'newsletter', list_name: 'Newsletter', can_unsubscribe: true },
        })
        render(<App />)

        const prompt = await screen.findByTestId('confirm-unsubscribe')
        await user.click(within(prompt).getByRole('button', { name: /unsubscribe/i }))

        expect(await screen.findByText(/unsubscribed from newsletter/i)).toBeInTheDocument()
        expect(screen.queryByTestId('undo-unsubscribe')).not.toBeInTheDocument()
      })

      it('tells a contact that can no longer be unsubscribed that it already is', async () => {
        vi.mocked(notificationCenterApi.getContactPreferences).mockResolvedValue({
          message_recipient: { list_id: 'newsletter', can_unsubscribe: false },
        })
        render(<App />)

        expect(await screen.findByText(/already unsubscribed/i)).toBeInTheDocument()
        expect(screen.queryByTestId('confirm-unsubscribe')).not.toBeInTheDocument()
        expect(screen.queryByTestId('undo-unsubscribe')).not.toBeInTheDocument()
        expect(notificationCenterApi.unsubscribeOneClick).not.toHaveBeenCalled()
      })

      it('shows nothing for a link to another list than the one of the message', async () => {
        vi.mocked(notificationCenterApi.getContactPreferences).mockResolvedValue({
          message_recipient: { list_id: 'promotions', list_name: 'Promotions', can_unsubscribe: true },
        })
        render(<App />)

        expect(await screen.findByText('Contact not found')).toBeInTheDocument()
        expect(screen.queryByTestId('confirm-unsubscribe')).not.toBeInTheDocument()
        expect(screen.queryByText('Promotions')).not.toBeInTheDocument()
      })
    })

    describe('another contact holds the address of the link', () => {
      // The holder cannot be unsubscribed any more; the contact the message was sent to can
      it.each([['unsubscribed'], ['bounced'], ['complained']])(
        'still offers the unsubscribe when the holder is %s',
        async (holderStatus) => {
          const user = userEvent.setup()
          vi.mocked(notificationCenterApi.getContactPreferences).mockResolvedValue({
            contact: testData.contact,
            public_lists: [{ id: 'newsletter', name: 'Newsletter' }],
            contact_lists: [row('newsletter', holderStatus)],
            message_recipient: { list_id: 'newsletter', list_name: 'Newsletter', can_unsubscribe: true },
          })
          render(<App />)

          const prompt = await screen.findByTestId('confirm-unsubscribe')
          expect(screen.queryByText(/already unsubscribed/i)).not.toBeInTheDocument()
          await user.click(within(prompt).getByRole('button', { name: /unsubscribe/i }))

          expect(notificationCenterApi.unsubscribeOneClick).toHaveBeenCalledWith(
            expect.objectContaining({ lids: ['newsletter'], mid: params.mid })
          )
          expect(await screen.findByText(/unsubscribed from newsletter/i)).toBeInTheDocument()
        }
      )

      // The unsubscribe and its undo act on the contact the message was sent to: the
      // holder's lists stay as the server keeps them.
      it.each([['bounced'], ['complained']])(
        'keeps the holder %s on the list once the visitor confirms',
        async (holderStatus) => {
          const user = userEvent.setup()
          vi.mocked(notificationCenterApi.getContactPreferences).mockResolvedValue({
            contact: testData.contact,
            public_lists: [{ id: 'newsletter', name: 'Newsletter' }],
            contact_lists: [row('newsletter', holderStatus)],
            message_recipient: { list_id: 'newsletter', list_name: 'Newsletter', can_unsubscribe: true },
          })
          render(<App />)

          const prompt = await screen.findByTestId('confirm-unsubscribe')
          await user.click(within(prompt).getByRole('button', { name: /unsubscribe/i }))
          expect(await screen.findByText(/unsubscribed from newsletter/i)).toBeInTheDocument()

          const holderRow = document.querySelector('[data-list-id="newsletter"]') as HTMLElement
          // Its badge, and a button that cannot subscribe it
          expect(within(holderRow).getAllByText(holderStatus)).toHaveLength(2)
          expect(within(holderRow).getByRole('button')).toBeDisabled()
        }
      )

      it('shows the holder as the server keeps it after the undo', async () => {
        const user = userEvent.setup()
        const holderUnsubscribed = {
          contact: testData.contact,
          public_lists: [{ id: 'newsletter', name: 'Newsletter' }],
          contact_lists: [row('newsletter', 'unsubscribed')],
          message_recipient: { list_id: 'newsletter', list_name: 'Newsletter', can_unsubscribe: true },
        }
        vi.mocked(notificationCenterApi.getContactPreferences).mockResolvedValue(holderUnsubscribed)
        vi.mocked(notificationCenterApi.unsubscribeOneClick).mockResolvedValue({
          success: true,
          unsubscribed_lists: [{ id: 'newsletter', name: 'Newsletter', resubscribe_token: 'undo-token' }],
        })
        render(<App />)

        const prompt = await screen.findByTestId('confirm-unsubscribe')
        await user.click(within(prompt).getByRole('button', { name: /unsubscribe/i }))
        const undo = await screen.findByTestId('undo-unsubscribe')
        await user.click(within(undo).getByRole('button', { name: /^resubscribe$/i }))

        expect(notificationCenterApi.resubscribeToList).toHaveBeenCalledWith(
          expect.objectContaining({ lid: 'newsletter', token: 'undo-token' })
        )
        // The undo restored the contact the message was sent to; the holder stays unsubscribed.
        await vi.waitFor(() => expect(notificationCenterApi.getContactPreferences).toHaveBeenCalledTimes(2))
        const holderRow = document.querySelector('[data-list-id="newsletter"]') as HTMLElement
        expect(within(holderRow).getByRole('button', { name: /subscribe/i })).toHaveTextContent(/^subscribe$/i)
      })

      it('asks once when both can be unsubscribed', async () => {
        vi.mocked(notificationCenterApi.getContactPreferences).mockResolvedValue({
          contact: testData.contact,
          public_lists: [{ id: 'newsletter', name: 'Newsletter' }],
          contact_lists: [row('newsletter', 'active')],
          message_recipient: { list_id: 'newsletter', list_name: 'Newsletter', can_unsubscribe: true },
        })
        render(<App />)

        expect(await screen.findAllByTestId('confirm-unsubscribe')).toHaveLength(1)
        expect(screen.getByText(/welcome/i)).toBeInTheDocument()
      })

      it('tells both are unsubscribed when neither can be', async () => {
        vi.mocked(notificationCenterApi.getContactPreferences).mockResolvedValue({
          contact: testData.contact,
          public_lists: [{ id: 'newsletter', name: 'Newsletter' }],
          contact_lists: [row('newsletter', 'unsubscribed')],
          message_recipient: { list_id: 'newsletter', list_name: 'Newsletter', can_unsubscribe: false },
        })
        render(<App />)

        expect(await screen.findByText(/already unsubscribed/i)).toBeInTheDocument()
        expect(screen.queryByTestId('confirm-unsubscribe')).not.toBeInTheDocument()
      })

      it('leaves the holder as it is for a message of another list', async () => {
        vi.mocked(notificationCenterApi.getContactPreferences).mockResolvedValue({
          contact: testData.contact,
          public_lists: [{ id: 'newsletter', name: 'Newsletter' }],
          contact_lists: [row('newsletter', 'bounced')],
          message_recipient: { list_id: 'promotions', can_unsubscribe: true },
        })
        render(<App />)

        expect(await screen.findByText(/welcome/i)).toBeInTheDocument()
        expect(screen.queryByTestId('confirm-unsubscribe')).not.toBeInTheDocument()
      })
    })
  }
)

// The other links of an email act on the holder of the address alone
describe('Link of a message sent to a contact that changed its email, other actions', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it.each([['confirm'], ['tracking'], ['tracking_optout'], [undefined]])(
    'shows nothing for action=%s when nobody holds the address',
    async (action) => {
      const params = { ...testData.validParams, ...(action ? { action } : {}) }
      vi.mocked(notificationCenterApi.parseNotificationCenterParams).mockReturnValue(params)
      mockURLSearchParams(params)
      vi.mocked(notificationCenterApi.getContactPreferences).mockResolvedValue({
        message_recipient: { list_id: 'newsletter', list_name: 'Newsletter', can_unsubscribe: true },
      })
      render(<App />)

      expect(await screen.findByText('Contact not found')).toBeInTheDocument()
      expect(screen.queryByTestId('confirm-unsubscribe')).not.toBeInTheDocument()
      expect(screen.queryByTestId('confirm-subscription')).not.toBeInTheDocument()
      expect(notificationCenterApi.subscribeToLists).not.toHaveBeenCalled()
      expect(notificationCenterApi.updateContactPreferences).not.toHaveBeenCalled()
    }
  )
})
