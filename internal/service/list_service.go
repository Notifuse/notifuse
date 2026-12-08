package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/cache"
	"github.com/Notifuse/notifuse/pkg/disposable_emails"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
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
	return existingCL, nil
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
		}
	}()

	// fail silently if the email is disposable
	if disposable_emails.IsDisposableEmail(payload.Contact.Email) {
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
		// external_id is unique among contacts: a caller with no credential could take
		// another contact's first and make the workspace's own writes for it fail.
		payload.Contact.ExternalID = nil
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

	// if the contact is not authenticated we only allow inserting the contact to avoid public frontend injections
	canUpsert := true
	if !isAuthenticated {
		// check if the contact already exists
		if existingContact, _ := s.contactRepo.GetContactByEmail(ctx, workspace.ID, payload.Contact.Email); existingContact != nil {
			canUpsert = false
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
		if memberships[i], err = s.readMembership(ctx, workspace.ID, payload.Contact.Email, list.ID); err != nil {
			return nil, err
		}
		if memberships[i] == nil {
			noRow[i] = true
			noRowIDs = append(noRowIDs, list.ID)
		}
	}
	// A deleted contact coming back gets their opt-outs back on insert, so they are
	// planned from those rather than as new, and a refusal inserts nothing.
	if canUpsert && len(noRowIDs) > 0 {
		restored, err := s.contactListRepo.GetOptOutsRestoredOnInsert(ctx, workspace.ID, payload.Contact.Email, noRowIDs)
		if err != nil {
			return nil, err
		}
		for _, row := range restored {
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

	if canUpsert && !refused {
		// upsert the contact. Only an API token that may write contacts designates one
		// by its id or external_id, and so can change its email: the form, a signed
		// link and a token without that right designate it by its email alone.
		var upsertOptions []domain.ContactUpsertOption
		if !hasBearerToken || userWorkspace == nil ||
			!userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeWrite) {
			upsertOptions = append(upsertOptions, domain.ContactUpsertEmailOnly())
		}
		if _, err := s.contactRepo.UpsertContact(ctx, workspace.ID, &payload.Contact, upsertOptions...); err != nil {
			s.logger.WithField("email", payload.Contact.Email).Error(fmt.Sprintf("Failed to upsert contact: %v", err))
			return nil, fmt.Errorf("failed to upsert contact: %w", err)
		}
		// A list with no row before the upsert may have one now: this insert, or a
		// concurrent subscribe's, restored an opt-out. Its plan is made again from what
		// is stored.
		for i, list := range requested {
			if !noRow[i] {
				continue
			}
			existingCL, err := s.readMembership(ctx, workspace.ID, payload.Contact.Email, list.ID)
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
			s.engagement.Touch(ctx, workspace.ID, written.Email, time.Now())
		}
	}

	// An anonymous resubmission resends the confirmation at most once per cooldown.
	recentConfirmations := s.recentConfirmationTemplates(ctx, workspace.ID, payload.Contact.Email, steps)

	for _, step := range steps {
		list := step.list
		listID := list.ID
		existingCL := step.existing

		if step.action == subscriptionKeep {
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

		// if the list is double optin and the contact is not authenticated, set the status to pending
		if list.IsDoubleOptin && !isAuthenticated {
			contactList.Status = domain.ContactListStatusPending
		}
		if step.action == subscriptionResubscribe {
			written, err := s.contactListRepo.ResubscribeContactToList(ctx, workspace.ID, contactList, false)
			if err != nil {
				return nil, fmt.Errorf("failed to resubscribe to list: %w", err)
			}
			if !written {
				// A bounce or a complaint was recorded since the read above: report it.
				stored, err := s.contactListRepo.GetContactListIncludingRemoved(ctx, workspace.ID, payload.Contact.Email, listID)
				if err != nil {
					return nil, fmt.Errorf("failed to read subscription: %w", err)
				}
				results = append(results, membershipResult(stored, list.Name))
				continue
			}
			if hasBearerToken {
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
		contact, err := s.contactRepo.GetContactByEmail(ctx, workspace.ID, contactList.Email)
		if err != nil {
			s.logger.WithField("email", contactList.Email).Error(fmt.Sprintf("Failed to get contact: %v", err))
			return nil, fmt.Errorf("failed to get contact: %w", err)
		}

		messageID := uuid.New().String()

		// Resolve the tracking/base endpoint: custom endpoint if set, else the API endpoint.
		endpoint := workspace.Settings.ResolveEndpoint(s.apiEndpoint)

		// The recipient's consent applies here like on any marketing send.
		// utm_content carries the message ID, an identifier of this recipient on
		// the landing page, so it is left empty (the template ID is used then)
		// when their clicks are not tracked.
		decision := domain.ResolveEmailTracking(workspace.Settings.TrackingPolicy(), contact, "")
		utmContent := messageID
		if !decision.Clicks {
			utmContent = ""
		}
		trackingSettings := notifuse_mjml.TrackingSettings{
			Endpoint:    endpoint,
			UTMSource:   workspace.Settings.WebsiteURL,
			UTMMedium:   "email",
			UTMCampaign: list.Name,
			UTMContent:  utmContent,
			WorkspaceID: workspace.ID,
			MessageID:   messageID,
		}
		decision.Apply(&trackingSettings)

		req := domain.TemplateDataRequest{
			WorkspaceID:         workspace.ID,
			WorkspaceSecretKey:  workspace.Settings.SecretKey,
			WorkspaceWebsiteURL: workspace.Settings.WebsiteURL,
			ContactWithList: domain.ContactWithList{
				Contact:  contact,
				ListID:   listID,
				ListName: list.Name,
			},
			MessageID:        messageID,
			TrackingSettings: trackingSettings,
			Broadcast:        nil,
		}
		templateData, err := domain.BuildTemplateData(req)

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

		canIssueUndo := false
		var listRecorded bool
		if withUndoResults && !hasBearerToken {
			if atomicUnsub, ok := s.contactListRepo.(atomicActivePendingUnsubscriber); ok {
				transitioned, atomicErr := atomicUnsub.UnsubscribeActiveOrPendingContactList(ctx, workspace.ID, payload.Email, listID)
				if atomicErr != nil {
					s.logger.WithField("email", payload.Email).
						WithField("list_id", listID).
						Error(fmt.Sprintf("Failed to unsubscribe from list: %v", atomicErr))
					return nil, fmt.Errorf("failed to unsubscribe from list: %w", atomicErr)
				}
				if transitioned {
					canIssueUndo = true
					listRecorded = true
				}
			}
		}

		if !listRecorded {
			listRecorded, err = s.unsubscribeFromList(ctx, workspace.ID, payload.Email, listID, payload.MessageID, time.Time{})
			if err != nil {
				s.logger.WithField("email", payload.Email).
					WithField("list_id", listID).
					Error(fmt.Sprintf("Failed to unsubscribe from list: %v", err))
				return nil, fmt.Errorf("failed to unsubscribe from list: %w", err)
			}
		}
		recorded = recorded || listRecorded

		if canIssueUndo && listRecorded {
			token, tokenErr := domain.MintResubscribeToken(workspace.Settings.SecretKey, workspace.ID, payload.Email, list.ID)
			if tokenErr != nil {
				s.logger.WithField("list_id", listID).Warn(fmt.Sprintf("Failed to mint resubscribe token: %v", tokenErr))
			} else {
				results = append(results, domain.UnsubscribedListResult{
					ID:               list.ID,
					Name:             list.Name,
					ResubscribeToken: token,
				})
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
	if payload.MessageID != "" && recorded {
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

// atomicActivePendingUnsubscriber is implemented by the Postgres ContactListRepository so
// undo tokens and private list names are emitted only when an atomic UPDATE transitioned a
// non-removed active/pending row to unsubscribed.
type atomicActivePendingUnsubscriber interface {
	UnsubscribeActiveOrPendingContactList(ctx context.Context, workspaceID, email, listID string) (bool, error)
}

// atomicUnsubscribeRestorer is implemented by the Postgres ContactListRepository so
// undo-resubscribe checks deleted_at IS NULL and status = 'unsubscribed' atomically inside
// the UPDATE statement. ResubscribeWithToken fails closed if the repository does not provide it.
type atomicUnsubscribeRestorer interface {
	RestoreUnsubscribedContactList(ctx context.Context, workspaceID, email, listID string) (bool, error)
}

// ResubscribeWithToken restores a contact's membership on a single list (public or private)
// using the short-lived undo token returned when they unsubscribed. It verifies both the
// contact's email_hmac and the list-scoped undo token, refuses rows removed by the workspace
// or marked bounced/complained, and updates the engagement clock.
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

	if err := domain.VerifyResubscribeToken(secretKey, workspace.ID, payload.Email, payload.ListID, payload.Token); err != nil {
		return nil, err
	}

	list, err := s.repo.GetListByID(ctx, workspace.ID, payload.ListID)
	if err != nil {
		return nil, err
	}

	existing, err := s.contactListRepo.GetContactListIncludingRemoved(ctx, workspace.ID, payload.Email, payload.ListID)
	if err != nil {
		var notFound *domain.ErrContactListNotFound
		if errors.As(err, &notFound) {
			return nil, domain.ErrResubscribeNotAllowed
		}
		return nil, fmt.Errorf("failed to check existing subscription: %w", err)
	}
	if existing.DeletedAt != nil {
		return nil, domain.ErrResubscribeNotAllowed
	}
	if existing.Status == domain.ContactListStatusActive {
		return membershipResult(existing, list.Name), nil
	}
	if existing.Status != domain.ContactListStatusUnsubscribed {
		return nil, domain.ErrResubscribeNotAllowed
	}

	now := time.Now().UTC()
	contactList := &domain.ContactList{
		Email:     payload.Email,
		ListID:    list.ID,
		ListName:  list.Name,
		Status:    domain.ContactListStatusActive,
		CreatedAt: now,
		UpdatedAt: now,
	}
	restorer, ok := s.contactListRepo.(atomicUnsubscribeRestorer)
	if !ok {
		return nil, fmt.Errorf("contact list repository does not support atomic undo restoration")
	}
	written, err := restorer.RestoreUnsubscribedContactList(ctx, workspace.ID, payload.Email, list.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to resubscribe to list: %w", err)
	}
	if !written {
		return nil, domain.ErrResubscribeNotAllowed
	}

	s.engagement.Touch(ctx, workspace.ID, payload.Email, time.Now())
	return membershipResult(contactList, list.Name), nil
}

// UnsubscribeFromMessageList records an opt-out an email provider reported for an email,
// such as Mailjet's "unsub" event, on listID, the list the caller found for the email. The
// rules are those of the email's own unsubscribe link: nothing is recorded for a deleted
// list, and the rest is unsubscribeFromList. A non-zero unchangedSince, when Notifuse first
// received an event the provider posts again, keeps a row changed after it. Marking the
// email unsubscribed is left to the caller.
func (s *ListService) UnsubscribeFromMessageList(ctx context.Context, workspaceID, email, listID, messageID string, unchangedSince time.Time) error {
	if _, err := s.repo.GetListByID(ctx, workspaceID, listID); err != nil {
		var notFound *domain.ErrListNotFound
		if errors.As(err, &notFound) {
			s.logger.WithField("list_id", listID).Warn("List opt-out skipped: list not found or deleted")
			return nil
		}
		return fmt.Errorf("failed to get list: %w", err)
	}
	_, err := s.unsubscribeFromList(ctx, workspaceID, email, listID, messageID, unchangedSince)
	return err
}

// unsubscribeFromList records a contact's opt-out from one list and reports whether it
// recorded anything. messageID is the email the request came from. A non-zero
// unchangedSince keeps a row whose updated_at is after it: a subscription changed since
// Notifuse first received the opt-out, which the provider has now posted again, is newer
// than the opt-out. Zero sets no such condition.
func (s *ListService) unsubscribeFromList(ctx context.Context, workspaceID, email, listID, messageID string, unchangedSince time.Time) (bool, error) {
	// A bounced or complained address is never mailed, and its status says more than an
	// opt-out, so it is kept. People who report spam often unsubscribe too: overwriting
	// would turn the complaint into a plain "unsubscribed", which a broadcast set to
	// include unsubscribed contacts mails again. The update keeps it in its own WHERE, so
	// a complaint saved while this request runs is kept too. A contact removed from the
	// list stays removed: an unsubscribe link from an email sent before the removal must
	// not put them back on the list.
	updated, err := s.contactListRepo.MarkContactListUnsubscribed(ctx, workspaceID, email, listID, unchangedSince)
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
	row, err := s.contactListRepo.GetContactListIncludingRemoved(ctx, workspaceID, email, listID)
	if err == nil {
		if row.Status == domain.ContactListStatusBounced || row.Status == domain.ContactListStatusComplained {
			return true, nil
		}
		return s.contactListRepo.MarkContactListUnsubscribed(ctx, workspaceID, email, listID, unchangedSince)
	}
	var notOnList *domain.ErrContactListNotFound
	if !errors.As(err, &notOnList) {
		return false, err
	}

	// No row on the list: automations email contacts who aren't on their list, and those
	// emails carry the list's unsubscribe links. Nothing is written for a contact that no
	// longer exists, so a link from before an erasure can't store the address again.
	if _, err := s.contactRepo.GetContactByEmail(ctx, workspaceID, email); err != nil {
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
	err = s.contactListRepo.AddContactToList(ctx, workspaceID, &domain.ContactList{
		Email:  email,
		ListID: listID,
		Status: domain.ContactListStatusUnsubscribed,
	})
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
