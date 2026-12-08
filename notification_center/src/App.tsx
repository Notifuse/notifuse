import { useState, useEffect, useRef, useCallback } from 'react'
import {
  getContactPreferences,
  parseNotificationCenterParams,
  resubscribeToList,
  subscribeToLists,
  unsubscribeOneClick,
  updateContactPreferences
} from './api/notification_center'
import type {
  ContactPreferencesResponse,
  ContactTrackingState,
  List,
  TrackingConsent
} from './api/notification_center'
import { Button } from '@/components/ui/button'
import { TrackingDialog, type TrackingDialogMode } from './components/TrackingDialog'
import { ConfirmCard } from './components/ConfirmCard'
import { trackingStatusKey } from './lib/trackingStatus'
import { Toaster } from '@/components/ui/sonner'
import { toast } from 'sonner'
import { getTranslation, getLanguage } from './translations'
import type { Language } from './translations'
import languageIcon from './assets/language-icon.svg'

// Language display names for the selector
const languageNames: Record<Language, string> = {
  en: 'English',
  fr: 'Français',
  es: 'Español',
  de: 'Deutsch',
  zh: '中文',
  hi: 'हिन्दी',
  ar: 'العربية',
  pt: 'Português',
  ru: 'Русский',
  ja: '日本語',
  pl: 'Polski',
  cs: 'Čeština',
  sk: 'Slovenčina'
}

// The contact preference fields a write changes; absent fields are left as they are
interface PreferenceUpdate {
  language?: string
  timezone?: string
}

// A list as the page shows it, with the contact's status on it
type ListWithStatus = List & { status?: string }

// The lists the page shows, and whether the contact is subscribed to each, from their
// preferences: the lists they have a row on, private ones included, then the public
// lists they are not on
function listsFromPreferences(data: ContactPreferencesResponse): {
  lists: ListWithStatus[]
  subscriptions: Record<string, boolean>
} {
  const subscriptions: Record<string, boolean> = {}
  const lists: ListWithStatus[] = []

  data.contact_lists?.forEach((contactList) => {
    subscriptions[contactList.list_id] = contactList.status === 'active'

    // The public list carries the name and description
    const publicList = data.public_lists?.find((list) => list.id === contactList.list_id)
    if (publicList) {
      lists.push({ ...publicList, status: contactList.status })
    } else {
      // A private list
      lists.push({
        id: contactList.list_id,
        name: contactList.list_name || `List ${contactList.list_id}`,
        status: contactList.status
      })
    }
  })

  data.public_lists?.forEach((list) => {
    if (!lists.some((l) => l.id === list.id)) {
      lists.push({ ...list, status: 'unsubscribed' })
      subscriptions[list.id] = false
    }
  })

  return { lists, subscriptions }
}

// What the double opt-in confirmation link can do for a list, read from the contact's
// preferences: ask them to confirm, their click subscribing them; tell them they are
// already subscribed; or nothing, for a bounce or a complaint, a private list they are
// not on, or a list that no longer exists, which the server would refuse or ignore
type SubscriptionConfirmation = 'ask' | 'subscribed' | 'unavailable'

function subscriptionConfirmationFor(
  listId: string,
  data: ContactPreferencesResponse
): SubscriptionConfirmation {
  const row = data.contact_lists?.find((cl) => cl.list_id === listId)
  if (row?.status === 'active') {
    return 'subscribed'
  }
  // A pending row, private lists included: the confirmation the workspace asked for
  if (row?.status === 'pending') {
    return 'ask'
  }
  // A public list the contact is not on, or left: the signed link brings them back.
  // The workspace decides who joins a private list.
  const isPublic = data.public_lists?.some((list) => list.id === listId) ?? false
  if (isPublic && (!row || row.status === 'unsubscribed')) {
    return 'ask'
  }
  return 'unavailable'
}

