package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/Notifuse/notifuse/internal/domain"
)

// designatedContactRef returns what a repository takes to designate the contact of a
// request: the contact's id when the request gives one, the email otherwise. With an id,
// the contact is read: an id that designates nobody is domain.ErrContactNotFound, and a
// contact that does not hold the email given with its id is a
// *domain.ErrContactIdentityConflict. An email alone is returned as it is, and whether
// somebody holds it is left to the caller, as before contacts had an id.
func designatedContactRef(ctx context.Context, contacts domain.ContactRepository, workspaceID string, designation domain.ContactDesignation) (string, error) {
	if designation.ContactID == "" {
		return designation.Email, nil
	}
	contact, err := designatedContact(ctx, contacts, workspaceID, designation)
	if err != nil {
		return "", err
	}
	return contact.ID, nil
}

// designatedContact reads the contact a request designates by its id. An id that
// designates nobody is domain.ErrContactNotFound, and a contact that does not hold the
// email given with its id is a *domain.ErrContactIdentityConflict.
func designatedContact(ctx context.Context, contacts domain.ContactRepository, workspaceID string, designation domain.ContactDesignation) (*domain.Contact, error) {
	contact, err := contacts.GetContactByID(ctx, workspaceID, designation.ContactID)
	if err != nil {
		if errors.Is(err, domain.ErrContactNotFound) {
			return nil, domain.ErrContactNotFound
		}
		return nil, fmt.Errorf("failed to get contact: %w", err)
	}
	if designation.Email != "" && domain.NormalizeEmail(designation.Email) != domain.NormalizeEmail(contact.Email) {
		return nil, &domain.ErrContactIdentityConflict{
			Lookup:        domain.ContactUpsertLookup{ID: designation.ContactID, ByID: contact.ID, Email: designation.Email},
			RenameRefused: true,
		}
	}
	return contact, nil
}
