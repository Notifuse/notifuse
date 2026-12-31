package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/cache"
	"github.com/Notifuse/notifuse/pkg/disposable_emails"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/google/uuid"
)

type ListService struct {
	// engagement records what the contact does themselves (data retention); nil records nothing.
	engagement         *EngagementRecorder
	repo               domain.ListRepository
	workspaceRepo      domain.WorkspaceRepository
	contactListRepo    domain.ContactListRepository
	contactRepo        domain.ContactRepository
	messageHistoryRepo domain.MessageHistoryRepository
	authService        domain.AuthService
	emailService       domain.EmailServiceInterface
	logger             logger.Logger
	apiEndpoint        string
	blogCache          cache.Cache
	// botProtection checks the token of an anonymous public sign-up; nil checks nothing.
	botProtection botProtectionVerifier
	// directSender takes the confirmation emails; nil sends them within the call.
	directSender domain.DirectSender
	// subscriptions writes what the contacts want of the lists; nil writes it as before.
	subscriptions domain.SendSubscriptions
}

// SetDirectSender makes the confirmation emails go through the sending engine.
func (s *ListService) SetDirectSender(sender domain.DirectSender) { s.directSender = sender }

// SetSendSubscriptions makes the sending engine write what the contacts want of the lists.
func (s *ListService) SetSendSubscriptions(subscriptions domain.SendSubscriptions) {
	s.subscriptions = subscriptions
}

// botProtectionVerifier checks a public sign-up's Cloudflare Turnstile token against the
// workspace's selected integration (TurnstileService).
type botProtectionVerifier interface {
	Verify(ctx context.Context, ws *domain.Workspace, token, remoteIP string) error
}

func NewListService(repo domain.ListRepository, workspaceRepo domain.WorkspaceRepository, contactListRepo domain.ContactListRepository, contactRepo domain.ContactRepository, messageHistoryRepo domain.MessageHistoryRepository, authService domain.AuthService, emailService domain.EmailServiceInterface, logger logger.Logger, apiEndpoint string, blogCache cache.Cache) *ListService {
	return &ListService{
		repo:               repo,
		workspaceRepo:      workspaceRepo,
		contactListRepo:    contactListRepo,
		contactRepo:        contactRepo,
		messageHistoryRepo: messageHistoryRepo,
		authService:        authService,
		emailService:       emailService,
		logger:             logger,
		apiEndpoint:        apiEndpoint,
		blogCache:          blogCache,
	}
}

func (s *ListService) CreateList(ctx context.Context, workspaceID string, list *domain.List) error {
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing lists
	if !userWorkspace.HasPermission(domain.PermissionResourceLists, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceLists,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to lists required",
		)
	}

	now := time.Now().UTC()
	list.CreatedAt = now
	list.UpdatedAt = now

	if err := list.Validate(); err != nil {
		return fmt.Errorf("invalid list: %w", err)
	}

	if err := s.repo.CreateList(ctx, workspaceID, list); err != nil {
		// A taken id is a refusal the caller fixes, not a failure, so it is not logged as one.
		var exists *domain.ErrListExists
		if errors.As(err, &exists) {
			return fmt.Errorf("failed to create list: %w", err)
		}
		s.logger.WithField("list_id", list.ID).Error(fmt.Sprintf("Failed to create list: %v", err))
		return fmt.Errorf("failed to create list: %w", err)
	}

	// Clear blog cache since public lists may be displayed on blog pages
	s.blogCache.Clear()

	return nil
}

func (s *ListService) GetListByID(ctx context.Context, workspaceID string, id string) (*domain.List, error) {
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading lists
	if !userWorkspace.HasPermission(domain.PermissionResourceLists, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceLists,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to lists required",
		)
	}

	list, err := s.repo.GetListByID(ctx, workspaceID, id)
	if err != nil {
		if _, ok := err.(*domain.ErrListNotFound); ok {
			return nil, err
		}
		s.logger.WithField("list_id", id).Error(fmt.Sprintf("Failed to get list: %v", err))
		return nil, fmt.Errorf("failed to get list: %w", err)
	}

	return list, nil
}

func (s *ListService) GetLists(ctx context.Context, workspaceID string, withCounts bool) ([]*domain.List, error) {
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading lists
	if !userWorkspace.HasPermission(domain.PermissionResourceLists, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceLists,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to lists required",
		)
	}

	lists, err := s.repo.GetLists(ctx, workspaceID)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to get lists: %v", err))
		return nil, fmt.Errorf("failed to get lists: %w", err)
	}

	if withCounts {
		counts, err := s.repo.CountActiveContactsByList(ctx, workspaceID)
		if err != nil {
			s.logger.Error(fmt.Sprintf("Failed to count list subscribers: %v", err))
			return nil, fmt.Errorf("failed to count list subscribers: %w", err)
		}
		for _, list := range lists {
			n := counts[list.ID]
			list.ActiveCount = &n
		}
	}

	return lists, nil
}

func (s *ListService) UpdateList(ctx context.Context, workspaceID string, list *domain.List) error {
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing lists
	if !userWorkspace.HasPermission(domain.PermissionResourceLists, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceLists,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to lists required",
		)
	}

	list.UpdatedAt = time.Now().UTC()

	if err := list.Validate(); err != nil {
		return fmt.Errorf("invalid list: %w", err)
	}

	if err := s.repo.UpdateList(ctx, workspaceID, list); err != nil {
		s.logger.WithField("list_id", list.ID).Error(fmt.Sprintf("Failed to update list: %v", err))
		return fmt.Errorf("failed to update list: %w", err)
	}

	// Clear blog cache since public lists may be displayed on blog pages
	s.blogCache.Clear()

	return nil
}

func (s *ListService) DeleteList(ctx context.Context, workspaceID string, id string) error {
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing lists
	if !userWorkspace.HasPermission(domain.PermissionResourceLists, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceLists,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to lists required",
		)
	}

	if err := s.repo.DeleteList(ctx, workspaceID, id); err != nil {
		// Live automations use the list: a refusal, not a failure, so it is not logged as one.
		var inUse *domain.ErrListInUse
		if errors.As(err, &inUse) {
			// Write access to lists does not let the caller see automations, so only one who
			// may read them is told which: anyone else is told how many.
			if !userWorkspace.HasPermission(domain.PermissionResourceAutomations, domain.PermissionTypeRead) {
				err = inUse.WithoutAutomations()
			}
			return fmt.Errorf("failed to delete list: %w", err)
		}
		s.logger.WithField("list_id", id).Error(fmt.Sprintf("Failed to delete list: %v", err))
		return fmt.Errorf("failed to delete list: %w", err)
	}

	// Clear blog cache since public lists may be displayed on blog pages
	s.blogCache.Clear()

	return nil
}

func (s *ListService) GetListStats(ctx context.Context, workspaceID string, id string) (*domain.ListStats, error) {
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading lists
	if !userWorkspace.HasPermission(domain.PermissionResourceLists, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceLists,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to lists required",
		)
	}

	stats, err := s.repo.GetListStats(ctx, workspaceID, id)
	if err != nil {
		return nil, fmt.Errorf("failed to get list stats: %w", err)
	}

	return stats, nil
}

// SubscribeToLists satisfies domain.ListService for the callers that only need to
// know whether the subscription succeeded — the notification center, workspace
// onboarding and the demo seeder all discard the memberships.
func (s *ListService) SubscribeToLists(ctx context.Context, payload *domain.SubscribeToListsRequest, hasBearerToken bool) error {
	_, err := s.SubscribeToListsWithResults(ctx, payload, hasBearerToken)
	return err
}