function App() {
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [notificationData, setNotificationData] = useState<ContactPreferencesResponse | null>(null)
  const [subscriptions, setSubscriptions] = useState<Record<string, boolean>>({})
  const [processingLists, setProcessingLists] = useState<Record<string, boolean>>({})
  const [allLists, setAllLists] = useState<ListWithStatus[]>([])
  const [language, setLanguage] = useState<Language>(getLanguage())
  const [showLanguageMenu, setShowLanguageMenu] = useState(false)
  const [confirmationResult, setConfirmationResult] = useState<{
    success: boolean
    messageKey: string
    listId?: string
    listName?: string
    canResubscribe?: boolean
  } | null>(null)
  // Short-lived undo tokens returned by POST /unsubscribe during this tab session, keyed by
  // list ID, so a contact can undo an accidental unsubscribe even on a private list.
  const [resubscribeTokens, setResubscribeTokens] = useState<
    Record<string, { token: string; name: string }>
  >({})
  const [isPreviewMode, setIsPreviewMode] = useState(false)
  // List the visitor is asked to confirm unsubscribing from: the email's unsubscribe
  // link (action=unsubscribe) or the List-Unsubscribe header link (action=confirm_unsubscribe)
  const [pendingUnsubscribeListId, setPendingUnsubscribeListId] = useState<string | null>(null)
  // List the visitor is asked to confirm subscribing to: the double opt-in link (action=confirm)
  const [pendingConfirmListId, setPendingConfirmListId] = useState<string | null>(null)
  // What the workspace tracks and what is tracked for this contact
  const [tracking, setTracking] = useState<ContactTrackingState | null>(null)
  const [savingTracking, setSavingTracking] = useState(false)
  // The tracking dialog, when open. The opt-out link of an email
  // (action=tracking_optout) opens it on its confirmation: nothing is written until
  // the visitor confirms
  const [trackingDialog, setTrackingDialog] = useState<TrackingDialogMode | null>(null)
  const [trackingOptoutError, setTrackingOptoutError] = useState<string | undefined>()
  const languageMenuRef = useRef<HTMLDivElement>(null)
  const confirmationResultRef = useRef<HTMLDivElement>(null)
  // Set when the result banner must take focus once shown: the confirmation card's button,
  // which had it, is gone
  const focusConfirmationResultRef = useRef(false)

  // Translation helper function
  const t = (key: string, vars?: Record<string, string>) => getTranslation(key, language, vars)

  // Browser preferences detected on load, waiting for the visitor's first interaction
  const pendingPreferenceSyncRef = useRef<PreferenceUpdate | null>(null)
  const hasInteractedRef = useRef(false)
  // Preference writes are sent one after the other, so a language the visitor picks is
  // always saved after - and so overrides - the detected one
  const preferenceWritesRef = useRef<Promise<void>>(Promise.resolve())

  const savePreferences = useCallback((update: PreferenceUpdate) => {
    const params = parseNotificationCenterParams()
    if (!params) {
      return
    }

    preferenceWritesRef.current = preferenceWritesRef.current
      .then(() =>
        updateContactPreferences({
          workspace_id: params.wid,
          email: params.email,
          email_hmac: params.email_hmac,
          ...update
        })
      )
      .then(
        () => undefined,
        (err) => console.error('Failed to save preferences:', err)
      )
  }, [])

  // The browser's language and timezone are saved on the visitor's first click, tap or key
  // press, never on load: email security scanners open these links in real browsers and
  // would otherwise write their own timezone (often UTC) onto the contact.
  const syncPreferencesAfterInteraction = useCallback(
    (update: PreferenceUpdate) => {
      if (hasInteractedRef.current) {
        savePreferences(update)
      } else {
        pendingPreferenceSyncRef.current = update
      }
    },
    [savePreferences]
  )

  useEffect(() => {
    const onFirstInteraction = () => {
      document.removeEventListener('pointerdown', onFirstInteraction, true)
      document.removeEventListener('keydown', onFirstInteraction, true)
      hasInteractedRef.current = true
      if (pendingPreferenceSyncRef.current) {
        savePreferences(pendingPreferenceSyncRef.current)
        pendingPreferenceSyncRef.current = null
      }
    }

    // Capture phase, so the detected preferences are queued before anything the page's own
    // handlers save for the same interaction
    document.addEventListener('pointerdown', onFirstInteraction, true)
    document.addEventListener('keydown', onFirstInteraction, true)
    return () => {
      document.removeEventListener('pointerdown', onFirstInteraction, true)
      document.removeEventListener('keydown', onFirstInteraction, true)
    }
  }, [savePreferences])

  useEffect(() => {
    async function loadNotificationData() {
      ;(window as Window & { Consecration?: string }).Consecration =
        'Imperet illi Deus, supplices deprecamur: tuque, Princeps militiae caelestis, Satanam aliosque spiritus malignos, qui ad perditionem animarum pervagantur in mundo, divina virtute in infernum detrude. Amen.'

      try {
        // Parse parameters from URL
        const params = parseNotificationCenterParams()

        if (!params) {
          setError(t('missingParameters'))
          setLoading(false)
          return
        }

        // Detect preview mode (test email, preview message ID, or fake HMAC)
        const isPreview =
          params.mid === 'preview' ||
          params.email === 'john.doe@example.com' ||
          params.email_hmac === 'abc123' ||
          params.email_hmac === '...'

        if (isPreview) {
          setIsPreviewMode(true)
          setLoading(false)
          // Don't make API calls in preview mode
          return
        }

        // Load notification center data. The message of the link tells the server which
        // contact it was sent to, in case that contact has changed its email since.
        const data = await getContactPreferences({
          workspace_id: params.wid,
          email: params.email,
          email_hmac: params.email_hmac,
          ...(params.mid ? { mid: params.mid } : {})
        })

        const isUnsubscribeLink =
          (params.action === 'unsubscribe' || params.action === 'confirm_unsubscribe') &&
          !!params.lid
        // The contact the message was sent to, when it has left the address of the link:
        // only the unsubscribe link of that message, for its own list, reaches it
        const recipient =
          isUnsubscribeLink && data.message_recipient?.list_id === params.lid
            ? data.message_recipient
            : null

        // Nobody holds the address of the link. The page then only offers to unsubscribe
        // the contact the message was sent to, and shows nothing of a contact.
        if (!data.contact) {
          if (!recipient || !params.lid) {
            throw new Error('Contact not found')
          }
          setNotificationData({ message_recipient: recipient })
          if (recipient.can_unsubscribe) {
            setPendingUnsubscribeListId(params.lid)
          } else {
            setConfirmationResult({
              success: true,
              messageKey: 'alreadyUnsubscribed',
              listId: params.lid
            })
          }
          setLoading(false)
          return
        }
        setNotificationData(data)

        // Auto-detect browser language and timezone, sync if different from contact
        const browserLang = navigator.language.split('-')[0].toLowerCase()
        const browserTz = Intl.DateTimeFormat().resolvedOptions().timeZone
        const contactLang = data.contact?.language || null
        const contactTz = data.contact?.timezone || null

        const langChanged = browserLang.length === 2 && !contactLang
        const tzChanged = !!browserTz && contactTz !== browserTz

        if (langChanged || tzChanged) {
          syncPreferencesAfterInteraction({
            ...(langChanged ? { language: browserLang } : {}),
            ...(tzChanged ? { timezone: browserTz } : {})
          })

          // Also update the widget UI language if the browser lang is supported
          if (langChanged && browserLang in languageNames) {
            setLanguage(browserLang as Language)
          }
        }

        const { lists: combinedLists, subscriptions: initialSubscriptions } =
          listsFromPreferences(data)
        setAllLists(combinedLists)
        setSubscriptions(initialSubscriptions)
        setTracking(data.tracking ?? null)

        // Email links to the tracking dialog only read: a security scanner that opens
        // them must not change what the contact chose
        const tracks = !!data.tracking && (data.tracking.opens_enabled || data.tracking.clicks_enabled)
        // A refusal is recorded even while the workspace tracks nothing: it still
        // holds when tracking is turned back on
        if (data.tracking && params.action === 'tracking_optout') {
          setTrackingDialog('optout')
        }
        if (tracks && params.action === 'tracking') {
          setTrackingDialog('manage')
        }

        // The email's unsubscribe link lands here, and so does the List-Unsubscribe header
        // link when it is opened rather than one-click POSTed (the server redirects the
        // GET). Email security scanners open every link of an email, in a real browser
        // too, so nothing is unsubscribed until the visitor confirms.
        if (isUnsubscribeLink && params.lid) {
          // Automations also email contacts who aren't on their list, with that list's
          // header link, so a contact with no row on the list is asked too, and so is one
          // whose double opt-in is still pending, whom marketing emails reach as well.
          // The contact the message was sent to is asked through the same card.
          const row = data.contact_lists?.find((cl) => cl.list_id === params.lid)
          if (
            initialSubscriptions[params.lid] ||
            !row ||
            row.status === 'pending' ||
            recipient?.can_unsubscribe
          ) {
            setPendingUnsubscribeListId(params.lid)
          } else if (
            combinedLists.find((list) => list.id === params.lid)?.status === 'unsubscribed'
          ) {
            setConfirmationResult({
              success: true,
              messageKey: 'alreadyUnsubscribed',
              listId: params.lid
            })
          }
        }

        // The double opt-in confirmation link: for the same reason, the subscription is
        // confirmed only when the visitor clicks
        if (params.action === 'confirm' && params.lid) {
          const confirmation = subscriptionConfirmationFor(params.lid, data)
          if (confirmation === 'ask') {
            setPendingConfirmListId(params.lid)
          } else if (confirmation === 'subscribed') {
            setConfirmationResult({ success: true, messageKey: 'alreadySubscribed', listId: params.lid })
          } else {
            setConfirmationResult({ success: false, messageKey: 'confirmSubscriptionFailed' })
          }
        }

        setLoading(false)
      } catch (err) {
        console.error('Failed to load notification center data:', err)
        setError(err instanceof Error ? err.message : t('failedToLoad'))
        setLoading(false)
      }
    }

    loadNotificationData()
    // Runs once: it reads the URL and the contact's preferences, and writes nothing.
    // The links of an email only ask; the visitor's click does the rest.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  useEffect(() => {
    if (confirmationResult && focusConfirmationResultRef.current) {
      focusConfirmationResultRef.current = false
      confirmationResultRef.current?.focus()
    }
  }, [confirmationResult])

  const closeTrackingDialog = useCallback(() => {
    setTrackingDialog(null)
    setTrackingOptoutError(undefined)
  }, [])

  // Set favicon when logo is available
  useEffect(() => {
    if (notificationData?.logo_url) {
      const existingLink = document.querySelector("link[rel*='icon']") as HTMLLinkElement | null
      const link = existingLink || document.createElement('link')
      link.type = 'image/x-icon'
      link.rel = 'shortcut icon'
      link.href = notificationData.logo_url

      if (!existingLink) {
        document.head.appendChild(link)
      }
    }
  }, [notificationData?.logo_url])

  // Update page title with contact information
  useEffect(() => {
    if (notificationData?.contact) {
      const pageName = getTranslation('emailSubscriptions', language)
      document.title = `${notificationData.contact.email} | ${pageName}`
    }
  }, [notificationData?.contact, language])

  // Handle clicks outside language menu to close it
  useEffect(() => {
    function handleClickOutside(event: MouseEvent) {
      if (
        languageMenuRef.current &&
        !languageMenuRef.current.contains(event.target as Node) &&
        showLanguageMenu
      ) {
        setShowLanguageMenu(false)
      }
    }

    function handleEscapeKey(event: KeyboardEvent) {
      if (event.key === 'Escape' && showLanguageMenu) {
        setShowLanguageMenu(false)
      }
    }

    document.addEventListener('mousedown', handleClickOutside)
    document.addEventListener('keydown', handleEscapeKey)

    return () => {
      document.removeEventListener('mousedown', handleClickOutside)
      document.removeEventListener('keydown', handleEscapeKey)
    }
  }, [showLanguageMenu])

  // Handle keyboard events for language menu
  const handleLanguageKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'Escape') {
      setShowLanguageMenu(false)
    }
    if (e.key === 'Enter' || e.key === ' ') {
      setShowLanguageMenu(!showLanguageMenu)
    }
  }

  // Handle keyboard selection within dropdown
  const handleLanguageOptionKeyDown = (e: React.KeyboardEvent, code: string) => {
    if (e.key === 'Enter' || e.key === ' ') {
      setLanguage(code as Language)
      setShowLanguageMenu(false)
      e.preventDefault()
      if (!isPreviewMode) {
        savePreferences({ language: code })
      }
    }
  }

  // Reads the contact's preferences again after a subscribe the server accepted, and
  // returns whether they are now subscribed to listId. The server also answers success
  // when it leaves the contact as they were (a bounce or a complaint kept on the list, a
  // disposable address), and only the preferences tell. The lists keep their order on
  // screen. When the preferences cannot be read, the server's answer stands.
  const reloadAfterSubscribe = async (
    params: { wid: string; email: string; email_hmac: string },
    listId: string
  ): Promise<boolean> => {
    try {
      const data = await getContactPreferences({
        workspace_id: params.wid,
        email: params.email,
        email_hmac: params.email_hmac
      })
      const { lists, subscriptions: refreshed } = listsFromPreferences(data)
      setNotificationData(data)
      setAllLists((prev) => {
        const byId = new Map(lists.map((list) => [list.id, list]))
        const kept = prev.map((list) => byId.get(list.id) ?? list)
        return [...kept, ...lists.filter((list) => !prev.some((p) => p.id === list.id))]
      })
      setSubscriptions(refreshed)
      return refreshed[listId] ?? false
    } catch (err) {
      console.error('Failed to reload preferences after subscribing:', err)
      setSubscriptions((prev) => ({ ...prev, [listId]: true }))
      setAllLists((prev) =>
        prev.map((list) => (list.id === listId ? { ...list, status: 'active' } : list))
      )
      return true
    }
  }

  const subscribe = async (listId: string) => {
    // Put back on failure: a pending row stays pending, it does not become unsubscribed
    const previousStatus = allLists.find((list) => list.id === listId)?.status
    const wasSubscribed = subscriptions[listId] ?? false
    try {
      // Clear any previous confirmation result unless it is an active undo banner for another list
      setConfirmationResult((prev) =>
        prev && prev.canResubscribe && prev.listId !== listId ? prev : null
      )

      // Set processing state
      setProcessingLists((prev) => ({ ...prev, [listId]: true }))

      // Update local state optimistically
      setSubscriptions((prev) => ({
        ...prev,
        [listId]: true
      }))

      // Also update list status if possible
      setAllLists((prev) =>
        prev.map((list) => (list.id === listId ? { ...list, status: 'active' } : list))
      )

      if (notificationData?.contact) {
        const params = parseNotificationCenterParams()

        if (!params) {
          throw new Error('Missing required parameters')
        }

        // Send only the contact identifier + email_hmac so stale profile/tracking fields
        // loaded at page init can never overwrite preferences saved during this session.
        const response = await subscribeToLists({
          workspace_id: params.wid,
          contact: { id: '', email: params.email, email_hmac: params.email_hmac },
          list_ids: [listId]
        })
        if (!response.success) {
          throw new Error('Subscribe was not successful')
        }

        setResubscribeTokens((prev) => {
          if (!(listId in prev)) {
            return prev
          }
          const next = { ...prev }
          delete next[listId]
          return next
        })

        if (await reloadAfterSubscribe(params, listId)) {
          toast.success(t('successSubscribed'), {
            style: { backgroundColor: '#f0fdf4', borderLeft: '4px solid #22c55e', color: '#166534' },
            duration: 3000
          })
        } else {
          toast.error(t('failedSubscribe'))
        }
      }
    } catch (err) {
      // Revert local state on error
      setSubscriptions((prev) => ({
        ...prev,
        [listId]: wasSubscribed
      }))

      // Revert list status
      setAllLists((prev) =>
        prev.map((list) => (list.id === listId ? { ...list, status: previousStatus } : list))
      )

      console.error('Failed to subscribe:', err)
      toast.error(t('failedSubscribe'))
    } finally {
      // Clear processing state
      setProcessingLists((prev) => ({ ...prev, [listId]: false }))
    }
  }

  const unsubscribe = async (listId: string) => {
    try {
      // Clear any previous confirmation result unless it is an active undo banner for another list
      setConfirmationResult((prev) =>
        prev && prev.canResubscribe && prev.listId !== listId ? prev : null
      )

      // Set processing state
      setProcessingLists((prev) => ({ ...prev, [listId]: true }))

      // Update local state optimistically
      setSubscriptions((prev) => ({
        ...prev,
        [listId]: false
      }))

      // Also update list status if possible
      setAllLists((prev) =>
        prev.map((list) => (list.id === listId ? { ...list, status: 'unsubscribed' } : list))
      )

      if (notificationData?.contact) {
        const params = parseNotificationCenterParams()

        if (!params) {
          throw new Error('Missing required parameters')
        }

        // Call API to unsubscribe from list
        const response = await unsubscribeOneClick({
          wid: params.wid,
          email: params.email,
          email_hmac: params.email_hmac,
          lids: [listId],
          mid: params.mid
        })
        if (!response.success) {
          throw new Error('Unsubscribe was not successful')
        }

        const match = response.unsubscribed_lists?.find((l) => l.id === listId)
        if (match?.resubscribe_token) {
          const existingName = allLists.find((l) => l.id === listId)?.name || ''
          setResubscribeTokens((prev) => ({
            ...prev,
            [listId]: { token: match.resubscribe_token!, name: match.name || existingName }
          }))
        }

        toast.success(t('successUnsubscribed'), {
          style: { backgroundColor: '#f0fdf4', borderLeft: '4px solid #22c55e', color: '#166534' },
          duration: 3000
        })
      }
    } catch (err) {
      // Revert local state on error
      setSubscriptions((prev) => ({
        ...prev,
        [listId]: true
      }))

      // Revert list status
      setAllLists((prev) =>
        prev.map((list) => (list.id === listId ? { ...list, status: 'active' } : list))
      )

      console.error('Failed to unsubscribe:', err)
      toast.error(t('failedUnsubscribe'))
    } finally {
      // Clear processing state
      setProcessingLists((prev) => ({ ...prev, [listId]: false }))
    }
  }

  const confirmUnsubscribe = async (listId: string) => {
    const params = parseNotificationCenterParams()
    if (!params) {
      return
    }

    setProcessingLists((prev) => ({ ...prev, [listId]: true }))

    try {
      const response = await unsubscribeOneClick({
        wid: params.wid,
        email: params.email,
        email_hmac: params.email_hmac,
        lids: [listId],
        mid: params.mid
      })

      if (!response.success) {
        throw new Error('Unsubscribe was not successful')
      }

      const match = response.unsubscribed_lists?.find((l) => l.id === listId)
      if (match?.resubscribe_token) {
        setResubscribeTokens((prev) => ({
          ...prev,
          [listId]: { token: match.resubscribe_token!, name: match.name }
        }))
      }

      const existing = allLists.find((list) => list.id === listId)
      const isPublic = notificationData?.public_lists?.some((l) => l.id === listId) ?? false
      const recipientList = notificationData?.message_recipient
      const listName =
        match?.name ||
        existing?.name ||
        (recipientList?.list_id === listId ? recipientList.list_name : undefined)
      const canResubscribe =
        Boolean(match?.resubscribe_token) ||
        (isPublic && existing?.status !== 'bounced' && existing?.status !== 'complained')

      setSubscriptions((prev) => ({ ...prev, [listId]: false }))
      // Only an active or pending row moves to unsubscribed, as on the server; a bounce or a
      // complaint stays. A link sent to a contact that has left the address unsubscribes that
      // contact and the holder alike.
      setAllLists((prev) =>
        prev.map((list) =>
          list.id === listId && (list.status === 'active' || list.status === 'pending')
            ? { ...list, status: 'unsubscribed' }
            : list
        )
      )
      setPendingUnsubscribeListId(null)
      focusConfirmationResultRef.current = true
      setConfirmationResult({
        success: true,
        messageKey: listName ? 'unsubscribeSuccessFromList' : 'unsubscribeSuccess',
        listId,
        listName: listName || undefined,
        canResubscribe
      })
    } catch (err) {
      console.error('Failed to unsubscribe:', err)
      setConfirmationResult({ success: false, messageKey: 'unsubscribeFailed' })
    } finally {
      setProcessingLists((prev) => ({ ...prev, [listId]: false }))
    }
  }

  // Restores a subscription after an unsubscribe, using the short-lived undo token when
  // available (required for private lists) and falling back to /subscribe on public lists.
  const resubscribe = async (
    listId: string,
    options?: { fromBanner?: boolean; listName?: string }
  ) => {
    const params = parseNotificationCenterParams()
    if (!params) {
      return
    }

    const undoEntry = resubscribeTokens[listId]
    const isPublic = notificationData?.public_lists?.some((l) => l.id === listId) ?? false
    if (!undoEntry && !isPublic) {
      return
    }

    const errorStatusOf = (err: unknown): number | undefined =>
      err && typeof err === 'object' && 'status' in err && typeof (err as { status?: unknown }).status === 'number'
        ? (err as { status: number }).status
        : undefined
    const isDefinitiveTokenRejection = (status: number | undefined): boolean =>
      status === 400 || status === 401 || status === 404 || status === 409
    const isExpiredTokenError = (err: unknown, status: number | undefined): boolean =>
      status === 400 && err instanceof Error && /expired/i.test(err.message)

    setProcessingLists((prev) => ({ ...prev, [listId]: true }))
    try {
      let resolvedName = options?.listName || undoEntry?.name || allLists.find((l) => l.id === listId)?.name

      let usedFallbackSubscribe = false
      let verifiedBySubscribe = false
      if (undoEntry) {
        try {
          const response = await resubscribeToList({
            wid: params.wid,
            email: params.email,
            email_hmac: params.email_hmac,
            lid: listId,
            token: undoEntry.token
          })
          if (!response.success) {
            throw new Error('Resubscribe was not successful')
          }
          if (response.list?.name) {
            resolvedName = response.list.name
          }
        } catch (undoErr) {
          const status = errorStatusOf(undoErr)
          // Only fall back to signed /subscribe on a public list when the undo token expired.
          // Never fall back on 409 (removed/bounced/complained), 401, or 404, and send only
          // email + email_hmac so stale tracking consent fields are never rewritten.
          if (isPublic && isExpiredTokenError(undoErr, status) && notificationData?.contact) {
            const fallback = await subscribeToLists({
              workspace_id: params.wid,
              contact: { id: '', email: params.email, email_hmac: params.email_hmac },
              list_ids: [listId]
            })
            if (!fallback.success) {
              throw new Error('Subscribe was not successful')
            }
            usedFallbackSubscribe = true
            verifiedBySubscribe = true
          } else {
            throw undoErr
          }
        }
      }
      if (!undoEntry && !usedFallbackSubscribe && notificationData?.contact) {
        const response = await subscribeToLists({
          workspace_id: params.wid,
          contact: { id: '', email: params.email, email_hmac: params.email_hmac },
          list_ids: [listId]
        })
        if (!response.success) {
          throw new Error('Subscribe was not successful')
        }
        verifiedBySubscribe = true
      }

      // Public /subscribe returns {success:true} even when the server kept a bounce or
      // complaint: re-read /preferences to verify the membership actually became active.
      if (verifiedBySubscribe) {
        const active = await reloadAfterSubscribe(params, listId)
        if (!active) {
          setResubscribeTokens((prev) => {
            if (!(listId in prev)) {
              return prev
            }
            const next = { ...prev }
            delete next[listId]
            return next
          })
          setConfirmationResult((prev) =>
            prev && prev.listId === listId ? { ...prev, canResubscribe: false } : prev
          )
          toast.error(t('resubscribeFailed'))
          return
        }
      } else if (notificationData?.contact && notificationData.message_recipient?.list_id === listId) {
        // The message of the link was sent to a contact that has left the address: the undo
        // restores the rows the token carries, and the lists shown are the holder's, read again
        // as the server keeps them.
        await reloadAfterSubscribe(params, listId)
      } else {
        setSubscriptions((prev) => ({ ...prev, [listId]: true }))
        setAllLists((prev) => {
          const exists = prev.some((list) => list.id === listId)
          if (exists) {
            return prev.map((list) => (list.id === listId ? { ...list, status: 'active' } : list))
          }
          // A private list absent from /preferences is shown once the contact is back on it.
          return [
            ...prev,
            {
              id: listId,
              name: resolvedName || listId,
              status: 'active'
            }
          ]
        })
      }

      setResubscribeTokens((prev) => {
        if (!(listId in prev)) {
          return prev
        }
        const next = { ...prev }
        delete next[listId]
        return next
      })
      if (options?.fromBanner) {
        focusConfirmationResultRef.current = true
        setConfirmationResult({
          success: true,
          messageKey: resolvedName ? 'resubscribeSuccessToList' : 'resubscribeSuccess',
          listId,
          listName: resolvedName || undefined,
          canResubscribe: false
        })
      } else {
        setConfirmationResult((prev) =>
          prev && prev.canResubscribe && prev.listId !== listId ? prev : null
        )
        toast.success(t('successSubscribed'), {
          style: { backgroundColor: '#f0fdf4', borderLeft: '4px solid #22c55e', color: '#166534' },
          duration: 3000
        })
      }
    } catch (err) {
      console.error('Failed to resubscribe:', err)
      const status = errorStatusOf(err)
      // Only discard the undo token on a definitive server rejection (expired, invalid,
      // removed/bounced/complained, list deleted). Keep it on transient network/429/5xx
      // errors so "Please try again" actually works. Sync every control for this list.
      if (undoEntry && isDefinitiveTokenRejection(status)) {
        setResubscribeTokens((prev) => {
          const next = { ...prev }
          delete next[listId]
          return next
        })
        setConfirmationResult((prev) =>
          prev && prev.listId === listId ? { ...prev, canResubscribe: false } : prev
        )
      }
      toast.error(t('resubscribeFailed'))
    } finally {
      setProcessingLists((prev) => ({ ...prev, [listId]: false }))
    }
  }

  const confirmSubscription = async (listId: string) => {
    const params = parseNotificationCenterParams()
    if (!params) {
      return
    }

    setProcessingLists((prev) => ({ ...prev, [listId]: true }))

    try {
      // The contact is named by the link alone, so the write leaves their other fields as
      // they are
      const response = await subscribeToLists({
        workspace_id: params.wid,
        contact: { id: '', email: params.email, email_hmac: params.email_hmac },
        list_ids: [listId]
      })
      if (!response.success) {
        throw new Error('Subscription was not confirmed')
      }
    } catch (err) {
      console.error('Failed to confirm subscription:', err)
      setConfirmationResult({ success: false, messageKey: 'confirmSubscriptionFailed' })
      setProcessingLists((prev) => ({ ...prev, [listId]: false }))
      return
    }

    const active = await reloadAfterSubscribe(params, listId)

    setPendingConfirmListId(null)
    focusConfirmationResultRef.current = true
    setConfirmationResult(
      active
        ? { success: true, messageKey: 'confirmSubscriptionSuccess', listId }
        : { success: false, messageKey: 'confirmSubscriptionFailed' }
    )
    setProcessingLists((prev) => ({ ...prev, [listId]: false }))
  }

  // Records the contact's own tracking choice. Only the kinds in the update change.
  const saveTrackingConsent = async (
    update: { opens?: boolean; clicks?: boolean },
    source?: 'email_link'
  ): Promise<boolean> => {
    const params = parseNotificationCenterParams()
    if (!params || !tracking) {
      return false
    }
    const consent = (allowed: boolean): TrackingConsent => (allowed ? 'granted' : 'denied')

    const previous = tracking
    setTracking({
      ...tracking,
      ...(update.opens !== undefined ? { opens_tracked: update.opens } : {}),
      ...(update.clicks !== undefined ? { clicks_tracked: update.clicks } : {})
    })
    setSavingTracking(true)
    try {
      await updateContactPreferences({
        workspace_id: params.wid,
        email: params.email,
        email_hmac: params.email_hmac,
        ...(update.opens !== undefined ? { tracking_opens_consent: consent(update.opens) } : {}),
        ...(update.clicks !== undefined ? { tracking_clicks_consent: consent(update.clicks) } : {}),
        ...(source ? { consent_source: source } : {})
      })
      return true
    } catch (err) {
      console.error('Failed to save tracking consent:', err)
      setTracking(previous)
      return false
    } finally {
      setSavingTracking(false)
    }
  }

  const toggleTracking = async (kind: 'opens' | 'clicks', allowed: boolean) => {
    setConfirmationResult((prev) => (prev && prev.canResubscribe ? prev : null))
    const saved = await saveTrackingConsent({ [kind]: allowed })
    if (saved) {
      toast.success(t('trackingSaved'), {
        style: { backgroundColor: '#f0fdf4', borderLeft: '4px solid #22c55e', color: '#166534' },
        duration: 3000
      })
    } else {
      toast.error(t('trackingSaveFailed'))
    }
  }

  // Confirmed from the dialog the email's opt-out link opened: the dialog then shows
  // the new choice, which the contact can still change.
  const confirmTrackingOptout = async () => {
    setTrackingOptoutError(undefined)
    const saved = await saveTrackingConsent({ opens: false, clicks: false }, 'email_link')
    if (saved) {
      // The dialog then shows the new choice, unless the workspace tracks nothing
      setTrackingDialog(tracking && (tracking.opens_enabled || tracking.clicks_enabled) ? 'manage' : null)
      toast.success(t('trackingOptoutSuccess'), {
        style: { backgroundColor: '#f0fdf4', borderLeft: '4px solid #22c55e', color: '#166534' },
        duration: 3000
      })
    } else {
      setTrackingOptoutError(t('trackingSaveFailed'))
    }
  }

  if (loading) {
    return (
      <div className="min-h-screen flex flex-col items-center justify-center bg-white">
        <div className="p-6 max-w-sm mx-auto">
          <div className="text-center">
            <div className="text-xl font-medium text-black">{t('loading')}</div>
          </div>
        </div>
      </div>
    )
  }

  if (error) {
    return (
      <div className="min-h-screen flex flex-col items-center justify-center bg-white">
        <div className="p-6 max-w-sm mx-auto">
          <div className="text-center">
            <div className="text-xl font-medium text-red-500">{t('error')}</div>
            <p className="text-gray-700 mt-2">{error}</p>
          </div>
        </div>
      </div>
    )
  }

  if (isPreviewMode) {
    return (
      <div className="min-h-screen flex flex-col items-center justify-center bg-gradient-to-br from-blue-50 to-indigo-50">
        <div className="p-8 max-w-2xl mx-auto">
          <div className="bg-white rounded-lg shadow-xl p-8 border-2 border-indigo-200">
            <div className="text-center">
              <div className="text-5xl mb-4">👁️</div>
              <div className="text-3xl font-bold text-indigo-600 mb-4">Preview Mode</div>
              <p className="text-gray-700 text-lg mb-6">
                This is a preview of your email template's notification center links.
              </p>
              <div className="bg-indigo-50 border border-indigo-200 rounded-lg p-6 text-left">
                <p className="text-sm text-gray-700 mb-3">
                  <strong className="text-indigo-700">What you're seeing:</strong>
                </p>
                <ul className="text-sm text-gray-600 space-y-2 list-disc list-inside">
                  <li>This preview shows how subscription/unsubscribe links work</li>
                  <li>In production, real contacts will see their actual preferences</li>
                  <li>Links in live emails use secure authentication</li>
                </ul>
              </div>
              <div className="mt-6 pt-6 border-t border-gray-200">
                <p className="text-sm text-gray-500">
                  To test with real functionality, send yourself a test email from the template
                  editor.
                </p>
              </div>
            </div>
          </div>
        </div>
      </div>
    )
  }

  const websiteUrl = notificationData?.website_url || '#'

  // The preferences leave out private lists the contact isn't on, so for those the page
  // only knows the list's ID, which means nothing to them: the card then goes unnamed
  const pendingUnsubscribeList: List | undefined = pendingUnsubscribeListId
    ? (allLists.find((list) => list.id === pendingUnsubscribeListId) ?? {
        id: pendingUnsubscribeListId,
        name:
          notificationData?.message_recipient?.list_id === pendingUnsubscribeListId
            ? (notificationData.message_recipient.list_name ?? '')
            : ''
      })
    : undefined
  // The confirmation link is only offered for a list the page shows
  const pendingConfirmList: List | undefined = pendingConfirmListId
    ? allLists.find((list) => list.id === pendingConfirmListId)
    : undefined
  // A list a card asks about is shown in the card only, until the card goes: its row
  // below would ask the same question again, with a button of its own
  const shownLists = allLists.filter(
    (list) => list.id !== pendingConfirmList?.id && list.id !== pendingUnsubscribeList?.id
  )
  // Without a holder of the address, the page is the unsubscribe of one message alone
  const contact = notificationData?.contact

  return (
    <div className="min-h-screen flex flex-col bg-white">
      <Toaster />
      {/* Topbar with bottom border */}
      <div className="bg-white border-b border-gray-200 w-full">
        <div className="flex items-center h-16 px-4 max-w-[600px] mx-auto">
          <div className="flex-shrink-0 mr-4 md:mr-6">
            {notificationData?.logo_url ? (
              <a href={websiteUrl} target="_blank" rel="noopener noreferrer" title="Visit website">
                <img
                  src={notificationData.logo_url}
                  alt="Workspace Logo"
                  className="h-8 md:h-10 w-auto object-contain"
                />
              </a>
            ) : (
              <div className="w-8 md:w-10 h-8 md:h-10"></div> /* Empty space when no logo */
            )}
          </div>
          <div className="text-sm font-medium text-gray-800 flex-1 text-center">
            <a
              href={websiteUrl}
              target="_blank"
              rel="noopener noreferrer"
              className="hover:underline"
            >
              {t('emailSubscriptions')}
            </a>
          </div>
          {/* Language selector */}
          <div className="flex-shrink-0">
            <div className="relative" ref={languageMenuRef}>
              <button
                className="flex items-center focus:outline-none rounded-sm p-1 transition-all border border-gray-300 hover:bg-gray-50 cursor-pointer"
                onClick={() => setShowLanguageMenu(!showLanguageMenu)}
                onKeyDown={handleLanguageKeyDown}
                aria-label="Select language"
                aria-expanded={showLanguageMenu}
                aria-haspopup="true"
              >
                <img
                  src={languageIcon}
                  alt="Language"
                  className="h-6 w-6 opacity-70 hover:opacity-100 transition-opacity"
                />
              </button>

              {showLanguageMenu && (
                <div
                  className="absolute right-0 mt-2 py-2 w-32 bg-white rounded-md shadow-lg border border-gray-200 z-10"
                  role="menu"
                >
                  {Object.entries(languageNames).map(([code, name]) => (
                    <button
                      key={code}
                      className="block w-full text-left px-4 py-1 text-sm hover:bg-gray-100 cursor-pointer"
                      onClick={() => {
                        setLanguage(code as Language)
                        setShowLanguageMenu(false)
                        if (!isPreviewMode) {
                          savePreferences({ language: code })
                        }
                      }}
                      onKeyDown={(e) => handleLanguageOptionKeyDown(e, code)}
                      role="menuitem"
                      tabIndex={0}
                    >
                      {name}
                    </button>
                  ))}
                </div>
              )}
            </div>
          </div>
        </div>
      </div>

      {/* Main content */}
      <div className="flex-1 flex flex-col items-center p-4">
        <div className="w-full max-w-[600px]">
          {notificationData && (
            <>
              {contact ? (
                <div className="mb-6 mt-4">
                  <div className="text-md font-medium">
                    {t('welcome')} {contact.first_name || contact.email}
                  </div>
                </div>
              ) : (
                <div className="mt-4" />
              )}

              {/* Confirmation result */}
              {confirmationResult && (
                <div
                  ref={confirmationResultRef}
                  role={confirmationResult.success ? 'status' : 'alert'}
                  tabIndex={-1}
                  className={`mb-6 p-4 rounded-sm border ${
                    confirmationResult.success
                      ? 'bg-green-50 border-green-200 text-green-800'
                      : 'bg-red-50 border-red-200 text-red-800'
                  }`}
                >
                  <div className="font-medium">
                    {confirmationResult.success ? t('successHeader') : t('errorHeader')}
                  </div>
                  <div className="mt-1 text-sm">
                    {t(
                      confirmationResult.messageKey,
                      confirmationResult.listName
                        ? { listName: confirmationResult.listName }
                        : undefined
                    )}
                  </div>
                  {confirmationResult.success &&
                    confirmationResult.canResubscribe &&
                    confirmationResult.listId && (
                      <div
                        className="mt-3 flex flex-wrap items-center gap-2 text-sm"
                        data-testid="undo-unsubscribe"
                      >
                        <span>{t('clickedByMistake')}</span>
                        <Button
                          variant="outline"
                          size="sm"
                          onClick={() =>
                            resubscribe(confirmationResult.listId!, {
                              fromBanner: true,
                              listName: confirmationResult.listName
                            })
                          }
                          disabled={processingLists[confirmationResult.listId]}
                          className="cursor-pointer bg-white border-green-600 text-green-800 hover:bg-green-100"
                        >
                          {processingLists[confirmationResult.listId]
                            ? t('processing')
                            : t('resubscribe')}
                        </Button>
                      </div>
                    )}
                </div>
              )}

              {/* Unsubscribe confirmation: the email's unsubscribe link, or the
                  List-Unsubscribe header link opened in a browser */}
              {pendingUnsubscribeList && (
                <ConfirmCard
                  listName={pendingUnsubscribeList.name}
                  prompt={t('confirmUnsubscribePrompt')}
                  buttonLabel={t('unsubscribe')}
                  processingLabel={t('processing')}
                  processing={processingLists[pendingUnsubscribeList.id] ?? false}
                  tone="danger"
                  testId="confirm-unsubscribe"
                  onConfirm={() => confirmUnsubscribe(pendingUnsubscribeList.id)}
                />
              )}

              {/* Subscription confirmation: the double opt-in link */}
              {pendingConfirmList && (
                <ConfirmCard
                  listName={pendingConfirmList.name}
                  prompt={t('confirmSubscriptionPrompt')}
                  buttonLabel={t('confirmSubscriptionButton')}
                  processingLabel={t('processing')}
                  processing={processingLists[pendingConfirmList.id] ?? false}
                  tone="primary"
                  testId="confirm-subscription"
                  onConfirm={() => confirmSubscription(pendingConfirmList.id)}
                />
              )}

              {/* All Lists section with toggles - showing both public and private lists */}
              {contact && shownLists.length > 0 && (
                <div className="mb-6">
                  <div className="space-y-3">
                    {shownLists.map((list) => {
                      const isSubscribed = subscriptions[list.id] || false
                      const isActive = list.status === 'active'
                      const isPublic =
                        notificationData?.public_lists?.some((l) => l.id === list.id) ?? false
                      const hasUndoToken = Boolean(resubscribeTokens[list.id])
                      // The workspace decides who joins a private list: a contact can only
                      // leave one, except to undo an unsubscribe made during this session.
                      const canToggle =
                        list.status !== 'bounced' &&
                        list.status !== 'complained' &&
                        (isPublic || isSubscribed || hasUndoToken)

                      return (
                        <div
                          key={list.id}
                          data-list-id={list.id}
                          className={`p-4 border border-gray-300 rounded-sm ${
                            isActive ? 'bg-white' : 'bg-gray-50'
                          }`}
                        >
                          <div className="flex items-center justify-between">
                            <div className="flex-1">
                              <div className="font-medium">
                                {list.name}
                                {list.status &&
                                  list.status !== 'active' &&
                                  list.status !== 'unsubscribed' && (
                                    <span className="ml-2 text-xs px-2 py-1 bg-gray-200 text-gray-700 rounded-full">
                                      {list.status}
                                    </span>
                                  )}
                              </div>
                              {list.description && (
                                <p className="text-sm text-gray-600 mt-1">{list.description}</p>
                              )}
                            </div>
                            <div className="ml-4">
                              <Button
                                variant="outline"
                                onClick={() =>
                                  isSubscribed
                                    ? unsubscribe(list.id)
                                    : hasUndoToken
                                    ? resubscribe(list.id, {
                                        fromBanner: false,
                                        listName: list.name
                                      })
                                    : subscribe(list.id)
                                }
                                size="sm"
                                disabled={processingLists[list.id] || !canToggle}
                                className={`cursor-pointer ${
                                  !canToggle
                                    ? 'border-gray-300 text-gray-400 cursor-not-allowed'
                                    : isSubscribed
                                    ? 'border-red-500 text-red-500 hover:bg-red-50'
                                    : 'border-blue-500 text-blue-500 hover:bg-blue-50'
                                }`}
                              >
                                {processingLists[list.id]
                                  ? t('processing')
                                  : !canToggle
                                  ? list.status === 'unsubscribed'
                                    ? t('unsubscribedStatus')
                                    : list.status
                                  : isSubscribed
                                  ? t('unsubscribe')
                                  : !isPublic && hasUndoToken
                                  ? t('resubscribe')
                                  : t('subscribe')}
                              </Button>
                            </div>
                          </div>
                        </div>
                      )
                    })}
                  </div>
                </div>
              )}

              {/* Empty state when no lists */}
              {contact && allLists.length === 0 && (
                <p className="text-center text-gray-500 py-4">{t('noSubscriptions')}</p>
              )}

              {/* Email tracking: one line, the choice itself in a dialog */}
              {tracking && (tracking.opens_enabled || tracking.clicks_enabled) && (
                <p className="mt-8 text-center text-xs text-gray-500" data-testid="email-tracking">
                  {t(trackingStatusKey(tracking))}
                  {' · '}
                  <button
                    type="button"
                    className="cursor-pointer underline hover:text-gray-700"
                    onClick={() => setTrackingDialog('manage')}
                  >
                    {t('trackingChange')}
                  </button>
                </p>
              )}
              {tracking && trackingDialog && (
                <TrackingDialog
                  mode={trackingDialog}
                  tracking={tracking}
                  saving={savingTracking}
                  optoutError={trackingOptoutError}
                  t={t}
                  onToggle={toggleTracking}
                  onConfirmOptout={confirmTrackingOptout}
                  onClose={closeTrackingDialog}
                />
              )}
            </>
          )}
        </div>
      </div>

      {/* Footer */}
      <div className="border-t border-gray-200 py-4 text-center text-sm text-gray-500">
        <a
          href={websiteUrl}
          target="_blank"
          rel="noopener noreferrer"
          className="hover:text-gray-700 hover:underline"
        >
          {t('visitWebsite')}
        </a>
      </div>
    </div>
  )
}

export default App
