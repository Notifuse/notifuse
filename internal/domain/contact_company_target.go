package domain

// CheckLockedEmail compares the email of the contact row a link writer locked with the
// email the designation gives. The row is found by its id when the designation gives one,
// so a contact renamed since the request was written is refused rather than linked under
// its new email.
func (d ContactDesignation) CheckLockedEmail(lockedEmail string) error {
	if d.ContactID == "" || d.Email == "" || NormalizeEmail(lockedEmail) == NormalizeEmail(d.Email) {
		return nil
	}
	return &ErrContactIdentityConflict{
		Lookup:        ContactUpsertLookup{ID: d.ContactID, ByID: d.ContactID, Email: d.Email},
		RenameRefused: true,
	}
}