// membershipResult copies a membership row for the subscribe response. A copy
// because the rows reported come from two places — the struct just written and the
// row read before it — and neither should be aliased into a slice that outlives the
// loop iteration. list_name is filled from the list being processed: contact_lists
// has no name column, so a stored row read by (email, list_id) carries none.
func membershipResult(contactList *domain.ContactList, listName string) *domain.ContactList {
	result := *contactList
	result.ListName = listName
	return &result
}

// subscriptionAction is what a subscribe does on one list, decided from the contact's
// membership before anything is written.
type subscriptionAction int

const (
	// subscriptionKeep writes nothing and sends nothing: the membership is reported as
	// it is stored.
	subscriptionKeep subscriptionAction = iota
	// subscriptionAdd writes the membership (AddContactToList).
	subscriptionAdd
	// subscriptionResubscribe takes the membership out of an unsubscribe
	// (ResubscribeContactToList).
	subscriptionResubscribe
	// subscriptionResendConfirmation writes nothing and sends the confirmation email.
	subscriptionResendConfirmation
)

// subscriptionStep is the outcome a subscribe will have on one list.
type subscriptionStep struct {
	list     *domain.List
	existing *domain.ContactList
	action   subscriptionAction
}

// refused reports a list the contact opted out of and the request leaves as it is: an
// unsubscribe the request may not override, a bounce or a complaint.
func (step subscriptionStep) refused() bool {
	return step.action == subscriptionKeep && step.existing != nil &&
		domain.IsOptOutContactListStatus(step.existing.Status)
}

// confirms reports whether the contact can only have followed the link of a double opt-in, or could
// have: the list awaits it, or sends it to someone who left.
func (step subscriptionStep) confirms() bool {
	if step.existing == nil {
		return false
	}
	return step.existing.Status == domain.ContactListStatusPending ||
		step.existing.Status == domain.ContactListStatusUnsubscribed && step.list.DoubleOptInTemplate != nil
}

// doubleOptInResendCooldown is how long an anonymous resubmission waits before the
// confirmation email of a list is sent again to the same address.
const doubleOptInResendCooldown = 10 * time.Minute

// uniqueListIDs returns ids without repeats, in the order of first appearance.
func uniqueListIDs(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	unique := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	return unique
}

// recentConfirmationTemplates returns the confirmation templates that steps would resend and
// that already went to the address within doubleOptInResendCooldown. It reads once per
// template, before anything is sent: a read inside the send loop would find the email sent
// for the first of two lists sharing a template and hold back the second list's, whose link
// subscribes to that list. A failed read holds nothing back.
func (s *ListService) recentConfirmationTemplates(ctx context.Context, workspaceID, email string, steps []subscriptionStep) map[string]bool {
	recent := make(map[string]bool)
	since := time.Now().UTC().Add(-doubleOptInResendCooldown)
	for _, step := range steps {
		if step.action != subscriptionResendConfirmation || step.list.DoubleOptInTemplate == nil {
			continue
		}
		templateID := step.list.DoubleOptInTemplate.ID
		if _, read := recent[templateID]; read {
			continue
		}
		sent, err := s.messageHistoryRepo.HasRecentForTemplate(ctx, workspaceID, email, templateID, since)
		if err != nil {
			s.logger.WithFields(map[string]interface{}{
				"workspace_id": workspaceID,
				"template_id":  templateID,
				"error":        err.Error(),
			}).Warn("Failed to read recent confirmation emails, sending the confirmation")
			sent = false
		}
		recent[templateID] = sent
	}
	return recent
}

// sendDirectConfirmation gives the confirmation email of a list to the sending engine. In demo
// mode or without an integration to send it, the subscription stays pending with no email.
func (s *ListService) sendDirectConfirmation(ctx context.Context, workspaceID, contactRef string, list *domain.List) error {
	contact, err := s.subscribedContact(ctx, workspaceID, contactRef)
	if err != nil {
		return fmt.Errorf("failed to get contact: %w", err)
	}
	_, err = s.directSender.Send(ctx, domain.DirectSend{
		WorkspaceID: workspaceID, Source: domain.SendSourceDoubleOptin, Contact: contact, TemplateID: list.DoubleOptInTemplate.ID, ListID: list.ID,
	})
	if errors.Is(err, domain.ErrSendingDemo) || errors.Is(err, domain.ErrSendingNoProvider) {
		return nil
	}
	return err
}

