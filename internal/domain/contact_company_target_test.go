package domain

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestContactDesignationCheckLockedEmail(t *testing.T) {
	const id = "0b9e7c5e-3f0a-4d8e-9a51-6c3f2d1e0a77"
	tests := []struct {
		name         string
		designation  ContactDesignation
		lockedEmail  string
		wantConflict bool
	}{
		{name: "email only matches the row found by email", designation: ContactDesignation{Email: "jean@acme.com"}, lockedEmail: "jean@acme.com"},
		{name: "contact id only", designation: ContactDesignation{ContactID: id}, lockedEmail: "any@acme.com"},
		{name: "both, same email", designation: ContactDesignation{ContactID: id, Email: "jean@acme.com"}, lockedEmail: "jean@acme.com"},
		{name: "both, same email in another case", designation: ContactDesignation{ContactID: id, Email: " Jean@ACME.com"}, lockedEmail: "jean@acme.com"},
		{name: "both, renamed meanwhile", designation: ContactDesignation{ContactID: id, Email: "jean@acme.com"}, lockedEmail: "john@acme.com", wantConflict: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.designation.CheckLockedEmail(tt.lockedEmail)
			if !tt.wantConflict {
				assert.NoError(t, err)
				return
			}
			var conflict *ErrContactIdentityConflict
			assert.True(t, errors.As(err, &conflict), "got %v", err)
			assert.True(t, conflict.RenameRefused)
		})
	}
}
