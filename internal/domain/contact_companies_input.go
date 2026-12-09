package domain

import (
	"errors"
	"fmt"
	"strings"

	"github.com/tidwall/gjson"
)

// ContactCompaniesInput is the companies field of a contact in contacts.upsert and in an
// import line: the companies to link it to, added to its links or updating them, never
// removing any. It does not travel in the contact's JSON: templates, emails and the
// notification center never see it.
type ContactCompaniesInput struct {
	Entries []ContactCompanyEntry
	// ParseErr: the field could not be read; the contact fails validation with it.
	ParseErr error
}

// ParseContactCompaniesInput reads the companies field of a contact's JSON: nil when it is
// absent or null (not a declaration), an empty input for an empty list (no link requested).
// Each entry designates its company by company_id, external_id or domain (company_id wins
// when an entry read back from a contact read carries all three), and may carry role (a
// string, or null to clear it) and set_primary.
func ParseContactCompaniesInput(contact gjson.Result) *ContactCompaniesInput {
	field := contact.Get("companies")
	if !field.Exists() || field.Type == gjson.Null {
		return nil
	}
	input := &ContactCompaniesInput{Entries: []ContactCompanyEntry{}}
	if !field.IsArray() {
		input.ParseErr = errors.New("companies must be an array")
		return input
	}
	for i, item := range field.Array() {
		entry, err := parseContactCompanyEntry(i, item)
		if err != nil {
			input.ParseErr = err
			input.Entries = nil
			return input
		}
		input.Entries = append(input.Entries, entry)
	}
	return input
}

func parseContactCompanyEntry(i int, item gjson.Result) (ContactCompanyEntry, error) {
	var entry ContactCompanyEntry
	if !item.IsObject() {
		return entry, fmt.Errorf("companies[%d] must be an object", i)
	}
	str := func(key string) (string, error) {
		v := item.Get(key)
		if !v.Exists() || v.Type == gjson.Null {
			return "", nil
		}
		if v.Type != gjson.String {
			return "", fmt.Errorf("companies[%d].%s must be a string", i, key)
		}
		return strings.TrimSpace(v.String()), nil
	}
	var err error
	if entry.Company.ID, err = str("company_id"); err != nil {
		return entry, err
	}
	if entry.Company.ExternalID, err = str("external_id"); err != nil {
		return entry, err
	}
	if entry.Company.Domain, err = str("domain"); err != nil {
		return entry, err
	}
	// A contact read returns each company with its company_id, external_id and primary
	// domain: sent back as it is, the entry designates its company by company_id.
	if entry.Company.ID != "" {
		entry.Company.ExternalID, entry.Company.Domain = "", ""
	}
	if role := item.Get("role"); role.Exists() {
		switch role.Type {
		case gjson.Null:
			entry.Role = &NullableString{IsNull: true}
		case gjson.String:
			entry.Role = &NullableString{String: role.String()}
		default:
			return entry, fmt.Errorf("companies[%d].role must be a string or null", i)
		}
	}
	if primary := item.Get("set_primary"); primary.Exists() && primary.Type != gjson.Null {
		if primary.Type != gjson.True && primary.Type != gjson.False {
			return entry, fmt.Errorf("companies[%d].set_primary must be a boolean", i)
		}
		b := primary.Bool()
		entry.SetPrimary = &b
	}
	return entry, nil
}

// validateCompanies checks the companies field of a contact: readable, each entry valid, at
// most one set_primary and at most MaxCompaniesPerContact entries.
func (in *ContactCompaniesInput) validate() error {
	if in == nil {
		return nil
	}
	if in.ParseErr != nil {
		return in.ParseErr
	}
	if len(in.Entries) > MaxCompaniesPerContact {
		return ErrTooManyCompanies
	}
	return ValidateContactCompanyEntries(in.Entries)
}