// designatedContact returns the contact a request names by its id or, without an id, by its
// external_id. An id that designates nobody is an error, whatever else the request gives;
// an external_id nobody has designates nobody, and the contact is then looked up, or
// created, by its email.
func (s *ListService) designatedContact(ctx context.Context, workspaceID string, contact *domain.Contact) (*domain.Contact, error) {
	if contact.ID != "" {
		found, err := s.contactRepo.GetContactByID(ctx, workspaceID, contact.ID)
		if err != nil {
			if errors.Is(err, domain.ErrContactNotFound) {
				return nil, domain.ErrContactNotFound
			}
			return nil, fmt.Errorf("failed to get contact: %w", err)
		}
		return found, nil
	}
	if !contact.HasExternalID() {
		return nil, nil
	}
	found, err := s.contactRepo.GetContactByExternalID(ctx, workspaceID, contact.ExternalID.String)
	if err != nil {
		if errors.Is(err, domain.ErrContactNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get contact: %w", err)
	}
	return found, nil
}

// checkDesignation tells whether the identifiers of a request designate the one contact
// designatedID, found by its id or, without one, by its external_id, as ResolveContactUpsert
// decides: the email and the external_id it gives designate that contact or nobody.
func (s *ListService) checkDesignation(ctx context.Context, workspaceID string, given *domain.Contact, designatedID string) error {
	l := domain.ContactUpsertLookup{ID: given.ID, Email: domain.NormalizeEmail(given.Email)}
	if given.ID != "" {
		l.ByID = designatedID
	}
	if given.HasExternalID() {
		l.ExternalID = given.ExternalID.String
		if given.ID == "" {
			l.ByExternalID = designatedID
		} else {
			holder, err := s.contactRepo.GetContactByExternalID(ctx, workspaceID, l.ExternalID)
			if err != nil && !errors.Is(err, domain.ErrContactNotFound) {
				return fmt.Errorf("failed to get contact: %w", err)
			}
			if holder != nil {
				l.ByExternalID = holder.ID
			}
		}
	}
	if l.Email != "" {
		holder, err := s.contactRepo.GetContactByEmail(ctx, workspaceID, l.Email)
		if err != nil && !errors.Is(err, domain.ErrContactNotFound) {
			return fmt.Errorf("failed to get contact: %w", err)
		}
		if holder != nil {
			l.ByEmail = holder.ID
		}
	}
	_, err := domain.ResolveContactUpsert(l, true)
	return err
}

// subscribedContact reads the contact a reference designates: by its id, or by the email it
// holds.
func (s *ListService) subscribedContact(ctx context.Context, workspaceID, contactRef string) (*domain.Contact, error) {
	if domain.IsContactID(contactRef) {
		return s.contactRepo.GetContactByID(ctx, workspaceID, contactRef)
	}
	return s.contactRepo.GetContactByEmail(ctx, workspaceID, contactRef)
}

// contactListContact is the reference of the contact a row belongs to: its id, or its email
// for a row that carries an address alone.
func contactListContact(row *domain.ContactList) string {
	if row.ContactID != "" {
		return row.ContactID
	}
	return row.Email
}

// readMembership reads the contact's row on a list, nil when there is none. A contact
// removed from the list is read too: the removal ends their membership, not the opt-out,
// bounce or complaint on their row, which planSubscription must still see.
func (s *ListService) readMembership(ctx context.Context, workspaceID, email, listID string) (*domain.ContactList, error) {
	existingCL, err := s.contactListRepo.GetContactListIncludingRemoved(ctx, workspaceID, email, listID)
	if err != nil {
		if _, ok := err.(*domain.ErrContactListNotFound); ok {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to check existing subscription: %w", err)
	}
	return s.openMembership(existingCL), nil
}

// openMembership reads a bounce or a complaint left on a list as the subscription it was written over: the
// sending engine keeps on the address what blocks it, and only an unsubscribe closes a list.
func (s *ListService) openMembership(row *domain.ContactList) *domain.ContactList {
	if s.subscriptions == nil || row == nil || row.Status != domain.ContactListStatusBounced && row.Status != domain.ContactListStatusComplained {
		return row
	}
	open := *row
	open.Status = domain.ContactListStatusActive
	return &open
}

// planSubscription decides what the subscribe does on a list from the contact's row there
// (nil when there is none), writing nothing.
func planSubscription(payload *domain.SubscribeToListsRequest, list *domain.List, existingCL *domain.ContactList, isAuthenticated, hasBearerToken bool) (subscriptionStep, error) {
	step := subscriptionStep{list: list, action: subscriptionAdd}

	// Removed while active or pending: not on the list, and nothing on the row to keep,
	// so this is a new subscription
	if existingCL != nil && existingCL.DeletedAt != nil &&
		(existingCL.Status == domain.ContactListStatusActive || existingCL.Status == domain.ContactListStatusPending) {
		existingCL = nil
	}
	step.existing = existingCL

	// The workspace decides who is on a private list. A link's signature lets its contact
	// confirm a double opt-in the workspace started, but never join a private list,
	// nor rejoin one they left.
	if !list.IsPublic && !hasBearerToken &&
		(existingCL == nil || existingCL.Status == domain.ContactListStatusUnsubscribed) {
		return step, fmt.Errorf("list is not public")
	}

	if existingCL == nil {
		return step, nil
	}
	switch existingCL.Status {
	case domain.ContactListStatusActive:
		// Idempotent no-op — already subscribed. Still reported: "already
		// active" is the outcome of this subscribe, and a caller that only
		// saw success would have no way to tell it apart from a new one.
		step.action = subscriptionKeep
	case domain.ContactListStatusPending:
		if !isAuthenticated {
			// Anonymous re-submit of the subscribe form:
			// skip DB write and resend DOI email.
			step.action = subscriptionResendConfirmation
		}
		// Authenticated request (valid email_hmac) is the confirmation-link click:
		// the write transitions Pending → Active and the DOI email logic is NOT
		// re-triggered.
	case domain.ContactListStatusBounced, domain.ContactListStatusComplained:
		// Hard block — do not send email to bounced/complained addresses.
		// Reported too, so the refusal is visible rather than silent: this
		// is the one path where a "successful" subscribe leaves the contact
		// permanently unmailable on that list.
		step.action = subscriptionKeep
	case domain.ContactListStatusUnsubscribed:
		switch {
		case hasBearerToken && !payload.Resubscribe:
			// The workspace's own call does not override the contact's
			// unsubscribe: reported as it is, nothing written, no email.
			step.action = subscriptionKeep
		case !hasBearerToken && !isAuthenticated:
			// An anonymous form post can carry anyone's address, so it never
			// writes over an unsubscribe: not even pending, which a later API
			// call or automation would turn active. When the list can send its
			// confirmation, the contact gets it, and its signed link brings
			// them back; otherwise nothing happens.
			if list.DoubleOptInTemplate == nil {
				step.action = subscriptionKeep
			} else {
				step.action = subscriptionResendConfirmation
			}
		default:
			// The explicit flag, or a signed request: the contact's own link
			// (notification center, confirmation email) proves the mailbox, as a
			// double opt-in click does.
			step.action = subscriptionResubscribe
		}
	}
	return step, nil
}

// SubscribeToListsWithResults subscribes a contact to lists and reports the
// membership each request left behind.
//
// The resulting status is the part a caller cannot predict: a list in double
// opt-in lands an unauthenticated subscriber on 'pending', a contact who had
// unsubscribed stays unsubscribed unless the request says so, and a bounced or
// complained address is refused outright, all even once the contact was removed
// from the list. A caller told only that the request succeeded cannot tell any of
// those apart from a contact who is now reachable.
//
// Nothing re-subscribes a contact who unsubscribed implicitly. A bearer-token call
// does it only with payload.Resubscribe, which sets the row active with no double
// opt-in and is recorded in the audit log (AuditResubscribedListIDs). A signed
// request (a valid email_hmac: the notification center or the confirmation link) is
// the contact's own and sets the row active. An anonymous form post leaves the row
// unsubscribed; when the list has a confirmation template it sends the confirmation,
// whose signed link then brings the contact back.
//
// Every requested list gets exactly one entry, including the paths that write
// nothing — being already active, or bounced, is an outcome the caller has to be
// able to read.
//
// request can come from 3 different sources:
// 1. API
// 2. Frontend (authenticated with email and email_hmac)
// 3. Frontend (unauthenticated with email)
func (s *ListService) SubscribeToListsWithResults(ctx context.Context, payload *domain.SubscribeToListsRequest, hasBearerToken bool) ([]*domain.ContactList, error) {
	var err error

	// Lists a bearer-token caller re-subscribed the contact to with the resubscribe
	// flag, for the audit entry. The record is read now: ctx is replaced below.
	audit := domain.AuditFromContext(ctx)
	var resubscribedListIDs []string
	defer func() {
		if len(resubscribedListIDs) > 0 {
			audit.AddMetadata(domain.AuditResubscribedListIDs, resubscribedListIDs)
			audit.NameContact(payload.Contact.ID, payload.Contact.Email)
		}
	}()

	// fail silently if the email is disposable
	if disposable_emails.IsDisposableEmail(domain.EmailDomain(payload.Contact.Email)) {
		// Silently dropped, so there is no membership to report — an empty slice
		// rather than a nil one, so the response shape does not change with it.
		return []*domain.ContactList{}, nil
	}

	// A list named twice is one list: one membership, one confirmation email.
	payload.ListIDs = uniqueListIDs(payload.ListIDs)

	workspace, err := s.workspaceRepo.GetByID(ctx, payload.WorkspaceID)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to get workspace: %v", err))
		return nil, fmt.Errorf("failed to get workspace: %w", err)
	}

	isAuthenticated := false

	var userWorkspace *domain.UserWorkspace

	if hasBearerToken {
		var user *domain.User
		ctx, user, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspace.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to authenticate user: %w", err)
		}

		// Check permission for writing lists
		if !userWorkspace.HasPermission(domain.PermissionResourceLists, domain.PermissionTypeWrite) {
			return nil, domain.NewPermissionError(
				domain.PermissionResourceLists,
				domain.PermissionTypeWrite,
				"Insufficient permissions: write access to lists required",
			)
		}

		isAuthenticated = true

		// An authenticated caller's tracking consent is recorded with its own
		// source and date when it gives them.
		payload.Contact.DefaultTrackingConsentSource(domain.TrackingConsentSourceForUser(user))
	} else {
		// A public form or a signed link: the server labels the consent change and
		// dates it now, so the caller can neither name another source nor backdate it.
		payload.Contact.ImposeTrackingConsentSource(domain.TrackingConsentSourceSubscribeForm)
	}

	// Rights first: only an API token that may write contacts designates a contact by its
	// id or its external_id, and so can change its email. Everyone else (the form, a signed
	// link, a token without that right) designates it by its email alone: their id and
	// external_id are dropped before anything is looked up, so they never learn whether
	// one exists, and never take another contact's external_id first.
	canDesignate := hasBearerToken && userWorkspace != nil &&
		userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeWrite)
	if !canDesignate {
		payload.Contact.ID = ""
		payload.Contact.ExternalID = nil
		if payload.Contact.Email == "" {
			return nil, domain.ErrContactEmailRequired
		}
	}

	if !hasBearerToken && payload.Contact.EmailHMAC != "" {

		secretKey := workspace.Settings.SecretKey
		if !domain.VerifyEmailHMAC(payload.Contact.Email, payload.Contact.EmailHMAC, secretKey) {
			return nil, fmt.Errorf("invalid email verification")
		}

		isAuthenticated = true
	}

	// An anonymous sign-up (no bearer token, no signature) passes the workspace's bot
	// protection before anything about the contact is read or written.
	if !hasBearerToken && payload.Contact.EmailHMAC == "" && s.botProtection != nil {
		if err := s.botProtection.Verify(ctx, workspace, payload.BotProtectionToken, payload.RemoteIP); err != nil {
			return nil, err
		}
	}

	// get the lists
	lists, err := s.repo.GetLists(ctx, workspace.ID)
	if err != nil {
		s.logger.WithField("list_ids", payload.ListIDs).Error(fmt.Sprintf("Failed to get lists: %v", err))
		return nil, fmt.Errorf("failed to get lists: %w", err)
	}

	// Every requested list must exist before anything is written, so a request naming a
	// missing list fails whole instead of after subscribing (or re-subscribing) the
	// contact to the lists before it.
	requested := make([]*domain.List, 0, len(payload.ListIDs))
	for _, listID := range payload.ListIDs {
		var list *domain.List
		for _, l := range lists {
			if l.ID == listID {
				list = l
				break
			}
		}
		if list == nil {
			s.logger.WithField("list_id", listID).Error("List not found")
			// Typed, so the handler can answer 404 and name the list. A Zap or a
			// script outliving the list it points at is the ordinary way here, and
			// an untyped error made that an unexplained 500.
			return nil, &domain.ErrListNotFound{Message: fmt.Sprintf("list %s not found", listID)}
		}
		requested = append(requested, list)
	}

	// reject if a list is not public and the request is not authenticated
	// (authenticated = bearer token OR valid HMAC from notification center), before
	// anything is written
	for _, list := range requested {
		if !list.IsPublic && !isAuthenticated {
			return nil, fmt.Errorf("list is not public")
		}
	}

	// contactRef designates the contact whose rows are read and written: its id once it is
	// known, the email of the request until then (the contact that holds it, if any).
	contactRef := payload.Contact.Email
	// designated: the request names an existing contact by its id or external_id. Its
	// rows are read by its id, whatever email the request gives it.
	designated := false
	if canDesignate {
		// An id that is not a UUID is no contact's: the request validation left it for here.
		if payload.Contact.ID != "" && !domain.IsContactID(strings.ToLower(strings.TrimSpace(payload.Contact.ID))) {
			return nil, domain.ErrContactIDNotUUID
		}
		contact, err := s.designatedContact(ctx, workspace.ID, &payload.Contact)
		if err != nil {
			return nil, err
		}
		if contact != nil {
			contactRef, designated = contact.Reference(), true
		} else if payload.Contact.Email == "" {
			return nil, domain.ErrContactEmailRequired
		}
	}

	// if the contact is not authenticated we only allow inserting the contact to avoid public frontend injections
	canUpsert := true
	if !isAuthenticated {
		// check if the contact already exists
		if existingContact, _ := s.contactRepo.GetContactByEmail(ctx, workspace.ID, payload.Contact.Email); existingContact != nil {
			canUpsert = false
			contactRef = existingContact.Reference()
		}
	}

	// Each list's outcome is decided before anything is written, so that a request
	// refused on every list it names writes nothing, not even the contact.
	memberships := make([]*domain.ContactList, len(requested))
	// The lists where the contact has no row: the ones an insert of the address can
	// change, by restoring an opt-out it left when it was deleted (restore_contact_opt_outs)
	noRow := make([]bool, len(requested))
	var noRowIDs []string
	for i, list := range requested {
		if memberships[i], err = s.readMembership(ctx, workspace.ID, contactRef, list.ID); err != nil {
			return nil, err
		}
		if memberships[i] == nil {
			noRow[i] = true
			noRowIDs = append(noRowIDs, list.ID)
		}
	}
	// A deleted contact coming back gets their opt-outs back on insert, so they are
	// planned from those rather than as new, and a refusal inserts nothing. A designated
	// contact exists already: nothing is inserted, and its plan is made again after the
	// upsert, which can give it the opt-outs left at the address it takes.
	if canUpsert && !designated && len(noRowIDs) > 0 {
		restored, err := s.contactListRepo.GetOptOutsRestoredOnInsert(ctx, workspace.ID, payload.Contact.Email, noRowIDs)
		if err != nil {
			return nil, err
		}
		for _, row := range restored {
			if s.subscriptions != nil && row.Status != domain.ContactListStatusUnsubscribed {
				continue // the engine puts nobody on a list for a bounce
			}
			for i, list := range requested {
				if noRow[i] && list.ID == row.ListID {
					memberships[i] = row
				}
			}
		}
	}
	steps := make([]subscriptionStep, len(requested))
	refused := len(requested) > 0
	for i, list := range requested {
		if steps[i], err = planSubscription(payload, list, memberships[i], isAuthenticated, hasBearerToken); err != nil {
			return nil, err
		}
		if !steps[i].refused() {
			refused = false
		}
	}

	// A request refused on every list writes no contact, but its identifiers are answered as
	// the upsert would have answered them: identifiers of different contacts are a conflict.
	if designated && refused {
		if err := s.checkDesignation(ctx, workspace.ID, &payload.Contact, contactRef); err != nil {
			return nil, err
		}
	}

	if canUpsert && !refused {
		// upsert the contact. Only an API token that may write contacts designates one
		// by its id or external_id, and so can change its email: the form, a signed
		// link and a token without that right designate it by its email alone.
		var upsertOptions []domain.ContactUpsertOption
		if !canDesignate {
			upsertOptions = append(upsertOptions, domain.ContactUpsertEmailOnly())
		}
		if _, err := s.contactRepo.UpsertContact(ctx, workspace.ID, &payload.Contact, upsertOptions...); err != nil {
			s.logger.WithField("email", payload.Contact.Email).Error(fmt.Sprintf("Failed to upsert contact: %v", err))
			return nil, fmt.Errorf("failed to upsert contact: %w", err)
		}
		// The upsert returned the contact it wrote: from here its rows go by its id,
		// whoever holds the email of the request an instant later.
		contactRef = payload.Contact.Reference()
		// A list with no row before the upsert may have one now: this insert, or a
		// concurrent subscribe's, restored an opt-out. Its plan is made again from what
		// is stored. So is every plan of a designated contact: the upsert may have
		// changed its email, and the opt-outs left at the new address are now its own.
		for i, list := range requested {
			if !noRow[i] && !designated {
				continue
			}
			existingCL, err := s.readMembership(ctx, workspace.ID, contactRef, list.ID)
			if err != nil {
				return nil, err
			}
			if steps[i], err = planSubscription(payload, list, existingCL, isAuthenticated, hasBearerToken); err != nil {
				return nil, err
			}
		}
	}

	// One entry per requested list, in the order they were asked for.
	results := make([]*domain.ContactList, 0, len(payload.ListIDs))

	// The contact's own subscription (no bearer token: the form, the notification center,
	// the confirmation link) counts for the engagement clock when it leaves them active.
	// A pending row is not engagement, its confirmation is; the workspace's own calls never
	// are.
	contactSubscribed := func(written *domain.ContactList) {
		if !hasBearerToken && written.Status == domain.ContactListStatusActive {
			s.engagement.Touch(ctx, workspace.ID, contactListContact(written), time.Now())
		}
	}

	// An anonymous resubmission resends the confirmation at most once per cooldown.
	recentConfirmations := s.recentConfirmationTemplates(ctx, workspace.ID, payload.Contact.Email, steps)

	for _, step := range steps {
		list := step.list
		listID := list.ID
		existingCL := step.existing

		subscribeAgain := func(confirmed bool) (domain.SendSubscribed, error) {
			done, err := s.subscriptions.Subscribe(ctx, workspace.ID, domain.SendSubscribe{
				Contact: contactRef, ListID: listID, Confirmed: confirmed, MembersOnly: !list.IsPublic && !hasBearerToken,
			})
			if errors.Is(err, domain.ErrNotOnList) { // they left it, or were removed, since it was read
				return done, fmt.Errorf("list is not public")
			}
			return done, err
		}
		// The contact, by its own link, or the workspace, by the resubscribe flag, chose this.
		chosen := s.subscriptions != nil && isAuthenticated && (!hasBearerToken || payload.Resubscribe)

		if step.action == subscriptionKeep {
			if chosen {
				// A refusal can be kept beside a list the contact is on.
				done, err := subscribeAgain(false)
				if err != nil {
					return nil, fmt.Errorf("failed to subscribe to list: %w", err)
				}
				if done.RefusalLifted {
					if hasBearerToken {
						resubscribedListIDs = append(resubscribedListIDs, listID)
					}
					contactSubscribed(existingCL)
				}
			}
			results = append(results, membershipResult(existingCL, list.Name))
			continue
		}
		skipDBWrite := step.action == subscriptionResendConfirmation

		contactList := &domain.ContactList{
			Email:     payload.Contact.Email,
			ListID:    listID,
			ListName:  list.Name,
			Status:    domain.ContactListStatusActive,
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		}
		if domain.IsContactID(contactRef) {
			contactList.ContactID = contactRef
		}

		// if the list is double optin and the contact is not authenticated, set the status to pending
		if list.IsDoubleOptin && !isAuthenticated {
			contactList.Status = domain.ContactListStatusPending
		}
		if step.action == subscriptionResubscribe || chosen {
			var written, lifted bool
			if chosen {
				var done domain.SendSubscribed
				done, err = subscribeAgain(!hasBearerToken && step.confirms())
				written, lifted = err == nil, done.RefusalLifted
			} else {
				written, err = s.contactListRepo.ResubscribeContactToList(ctx, workspace.ID, contactList, false)
			}
			if err != nil {
				return nil, fmt.Errorf("failed to resubscribe to list: %w", err)
			}
			if !written {
				// A bounce or a complaint was recorded since the read above: report it.
				stored, err := s.contactListRepo.GetContactListIncludingRemoved(ctx, workspace.ID, contactRef, listID)
				if err != nil {
					return nil, fmt.Errorf("failed to read subscription: %w", err)
				}
				results = append(results, membershipResult(stored, list.Name))
				continue
			}
			if hasBearerToken && (step.action == subscriptionResubscribe || lifted) {
				resubscribedListIDs = append(resubscribedListIDs, listID)
			}
			contactSubscribed(contactList)
		} else if !skipDBWrite {
			// Subscribe to the list
			err = s.contactListRepo.AddContactToList(ctx, workspace.ID, contactList)
			if err != nil {
				// codecov:ignore:start
				s.logger.WithField("email", contactList.Email).
					WithField("list_id", contactList.ListID).
					Error(fmt.Sprintf("Failed to subscribe to list: %v", err))
				// codecov:ignore:end
				return nil, fmt.Errorf("failed to subscribe to list: %w", err)
			}
			contactSubscribed(contactList)
		}

		// For pending resend: ensure status is pending so DOI email logic fires
		if skipDBWrite {
			contactList.Status = domain.ContactListStatusPending
		}

		// A pending resend wrote nothing, so the stored row — not the struct
		// assembled above, whose timestamps are this instant — is what the caller
		// should be told about.
		stored := contactList
		if skipDBWrite {
			stored = existingCL
		}
		results = append(results, membershipResult(stored, list.Name))

		if skipDBWrite && list.DoubleOptInTemplate != nil && recentConfirmations[list.DoubleOptInTemplate.ID] {
			continue
		}

		if s.directSender != nil {
			if contactList.Status == domain.ContactListStatusPending && list.DoubleOptInTemplate != nil {
				if err := s.sendDirectConfirmation(ctx, workspace.ID, contactRef, list); err != nil {
					s.logger.WithField("list_id", list.ID).Error(fmt.Sprintf("Failed to send double optin email: %v", err))
					return nil, fmt.Errorf("failed to send double optin email: %w", err)
				}
			}
			continue
		}

		marketingEmailProvider, integrationID, err := workspace.GetEmailProviderWithIntegrationID(true)
		if err != nil {
			s.logger.WithField("workspace_id", workspace.ID).Error(fmt.Sprintf("Failed to get marketing email provider: %v", err))
			return nil, fmt.Errorf("failed to get marketing email provider: %w", err)
		}

		// Without a marketing email provider, the double opt-in confirmation email cannot be
		// sent: the subscription stays pending.
		if marketingEmailProvider == nil {
			continue
		}

		// get contact
		contact, err := s.subscribedContact(ctx, workspace.ID, contactRef)
		if err != nil {
			s.logger.WithField("email", contactList.Email).Error(fmt.Sprintf("Failed to get contact: %v", err))
			return nil, fmt.Errorf("failed to get contact: %w", err)
		}

		messageID := uuid.New().String()

		trackingSettings, templateData, err := doubleOptinEmailData(workspace, contact, s.apiEndpoint, messageID, listID, list.Name)

		if err != nil {
			s.logger.WithField("email", contactList.Email).Error(fmt.Sprintf("Failed to build template data: %v", err))
			return nil, fmt.Errorf("failed to build template data: %w", err)
		}

		// double optin
		if contactList.Status == domain.ContactListStatusPending && list.DoubleOptInTemplate != nil {

			request := domain.SendEmailRequest{
				WorkspaceID:      workspace.ID,
				IntegrationID:    integrationID,
				MessageID:        messageID,
				ExternalID:       nil,
				Contact:          contact,
				TemplateConfig:   domain.ChannelTemplate{TemplateID: list.DoubleOptInTemplate.ID},
				MessageData:      domain.MessageData{Data: templateData},
				TrackingSettings: trackingSettings,
				EmailProvider:    marketingEmailProvider,
				EmailOptions:     domain.EmailOptions{},
			}
			err = s.emailService.SendEmailForTemplate(ctx, request)

			if err != nil {
				s.logger.WithField("email", contactList.Email).Error(fmt.Sprintf("Failed to send double optin email: %v", err))
				return nil, fmt.Errorf("failed to send double optin email: %w", err)
			}
		}
	}

	return results, nil
}

