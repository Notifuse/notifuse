package domain

import (
	"fmt"
	"strings"

	"github.com/asaskevich/govalidator"
)

// ContactDesignation is how a request designates an existing contact: by its id, by the
// email it holds, or by both. The id stays the same when the contact changes its email;
// when both are given, the contact the id designates must hold the email.
type ContactDesignation struct {
	ContactID string
	Email     string
}

// Validate checks that the designation gives an id, an email or both, each in its form.
// It writes the id in its canonical form.
func (d *ContactDesignation) Validate() error {
	d.ContactID = strings.ToLower(strings.TrimSpace(d.ContactID))
	if d.ContactID == "" && d.Email == "" {
		return fmt.Errorf("contact_id or email is required")
	}
	if d.ContactID != "" && !IsContactID(d.ContactID) {
		return fmt.Errorf("invalid contact_id format")
	}
	if d.Email != "" && !govalidator.IsEmail(d.Email) {
		return fmt.Errorf("invalid email format: %s", d.Email)
	}
	return nil
}

// validateContactIDOrEmail checks that a request designates a contact by its id, by an email
// or by both, and writes the id in its canonical form. The email's form is not checked: these
// requests took any email before contacts had an id, and one nobody holds designates nobody.
func validateContactIDOrEmail(contactID *string, email string) error {
	*contactID = strings.ToLower(strings.TrimSpace(*contactID))
	if *contactID == "" && email == "" {
		return fmt.Errorf("contact_id or email is required")
	}
	if *contactID != "" && !IsContactID(*contactID) {
		return fmt.Errorf("invalid contact_id format")
	}
	return nil
}
