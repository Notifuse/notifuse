package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	undoHolderID  = "0190a1b2-0000-7000-8000-00000000000a"
	undoRenamedID = "0190a1b2-0000-7000-8000-00000000000b"
)

// The undo of an unsubscribe puts each row of its token back to the status that unsubscribe ended, unless something
// else was written since.
func TestListService_ResubscribeWithToken(t *testing.T) {
	const ws, email = sendingListsWorkspace, sendingListsEmail
	const active, pending = domain.ContactListStatusActive, domain.ContactListStatusPending
	at := time.Date(2026, 12, 8, 10, 0, 0, 123456000, time.UTC)
	boom := errors.New("boom")
	vip, news := &domain.List{ID: "vip", Name: "VIP"}, &domain.List{ID: "news", Name: "News", IsPublic: true}
	holder := domain.ListUnsubscription{ContactID: undoHolderID, PreviousStatus: active, At: at}
	renamed := domain.ListUnsubscription{ContactID: undoRenamedID, PreviousStatus: pending, At: at.Add(time.Millisecond)}

	request := func(t *testing.T, listID string, rows ...domain.ListUnsubscription) *domain.ResubscribeRequest {
		t.Helper()
		token, err := domain.MintResubscribeToken(sendingListsSecret, ws, email, listID, rows)
		require.NoError(t, err)
		return &domain.ResubscribeRequest{WorkspaceID: ws, Email: email, EmailHMAC: domain.ComputeEmailHMAC(email, sendingListsSecret), ListID: listID, Token: token}
	}
	undo := func(f *sendingListsFixture, listID string, row domain.ListUnsubscription, written bool) *gomock.Call {
		return f.subscriptions.EXPECT().UndoUnsubscribe(gomock.Any(), ws, domain.SendUndo{Contact: row.ContactID, ListID: listID, To: row.PreviousStatus, LeftAt: row.At}).Return(written, nil)
	}
	touch := func(f *sendingListsFixture, contact string) {
		f.engagement.EXPECT().Touch(gomock.Any(), ws, contact, gomock.Any()).Return(nil)
	}
	// holds makes the holder of the address have this row on the private list once the undo is done.
	holds := func(f *sendingListsFixture, row *domain.ContactList, err error) {
		f.rows.EXPECT().GetContactListByIDs(gomock.Any(), ws, email, "vip").Return(row, err)
	}

	// Only a row back to active is an engagement: the other tells nothing of the contact.
	for name, tt := range map[string]struct {
		rows    []domain.ListUnsubscription
		written []bool
		want    domain.ContactListStatus
	}{
		"a subscription":                       {rows: []domain.ListUnsubscription{holder}, written: []bool{true}, want: active},
		"one that waited for its confirmation": {rows: []domain.ListUnsubscription{renamed}, written: []bool{true}, want: pending},
		"two contacts, told by the first":      {rows: []domain.ListUnsubscription{holder, renamed}, written: []bool{true, true}, want: active},
		"two contacts, one written since":      {rows: []domain.ListUnsubscription{holder, renamed}, written: []bool{false, true}, want: pending},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSendingListsFixture(t, news)
			for i, row := range tt.rows {
				undo(f, "news", row, tt.written[i])
				if tt.written[i] && row.PreviousStatus == active {
					touch(f, row.ContactID)
				}
			}
			row, err := f.svc.ResubscribeWithToken(context.Background(), request(t, "news", tt.rows...))
			require.NoError(t, err)
			assert.Equal(t, tt.want, row.Status)
			assert.Equal(t, []string{email, "news", "News"}, []string{row.Email, row.ListID, row.ListName}, "told under the address of the link")
			assert.Empty(t, row.ContactID)
		})
	}

	// A token of a release before 46 is bound to the address alone.
	t.Run("a token that carries no row", func(t *testing.T) {
		f := newSendingListsFixture(t, news)
		undo(f, "news", domain.ListUnsubscription{ContactID: email, PreviousStatus: active}, true)
		touch(f, email)
		old := request(t, "news", holder)
		var err error
		old.Token, err = domain.MintAddressResubscribeTokenAt(sendingListsSecret, ws, email, "news", time.Now().UTC())
		require.NoError(t, err)
		row, err := f.svc.ResubscribeWithToken(context.Background(), old)
		require.NoError(t, err)
		assert.Equal(t, active, row.Status)
	})

	// The name of a private list is for its members. A link whose address is held by nobody, or by someone who is
	// not on the list, acts on the contact its email was sent to, and tells the list by its id alone.
	for name, tt := range map[string]struct {
		row   *domain.ContactList
		err   error
		named bool
	}{
		"on the list":       {row: listRow("vip", active), named: true},
		"waiting":           {row: listRow("vip", pending), named: true},
		"unsubscribed":      {row: listRow("vip", domain.ContactListStatusUnsubscribed)},
		"bounced":           {row: listRow("vip", domain.ContactListStatusBounced)},
		"complained":        {row: listRow("vip", domain.ContactListStatusComplained)},
		"an empty status":   {row: listRow("vip", "")},
		"an unknown status": {row: listRow("vip", "paused")},
		"not on it":         {err: errNoListRow},
		"a row not read":    {err: boom},
	} {
		for _, written := range []bool{true, false} {
			t.Run("a private list, the holder "+name, func(t *testing.T) {
				f := newSendingListsFixture(t, vip)
				undo(f, "vip", renamed, written)
				if !written {
					// A second click.
					f.reads(undoRenamedID, "vip", listRow("vip", pending))
				}
				holds(f, tt.row, tt.err)
				row, err := f.svc.ResubscribeWithToken(context.Background(), request(t, "vip", renamed))
				require.NoError(t, err)
				assert.Equal(t, "vip", row.ListID)
				want := ""
				if tt.named {
					want = "VIP"
				}
				assert.Equal(t, want, row.ListName)
			})
		}
	}

	removed := listRow("news", active)
	removed.DeletedAt = &at
	for name, tt := range map[string]struct {
		stored  *domain.ContactList
		allowed bool
	}{
		// The row of a contact that has another address by now: that address is not told.
		"already back":       {stored: &domain.ContactList{ContactID: undoHolderID, Email: "moved@example.com", ListID: "news", Status: active, UpdatedAt: at}, allowed: true},
		"no row":             {},
		"removed":            {stored: removed},
		"unsubscribed again": {stored: listRow("news", domain.ContactListStatusUnsubscribed)},
		"bounced":            {stored: listRow("news", domain.ContactListStatusBounced)},
		"complained":         {stored: listRow("news", domain.ContactListStatusComplained)},
		"waiting":            {stored: listRow("news", pending)},
	} {
		t.Run("nothing written: "+name, func(t *testing.T) {
			f := newSendingListsFixture(t, news)
			undo(f, "news", holder, false)
			f.reads(undoHolderID, "news", tt.stored)
			row, err := f.svc.ResubscribeWithToken(context.Background(), request(t, "news", holder))
			if !tt.allowed {
				assert.ErrorIs(t, err, domain.ErrResubscribeNotAllowed)
				assert.Nil(t, row)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, &domain.ContactList{Email: email, ListID: "news", ListName: "News", Status: active, UpdatedAt: at}, row)
		})
	}

	t.Run("a link that is not valid writes nothing", func(t *testing.T) {
		f := newSendingListsFixture(t, vip, news)
		unsigned := request(t, "vip", holder)
		unsigned.EmailHMAC = "wrong"
		_, err := f.svc.ResubscribeWithToken(context.Background(), unsigned)
		assert.ErrorContains(t, err, "invalid email verification")

		other := request(t, "vip", holder)
		other.ListID = "news"
		_, err = f.svc.ResubscribeWithToken(context.Background(), other)
		assert.ErrorIs(t, err, domain.ErrResubscribeTokenInvalid)

		expired := request(t, "vip", holder)
		expired.Token, err = domain.MintResubscribeTokenAt(sendingListsSecret, ws, email, "vip", []domain.ListUnsubscription{holder}, time.Now().UTC().Add(-2*time.Hour))
		require.NoError(t, err)
		_, err = f.svc.ResubscribeWithToken(context.Background(), expired)
		assert.ErrorIs(t, err, domain.ErrResubscribeTokenExpired)

		_, err = f.svc.ResubscribeWithToken(context.Background(), request(t, "deleted", holder))
		var notFound *domain.ErrListNotFound
		assert.ErrorAs(t, err, &notFound)
	})
	t.Run("failures keep their cause", func(t *testing.T) {
		f := newSendingListsFixture(t, news)
		undo(f, "news", holder, false).Return(false, domain.ErrSendingDraining)
		_, err := f.svc.ResubscribeWithToken(context.Background(), request(t, "news", holder))
		assert.ErrorIs(t, err, domain.ErrSendingDraining)

		f = newSendingListsFixture(t, news)
		undo(f, "news", holder, false)
		f.reads(undoHolderID, "news", nil).Return(nil, boom)
		_, err = f.svc.ResubscribeWithToken(context.Background(), request(t, "news", holder))
		assert.ErrorIs(t, err, boom)
	})
}