// this method is used to unsubscribe a contact from a list
// request can come from 2 different sources:
// 1. API
// 2. Frontend (authenticated with email and email_hmac)
func (s *ListService) UnsubscribeFromLists(ctx context.Context, payload *domain.UnsubscribeFromListsRequest, hasBearerToken bool) error {
	_, err := s.unsubscribeFromLists(ctx, payload, hasBearerToken, false)
	return err
}

// UnsubscribeFromListsWithResults unsubscribes the contact and returns one entry per list
// where an active or pending membership (not removed) was actually ended, carrying the list's
// name and a short-lived undo token. Lists the contact was not on, had already left, was
// removed from, or was bounced/complained on are omitted so private list names and undo
// tokens are never disclosed or granted outside a genuine unsubscribe transition.
func (s *ListService) UnsubscribeFromListsWithResults(ctx context.Context, payload *domain.UnsubscribeFromListsRequest, hasBearerToken bool) ([]domain.UnsubscribedListResult, error) {
	return s.unsubscribeFromLists(ctx, payload, hasBearerToken, true)
}

func (s *ListService) unsubscribeFromLists(ctx context.Context, payload *domain.UnsubscribeFromListsRequest, hasBearerToken bool, withUndoResults bool) ([]domain.UnsubscribedListResult, error) {
	var err error

	workspace, err := s.workspaceRepo.GetByID(ctx, payload.WorkspaceID)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to get workspace: %v", err))
		return nil, fmt.Errorf("failed to get workspace: %w", err)
	}

	var userWorkspace *domain.UserWorkspace
	if hasBearerToken {
		ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspace.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to authenticate user: %w", err)
		}

		// Check permission for writing lists
		if !userWorkspace.HasPermission(domain.PermissionResourceLists, domain.PermissionTypeWrite) {
			return nil, domain.NewPermissionError(
				domain.PermissionResourceLists,
				domain.PermissionTypeWrite,
				"Insufficient permissions: write access to lists required",
			)
		}
	} else {
		// verify contact hmac
		if payload.EmailHMAC == "" {
			return nil, fmt.Errorf("email_hmac is required")
		}

		secretKey := workspace.Settings.SecretKey
		if !domain.VerifyEmailHMAC(payload.Email, payload.EmailHMAC, secretKey) {
			return nil, fmt.Errorf("invalid email verification")
		}
	}

	// get the lists
	lists, err := s.repo.GetLists(ctx, workspace.ID)
	if err != nil {
		s.logger.WithField("list_ids", payload.ListIDs).Error(fmt.Sprintf("Failed to get lists: %v", err))
		return nil, fmt.Errorf("failed to get lists: %w", err)
	}

	if s.subscriptions != nil && !hasBearerToken {
		return s.unsubscribeByLink(ctx, workspace, payload, lists)
	}

	// Process each list for unsubscription
	recorded := false
	var results []domain.UnsubscribedListResult
	for _, listID := range payload.ListIDs {
		var list *domain.List
		for _, l := range lists {
			if l.ID == listID {
				list = l
				break
			}
		}

		// A list that doesn't exist, such as one deleted after its email went out, has no
		// subscription left to end. Answering with an error would only make the recipient's
		// mail provider retry.
		if list == nil {
			s.logger.WithField("list_id", listID).Warn("Unsubscribe skipped: list not found or deleted")
			continue
		}

		// The rows an undo can put back, and whether the holder's is one of them.
		var ended []domain.ListUnsubscription
		holderEnded := false
		// The link reaches the contact that holds its address now and, when its message was
		// sent to a contact that has changed address since, that contact too, for the list of
		// the message alone. That contact is read once the holder's opt-out is written: see
		// laterTargets.
		targets := []string{payload.Email}
		for i := 0; i < len(targets); i++ {
			contactRef := targets[i]
			// The holder, whose row was just ended, may have left the address since: it is
			// then the contact the message was sent to as well, and its row is not ended a
			// second time, which would leave the undo token a stale updated_at.
			if i > 0 && endedFor(ended, contactRef) {
				continue
			}
			targetRecorded := false
			if withUndoResults && !hasBearerToken {
				transition, atomicErr := s.contactListRepo.UnsubscribeActiveOrPendingContactList(ctx, workspace.ID, contactRef, listID)
				if atomicErr != nil {
					s.logger.WithField("email", payload.Email).
						WithField("list_id", listID).
						Error(fmt.Sprintf("Failed to unsubscribe from list: %v", atomicErr))
					return nil, fmt.Errorf("failed to unsubscribe from list: %w", atomicErr)
				}
				if transition != nil {
					ended = append(ended, *transition)
					holderEnded = holderEnded || contactRef == payload.Email
					targetRecorded = true
				}
			}

			if !targetRecorded {
				targetRecorded, err = s.unsubscribeFromList(ctx, workspace.ID, contactRef, payload.Email, listID, payload.MessageID, time.Time{})
				if err != nil {
					s.logger.WithField("email", payload.Email).
						WithField("list_id", listID).
						Error(fmt.Sprintf("Failed to unsubscribe from list: %v", err))
					return nil, fmt.Errorf("failed to unsubscribe from list: %w", err)
				}
			}
			recorded = recorded || targetRecorded
			if i == 0 {
				if targets, err = s.laterTargets(ctx, workspace.ID, payload.MessageID, payload.Email, listID); err != nil {
					return nil, fmt.Errorf("failed to unsubscribe from list: %w", err)
				}
			}
		}

		if len(ended) > 0 {
			token, tokenErr := domain.MintResubscribeToken(workspace.Settings.SecretKey, workspace.ID, payload.Email, list.ID, ended)
			if tokenErr != nil {
				s.logger.WithField("list_id", listID).Warn(fmt.Sprintf("Failed to mint resubscribe token: %v", tokenErr))
			} else {
				result := domain.UnsubscribedListResult{ID: list.ID, Name: list.Name, ResubscribeToken: token}
				// The name of a private list is for its member who holds the address: when
				// only the row of the contact the message was sent to ended, the page is
				// told the list by its id alone.
				if !holderEnded && !list.IsPublic {
					result.Name = ""
				}
				results = append(results, result)
			}
		}
	}

	// Update message history with unsubscribe event if MessageID is provided
	// This enables broadcast statistics to track unsubscribes via notification center.
	// Only once one of the lists holds the opt-out, or kept a bounce or complaint in its
	// place: a link that recorded nothing, such as one for a deleted list, or for a list the
	// contact has no row on and the email was not sent for, leaves the email as it was. A
	// message whose address an erasure redacted is left unmarked by SetStatusesIfNotSet
	// itself, as marking it would fire an email.unsubscribed webhook with the redacted
	// address.
	if payload.MessageID != "" && recorded && s.subscriptions != nil {
		if err := s.subscriptions.RecordUnsubscribe(ctx, workspace.ID, payload.MessageID); err != nil {
			s.logger.WithField("message_id", payload.MessageID).
				Warn(fmt.Sprintf("Failed to update message history for unsubscribe: %v", err))
		}
	} else if payload.MessageID != "" && recorded {
		now := time.Now()
		updates := []domain.MessageEventUpdate{
			{
				ID:        payload.MessageID,
				Event:     domain.MessageEventUnsubscribed,
				Timestamp: now,
			},
		}
		if err := s.messageHistoryRepo.SetStatusesIfNotSet(ctx, workspace.ID, updates); err != nil {
			// Log but don't fail - the contact is already unsubscribed
			// Message history update is for analytics only
			s.logger.WithField("message_id", payload.MessageID).
				Warn(fmt.Sprintf("Failed to update message history for unsubscribe: %v", err))
		}
	}

	return results, nil
}

