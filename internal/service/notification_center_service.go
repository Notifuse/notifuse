package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

type NotificationCenterService struct {
	contactRepo   domain.ContactRepository
	workspaceRepo domain.WorkspaceRepository
	listRepo      domain.ListRepository
	messageRepo   domain.MessageHistoryRepository
	contactLists  domain.ContactListRepository
	logger        logger.Logger
}

func NewNotificationCenterService(
	contactRepo domain.ContactRepository,
	workspaceRepo domain.WorkspaceRepository,
	listRepo domain.ListRepository,
	messageRepo domain.MessageHistoryRepository,
	contactLists domain.ContactListRepository,
	logger logger.Logger,
) *NotificationCenterService {
	return &NotificationCenterService{
		contactRepo:   contactRepo,
		workspaceRepo: workspaceRepo,
		listRepo:      listRepo,
		messageRepo:   messageRepo,
		contactLists:  contactLists,
		logger:        logger,
	}
}

// GetContactPreferences returns the notification center data of the contact that holds
// the email: its lists, the public lists and its tracking state. messageID is the message
// of the link, when it carries one. When that message was sent to a contact that has left
// the email since, the answer also tells the list of the message, so that the unsubscribe
// page can offer to unsubscribe that contact; when nobody holds the email, it tells
// nothing else.
func (s *NotificationCenterService) GetContactPreferences(ctx context.Context, workspaceID string, email string, emailHMAC string, messageID string) (*domain.ContactPreferencesResponse, error) {
	// Verify that the email HMAC is valid
	// This is a simple security measure to verify the request is legitimate
	// The workspace should have a secret key that is used to generate the HMAC
	workspace, err := s.workspaceRepo.GetByID(ctx, workspaceID)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to get workspace: %v", err))
		return nil, fmt.Errorf("failed to get workspace: %w", err)
	}

	// Using the workspace's settings secret key to verify the HMAC
	secretKey := workspace.Settings.SecretKey

	if !domain.VerifyEmailHMAC(email, emailHMAC, secretKey) {
		return nil, fmt.Errorf("invalid email verification")
	}

	// Get the contact
	contact, err := s.contactRepo.GetContactByEmail(ctx, workspaceID, email)
	if err != nil {
		if strings.Contains(err.Error(), "contact not found") {
			if messageID != "" {
				lists, _ := s.existingLists(ctx, workspaceID)
				if recipient := s.messageRecipientList(ctx, workspaceID, messageID, email, lists); recipient != nil {
					return &domain.ContactPreferencesResponse{MessageRecipient: recipient}, nil
				}
			}
			return nil, err
		}
		s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to get contact: %v", err))
		return nil, fmt.Errorf("failed to get contact: %w", err)
	}

	lists, publicLists := s.existingLists(ctx, workspaceID)

	// The contact object carries the same rows, so both are filtered
	contact.ContactLists = visibleContactLists(contact.ContactLists, publicLists)

	return &domain.ContactPreferencesResponse{
		Contact:          contact,
		PublicLists:      publicLists,
		ContactLists:     contact.ContactLists,
		LogoURL:          workspace.Settings.LogoURL,
		WebsiteURL:       workspace.Settings.WebsiteURL,
		Tracking:         domain.NewContactTrackingState(workspace.Settings.TrackingPolicy(), contact),
		MessageRecipient: s.messageRecipientList(ctx, workspaceID, messageID, email, lists),
	}, nil
}

// existingLists returns the lists of the workspace that were not deleted, and the public
// ones among them. Lists that cannot be read are logged and taken as none.
func (s *NotificationCenterService) existingLists(ctx context.Context, workspaceID string) (lists, publicLists []*domain.List) {
	all, err := s.listRepo.GetLists(ctx, workspaceID)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to get lists: %v", err))
		return nil, nil
	}
	for _, list := range all {
		if list.DeletedAt != nil {
			continue
		}
		lists = append(lists, list)
		if list.IsPublic {
			publicLists = append(publicLists, list)
		}
	}
	return lists, publicLists
}

