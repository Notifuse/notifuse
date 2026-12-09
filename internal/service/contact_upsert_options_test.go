package service

import (
	"fmt"

	"github.com/golang/mock/gomock"

	"github.com/Notifuse/notifuse/internal/domain"
)

// upsertOptions matches the options a caller passes to an upsert by what they amount to:
// which identifiers the caller may designate a contact by, and whether it may change an
// email.
func upsertOptions(want domain.ContactUpsertOptions) gomock.Matcher {
	return upsertOptionsMatcher{want: want}
}

var (
	emailOnlyUpsert = upsertOptions(domain.ContactUpsertOptions{EmailOnly: true})
	noRenameUpsert  = upsertOptions(domain.ContactUpsertOptions{NoRename: true})
	keepNullsUpsert = upsertOptions(domain.ContactUpsertOptions{KeepNulls: true})
)

type upsertOptionsMatcher struct{ want domain.ContactUpsertOptions }

func (m upsertOptionsMatcher) Matches(x interface{}) bool {
	var opts []domain.ContactUpsertOption
	switch given := x.(type) {
	case domain.ContactUpsertOption:
		opts = []domain.ContactUpsertOption{given}
	case []domain.ContactUpsertOption:
		opts = given
	default:
		return false
	}
	return domain.ApplyContactUpsertOptions(opts...) == m.want
}

func (m upsertOptionsMatcher) String() string {
	return fmt.Sprintf("upsert options that amount to %+v", m.want)
}