// unsubscribeByLink makes the sending engine write an unsubscribe asked by a signed link. It
// answers as unsubscribeFromLists does.
func (s *ListService) unsubscribeByLink(ctx context.Context, workspace *domain.Workspace, payload *domain.UnsubscribeFromListsRequest, lists []*domain.List) ([]domain.UnsubscribedListResult, error) {
	byID := make(map[string]*domain.List, len(lists))
	for _, list := range lists {
		byID[list.ID] = list
	}
	var listIDs []string
	for _, listID := range payload.ListIDs {
		if byID[listID] == nil {
			s.logger.WithField("list_id", listID).Warn("Unsubscribe skipped: list not found or deleted")
			continue
		}
		listIDs = append(listIDs, listID)
	}
	if len(listIDs) == 0 {
		return nil, nil
	}
	done, err := s.subscriptions.Unsubscribe(ctx, workspace.ID, domain.SendUnsubscribe{Address: payload.Email, ListIDs: listIDs, MessageID: payload.MessageID})
	if err != nil {
		return nil, fmt.Errorf("failed to unsubscribe from list: %w", err)
	}
	if done.KeptAside != nil {
		s.logger.WithField("workspace_id", workspace.ID).WithField("message_id", payload.MessageID).
			Error(fmt.Sprintf("Unsubscribe kept beside the list, which could not be written: %v", done.KeptAside))
	}
	var results []domain.UnsubscribedListResult
	for _, left := range done.Lists {
		list := byID[left.ListID]
		token, err := domain.MintResubscribeToken(workspace.Settings.SecretKey, workspace.ID, payload.Email, list.ID, left.Ended)
		if err != nil {
			s.logger.WithField("list_id", list.ID).Warn(fmt.Sprintf("Failed to mint resubscribe token: %v", err))
			continue
		}
		result := domain.UnsubscribedListResult{ID: list.ID, Name: list.Name, ResubscribeToken: token}
		if !left.HolderEnded && !list.IsPublic {
			result.Name = ""
		}
		results = append(results, result)
	}
	return results, nil
}