// messageRecipientList tells the list of a message sent at email to a contact that has
// left this email since, and whether that contact can still be unsubscribed from it. It is
// nil when the link carries no such message, when the list of the message no longer
// exists, and when either cannot be read: the page then shows what it shows without it.
func (s *NotificationCenterService) messageRecipientList(ctx context.Context, workspaceID, messageID, email string, lists []*domain.List) *domain.MessageRecipientList {
	if messageID == "" {
		return nil
	}
	contactID, listID, err := s.messageRepo.GetRenamedRecipient(ctx, workspaceID, messageID, email)
	if err != nil {
		s.logger.WithField("message_id", messageID).Error(fmt.Sprintf("Failed to get the recipient of the message: %v", err))
		return nil
	}
	if contactID == "" {
		return nil
	}

	var list *domain.List
	for _, l := range lists {
		if l.ID == listID {
			list = l
			break
		}
	}
	if list == nil {
		return nil
	}

	recipient := &domain.MessageRecipientList{ListID: list.ID}
	if list.IsPublic {
		recipient.ListName = list.Name
	}

	// A removed row is not returned: the contact is then asked as one without a row.
	row, err := s.contactLists.GetContactListByIDs(ctx, workspaceID, contactID, list.ID)
	var notFound *domain.ErrContactListNotFound
	switch {
	case errors.As(err, &notFound):
		recipient.CanUnsubscribe = true
	case err != nil:
		s.logger.WithField("message_id", messageID).Error(fmt.Sprintf("Failed to get the subscription of the recipient of the message: %v", err))
		return nil
	default:
		recipient.CanUnsubscribe = row.Status == domain.ContactListStatusActive || row.Status == domain.ContactListStatusPending
	}
	return recipient
}

// visibleContactLists keeps the rows the contact can act on in their preferences: every
// row on a public list, and rows on private lists they are still on (active, or awaiting
// a double opt-in confirmation). A private list they left is the workspace's to manage,
// and showing it would only reveal its name. Removed rows keep their last status, so a
// removed member would show as subscribed; they are dropped everywhere.
func visibleContactLists(rows []*domain.ContactList, publicLists []*domain.List) []*domain.ContactList {
	if rows == nil {
		return nil
	}

	public := make(map[string]bool, len(publicLists))
	for _, list := range publicLists {
		public[list.ID] = true
	}

	visible := make([]*domain.ContactList, 0, len(rows))
	for _, row := range rows {
		if row.DeletedAt != nil {
			continue
		}
		if !public[row.ListID] &&
			row.Status != domain.ContactListStatusActive && row.Status != domain.ContactListStatusPending {
			continue
		}
		visible = append(visible, row)
	}
	return visible
}

// UpdateContactPreferences updates a contact's language, timezone and tracking
// consent. The contact must exist: a link that outlived its contact (deleted on
// request, for instance) must not create it again.
func (s *NotificationCenterService) UpdateContactPreferences(ctx context.Context, req *domain.UpdateContactPreferencesRequest) error {
	workspace, err := s.workspaceRepo.GetByID(ctx, req.WorkspaceID)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to get workspace: %v", err))
		return fmt.Errorf("failed to get workspace: %w", err)
	}

	if !domain.VerifyEmailHMAC(req.Email, req.EmailHMAC, workspace.Settings.SecretKey) {
		return fmt.Errorf("invalid email verification")
	}

	if _, err := s.contactRepo.GetContactByEmail(ctx, req.WorkspaceID, req.Email); err != nil {
		if strings.Contains(err.Error(), "contact not found") {
			return err
		}
		s.logger.WithField("email", req.Email).Error(fmt.Sprintf("Failed to get contact: %v", err))
		return fmt.Errorf("failed to get contact: %w", err)
	}

	contact := &domain.Contact{Email: req.Email}
	if req.TrackingOpensConsent != "" {
		contact.TrackingOpensConsent = &domain.NullableString{String: req.TrackingOpensConsent}
	}
	if req.TrackingClicksConsent != "" {
		contact.TrackingClicksConsent = &domain.NullableString{String: req.TrackingClicksConsent}
	}
	if req.HasTrackingConsent() {
		// Dated now by the repository when the value changes.
		contact.TrackingConsentSource = &domain.NullableString{String: req.TrackingConsentSource()}
	}
	if req.Language != "" {
		contact.Language = &domain.NullableString{String: req.Language, IsNull: false}
	}
	if req.Timezone != "" {
		contact.Timezone = &domain.NullableString{String: req.Timezone, IsNull: false}
	}

	// The holder of a signed link is designated by its email alone.
	_, err = s.contactRepo.UpsertContact(ctx, req.WorkspaceID, contact, domain.ContactUpsertEmailOnly())
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to upsert contact preferences: %v", err))
		return fmt.Errorf("failed to update contact preferences: %w", err)
	}

	return nil
}