// renamedRecipient is the second target of an unsubscribe link: the contact its message was
// sent to, for the list of that message, when that contact no longer holds the address of
// the link. The zero value is no such contact.
type renamedRecipient struct {
	contactID string
	listID    string
}

// targets returns the contacts an unsubscribe from listID by a link to email reaches: the
// holder of the address, then the contact the message was sent to when the list is the
// message's own.
func (r renamedRecipient) targets(email, listID string) []string {
	if r.contactID != "" && r.listID == listID {
		return []string{email, r.contactID}
	}
	return []string{email}
}

// endedFor reports whether one of the rows ended belongs to the contact of id contactID.
func endedFor(ended []domain.ListUnsubscription, contactID string) bool {
	for _, row := range ended {
		if row.ContactID == contactID {
			return true
		}
	}
	return false
}

// laterTargets returns the contacts an unsubscribe from listID by a link to email reaches, read
// once the opt-out of the holder of the address is written. The first write of that opt-out
// waits for a change of address the holder is making, so a contact that has left the address
// by then is read here: read before, a move that commits during the holder's opt-out would
// leave that contact out of both.
func (s *ListService) laterTargets(ctx context.Context, workspaceID, messageID, email, listID string) ([]string, error) {
	unsubscribeBeforeRecipientRead(ctx, messageID)
	renamed, err := s.renamedRecipient(ctx, workspaceID, messageID, email)
	if err != nil {
		return nil, err
	}
	return renamed.targets(email, listID), nil
}

// renamedRecipient reads the second target of a link that names a message.
func (s *ListService) renamedRecipient(ctx context.Context, workspaceID, messageID, email string) (renamedRecipient, error) {
	if messageID == "" {
		return renamedRecipient{}, nil
	}
	contactID, listID, err := s.messageHistoryRepo.GetRenamedRecipient(ctx, workspaceID, messageID, email)
	if err != nil {
		return renamedRecipient{}, err
	}
	return renamedRecipient{contactID: contactID, listID: listID}, nil
}

// ResubscribeWithToken undoes an unsubscribe on a single list (public or private) with the
// short-lived token returned when it was made. It verifies both the contact's email_hmac
// and the list-scoped undo token, then puts each row the token carries back to the status
// that unsubscribe ended, if the row is still as it left it: a row the workspace removed, a
// bounce, a complaint or a later unsubscribe is kept. A row back to active updates the
// engagement clock. A token of a release before 46 carries no row: it puts the row of the
// contact that holds the address back to active.
func (s *ListService) ResubscribeWithToken(ctx context.Context, payload *domain.ResubscribeRequest) (*domain.ContactList, error) {
	workspace, err := s.workspaceRepo.GetByID(ctx, payload.WorkspaceID)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to get workspace: %v", err))
		return nil, fmt.Errorf("failed to get workspace: %w", err)
	}

	secretKey := workspace.Settings.SecretKey
	if !domain.VerifyEmailHMAC(payload.Email, payload.EmailHMAC, secretKey) {
		return nil, fmt.Errorf("invalid email verification")
	}

	ended, err := domain.VerifyResubscribeToken(secretKey, workspace.ID, payload.Email, payload.ListID, payload.Token)
	if err != nil {
		return nil, err
	}

	list, err := s.repo.GetListByID(ctx, workspace.ID, payload.ListID)
	if err != nil {
		return nil, err
	}

	// The rows to put back: by contact id, with the status and the time the token
	// carries, or the row of the holder of the address for a token that carries none.
	type undo struct {
		contactRef string
		to         domain.ContactListStatus
		leftAt     time.Time
	}
	undos := []undo{{contactRef: payload.Email, to: domain.ContactListStatusActive}}
	if len(ended) > 0 {
		undos = undos[:0]
		for _, row := range ended {
			undos = append(undos, undo{contactRef: row.ContactID, to: row.PreviousStatus, leftAt: row.At})
		}
	}

	// The page is told one status: that of the first row, which is the holder's when the
	// holder had one.
	var restored *domain.ContactList
	now := time.Now().UTC()
	for _, row := range undos {
		var written bool
		if s.subscriptions != nil {
			written, err = s.subscriptions.UndoUnsubscribe(ctx, workspace.ID, domain.SendUndo{Contact: row.contactRef, ListID: list.ID, To: row.to, LeftAt: row.leftAt})
		} else {
			written, err = s.contactListRepo.RestoreUnsubscribedContactList(ctx, workspace.ID, row.contactRef, list.ID, row.to, row.leftAt)
		}
		if err != nil {
			return nil, fmt.Errorf("failed to resubscribe to list: %w", err)
		}
		if !written {
			continue
		}
		if row.to == domain.ContactListStatusActive {
			s.engagement.Touch(ctx, workspace.ID, row.contactRef, time.Now())
		}
		if restored == nil {
			restored = &domain.ContactList{Email: payload.Email, ListID: list.ID, Status: row.to, CreatedAt: now, UpdatedAt: now}
		}
	}
	if restored != nil {
		return membershipResult(restored, s.listNameForLink(ctx, workspace.ID, payload.Email, list)), nil
	}

	// Nothing was put back. A row already back to the status the token restores (a second
	// click on undo) is reported as it is; anything else is refused.
	for _, row := range undos {
		existing, err := s.contactListRepo.GetContactListIncludingRemoved(ctx, workspace.ID, row.contactRef, list.ID)
		if err != nil {
			var notFound *domain.ErrContactListNotFound
			if errors.As(err, &notFound) {
				continue
			}
			return nil, fmt.Errorf("failed to check existing subscription: %w", err)
		}
		if existing.DeletedAt == nil && existing.Status == row.to {
			// The row may be another contact's than the holder of the address: only its
			// list and its status are told, under the address of the link.
			return membershipResult(&domain.ContactList{
				Email: payload.Email, ListID: list.ID, Status: existing.Status,
				CreatedAt: existing.CreatedAt, UpdatedAt: existing.UpdatedAt,
			}, s.listNameForLink(ctx, workspace.ID, payload.Email, list)), nil
		}
	}
	return nil, domain.ErrResubscribeNotAllowed
}

// listNameForLink is the name of the list as a signed link at email may be told it. The
// name of a private list is for its members: it is told when the contact that holds the
// address is on the list or awaits its confirmation, and left out otherwise, such as when
// the link acted on the contact its message was sent to, which has left the address.
func (s *ListService) listNameForLink(ctx context.Context, workspaceID, email string, list *domain.List) string {
	if list.IsPublic {
		return list.Name
	}
	row, err := s.contactListRepo.GetContactListByIDs(ctx, workspaceID, email, list.ID)
	if err != nil {
		var notFound *domain.ErrContactListNotFound
		if !errors.As(err, &notFound) {
			s.logger.WithField("list_id", list.ID).Warn(fmt.Sprintf("Failed to check the subscription of the holder of the address: %v", err))
		}
		return ""
	}
	if row.Status == domain.ContactListStatusActive || row.Status == domain.ContactListStatusPending {
		return list.Name
	}
	return ""
}

// UnsubscribeFromMessageList records an opt-out an email provider reported for an email,
// such as Mailjet's "unsub" event, on listID, the list the caller found for the email. The
// rules are those of the email's own unsubscribe link: nothing is recorded for a deleted
// list, and the rest is unsubscribeFromList. A non-zero unchangedSince, when Notifuse first
// received an event the provider posts again, keeps a row changed after it. Marking the
// email unsubscribed is left to the caller. Like the link, the opt-out reaches the contact
// that holds the address and the contact the email was sent to, if it has changed address.
func (s *ListService) UnsubscribeFromMessageList(ctx context.Context, workspaceID, email, listID, messageID string, unchangedSince time.Time) error {
	if _, err := s.repo.GetListByID(ctx, workspaceID, listID); err != nil {
		var notFound *domain.ErrListNotFound
		if errors.As(err, &notFound) {
			s.logger.WithField("list_id", listID).Warn("List opt-out skipped: list not found or deleted")
			return nil
		}
		return fmt.Errorf("failed to get list: %w", err)
	}
	targets := []string{email}
	for i := 0; i < len(targets); i++ {
		if _, err := s.unsubscribeFromList(ctx, workspaceID, targets[i], email, listID, messageID, unchangedSince); err != nil {
			return err
		}
		if i == 0 {
			var err error
			if targets, err = s.laterTargets(ctx, workspaceID, messageID, email, listID); err != nil {
				return err
			}
		}
	}
	return nil
}

// unsubscribeFromList records a contact's opt-out from one list and reports whether it
// recorded anything. contactRef designates the contact: the address of the link for the
// contact that holds it, or the id of the contact the email was sent to. email is the
// address of the link and messageID the email the request came from. A non-zero
// unchangedSince keeps a row whose updated_at is after it: a subscription changed since
// Notifuse first received the opt-out, which the provider has now posted again, is newer
// than the opt-out. Zero sets no such condition.
func (s *ListService) unsubscribeFromList(ctx context.Context, workspaceID, contactRef, email, listID, messageID string, unchangedSince time.Time) (bool, error) {
	// A bounced or complained address is never mailed, and its status says more than an
	// opt-out, so it is kept. People who report spam often unsubscribe too: overwriting
	// would turn the complaint into a plain "unsubscribed", which a broadcast set to
	// include unsubscribed contacts mails again. The update keeps it in its own WHERE, so
	// a complaint saved while this request runs is kept too. A contact removed from the
	// list stays removed: an unsubscribe link from an email sent before the removal must
	// not put them back on the list.
	updated, err := s.contactListRepo.MarkContactListUnsubscribed(ctx, workspaceID, contactRef, listID, unchangedSince)
	if err != nil || updated {
		return updated, err
	}

	// Nothing updated: either the row is bounced or complained and was kept, the row
	// changed after unchangedSince and was kept, or the contact has no row on the list.
	// With no reference time, a row found in any other status was written after the
	// update ran, by a subscribe or an import or by clearing its bounce, and takes the
	// opt-out. With one, the row was kept by the condition or written since, after it
	// too, so the second update changes nothing either: it is made all the same, so that
	// both cases take one path.
	row, err := s.contactListRepo.GetContactListIncludingRemoved(ctx, workspaceID, contactRef, listID)
	if err == nil {
		if row.Status == domain.ContactListStatusBounced || row.Status == domain.ContactListStatusComplained {
			return true, nil
		}
		return s.contactListRepo.MarkContactListUnsubscribed(ctx, workspaceID, contactRef, listID, unchangedSince)
	}
	var notOnList *domain.ErrContactListNotFound
	if !errors.As(err, &notOnList) {
		return false, err
	}

	// No row on the list: automations email contacts who aren't on their list, and those
	// emails carry the list's unsubscribe links. Nothing is written for a contact that no
	// longer exists, so a link from before an erasure can't store the address again.
	if _, err := s.subscribedContact(ctx, workspaceID, contactRef); err != nil {
		if errors.Is(err, domain.ErrContactNotFound) {
			s.logger.WithField("list_id", listID).Info("Unsubscribe skipped: contact no longer exists")
			return false, nil
		}
		return false, fmt.Errorf("failed to get contact: %w", err)
	}

	// The link's signature covers the address, not the list, so the list must be the one
	// the email was sent for. Otherwise any link could put its contact on any list,
	// private ones included, which the preferences page would then show by name.
	sent := false
	if messageID != "" {
		sent, err = s.messageHistoryRepo.WasSentForList(ctx, workspaceID, messageID, email, listID)
		if err != nil {
			return false, err
		}
	}
	if !sent {
		s.logger.WithField("list_id", listID).WithField("message_id", messageID).
			Warn("Unsubscribe skipped: the email was not sent for this list")
		return false, nil
	}

	// AddContactToList never overwrites a bounced or complained row
	optOut := &domain.ContactList{Email: email, ListID: listID, Status: domain.ContactListStatusUnsubscribed}
	if domain.IsContactID(contactRef) {
		optOut.ContactID = contactRef
	}
	err = s.contactListRepo.AddContactToList(ctx, workspaceID, optOut)
	if errors.Is(err, domain.ErrContactNotFound) {
		// Deleted since it was read: nothing to record.
		return false, nil
	}
	return err == nil, err
}

// SetEngagementRecorder supplies the recorder of the data retention engagement clock.
func (s *ListService) SetEngagementRecorder(recorder *EngagementRecorder) {
	s.engagement = recorder
}

// SetBotProtectionVerifier makes anonymous public sign-ups pass the workspace's Turnstile
// check before anything is read or written about the contact.
func (s *ListService) SetBotProtectionVerifier(verifier botProtectionVerifier) {
	s.botProtection = verifier
}
