package service

import (
	"context"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

func TestWebAnalyticsContactVisitsService(t *testing.T) {
	ctx := context.Background()
	both := domain.UserPermissions{
		domain.PermissionResourceWebAnalytics: {Read: true},
		domain.PermissionResourceContacts:     {Read: true},
	}
	enabled := &domain.Workspace{ID: "ws", Settings: domain.WorkspaceSettings{WebAnalytics: &domain.WebAnalyticsSettings{Enabled: true}}}

	type deps struct {
		svc       *WebAnalyticsContactVisitsService
		repo      *mocks.MockWebAnalyticsContactVisitsRepository
		workspace *mocks.MockWorkspaceRepository
		contacts  *mocks.MockContactRepository
	}
	setup := func(t *testing.T, perms domain.UserPermissions) deps {
		ctrl := gomock.NewController(t)
		repo := mocks.NewMockWebAnalyticsContactVisitsRepository(ctrl)
		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		auth := mocks.NewMockAuthService(ctrl)
		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").
			Return(ctx, &domain.User{ID: "u1"}, &domain.UserWorkspace{UserID: "u1", WorkspaceID: "ws", Role: "member", Permissions: perms}, nil)
		contacts := mocks.NewMockContactRepository(ctrl)
		return deps{svc: NewWebAnalyticsContactVisitsService(repo, workspaceRepo, contacts, auth), repo: repo, workspace: workspaceRepo, contacts: contacts}
	}
	visits := domain.ContactVisitsRequest{WorkspaceID: "ws", Email: "Ann@Example.com", Filter: domain.ContactVisitsFilterAll, Limit: 20}
	pages := domain.ContactSessionPagesRequest{WorkspaceID: "ws", Email: "Ann@Example.com", SessionID: "0190d5a4-1c2b-7000-8000-000000000001", SessionDate: "2026-11-03"}

	for name, perms := range map[string]domain.UserPermissions{
		"web_analytics.read": {domain.PermissionResourceContacts: {Read: true}},
		"contacts.read":      {domain.PermissionResourceWebAnalytics: {Read: true}},
	} {
		t.Run("refused without "+name, func(t *testing.T) {
			d := setup(t, perms)
			_, err := d.svc.ContactVisits(ctx, visits)
			var permErr *domain.PermissionError
			require.ErrorAs(t, err, &permErr)
			assert.Equal(t, domain.PermissionTypeRead, permErr.Permission)

			d = setup(t, perms)
			_, err = d.svc.ContactSessionPages(ctx, pages)
			require.ErrorAs(t, err, &permErr)
		})
	}

	for name, ws := range map[string]*domain.Workspace{
		"settings absent": {ID: "ws"},
		"disabled":        {ID: "ws", Settings: domain.WorkspaceSettings{WebAnalytics: &domain.WebAnalyticsSettings{Enabled: false}}},
	} {
		t.Run("web analytics "+name+": the dedicated error", func(t *testing.T) {
			d := setup(t, both)
			d.workspace.EXPECT().GetByID(gomock.Any(), "ws").Return(ws, nil)
			_, err := d.svc.ContactVisits(ctx, visits)
			require.ErrorIs(t, err, domain.ErrWebAnalyticsNotEnabled)
		})
	}

	t.Run("workspace read error returned", func(t *testing.T) {
		d := setup(t, both)
		d.workspace.EXPECT().GetByID(gomock.Any(), "ws").Return(nil, errors.New("db down"))
		_, err := d.svc.ContactSessionPages(ctx, pages)
		require.ErrorContains(t, err, "db down")
	})

	const contactID = "0190d5a4-1c2b-4000-8000-0000000000a1"
	ann := &domain.Contact{ID: contactID, Email: "ann@example.com"}

	for _, given := range []string{"", "Ann@Example.com"} {
		t.Run("designated by its id, given the address "+given+": the id reaches the repository", func(t *testing.T) {
			d := setup(t, both)
			d.workspace.EXPECT().GetByID(gomock.Any(), "ws").Return(enabled, nil)
			d.contacts.EXPECT().GetContactByID(gomock.Any(), "ws", contactID).Return(ann, nil)
			d.repo.EXPECT().ContactVisitsSummary(gomock.Any(), "ws", contactID).Return(&domain.ContactVisitsSummary{}, nil)
			d.repo.EXPECT().ListContactSessions(gomock.Any(), "ws", contactID, "all", 20, "").Return(nil, "", nil)
			req := visits
			req.ContactID, req.Email = contactID, given
			_, err := d.svc.ContactVisits(ctx, req)
			require.NoError(t, err)

			d = setup(t, both)
			d.workspace.EXPECT().GetByID(gomock.Any(), "ws").Return(enabled, nil)
			d.contacts.EXPECT().GetContactByID(gomock.Any(), "ws", contactID).Return(ann, nil)
			d.repo.EXPECT().ContactSessionPages(gomock.Any(), "ws", contactID, "2026-11-03", pages.SessionID).Return(&domain.ContactSessionPagesResponse{}, nil)
			pagesReq := pages
			pagesReq.ContactID, pagesReq.Email = contactID, given
			_, err = d.svc.ContactSessionPages(ctx, pagesReq)
			require.NoError(t, err)
		})
	}

	t.Run("an id nobody has: contact not found, nothing read", func(t *testing.T) {
		d := setup(t, both)
		d.workspace.EXPECT().GetByID(gomock.Any(), "ws").Return(enabled, nil)
		d.contacts.EXPECT().GetContactByID(gomock.Any(), "ws", contactID).Return(nil, domain.ErrContactNotFound)
		req := visits
		req.ContactID, req.Email = contactID, ""
		_, err := d.svc.ContactVisits(ctx, req)
		require.ErrorIs(t, err, domain.ErrContactNotFound)

		d = setup(t, both)
		d.workspace.EXPECT().GetByID(gomock.Any(), "ws").Return(enabled, nil)
		d.contacts.EXPECT().GetContactByID(gomock.Any(), "ws", contactID).Return(nil, domain.ErrContactNotFound)
		pagesReq := pages
		pagesReq.ContactID, pagesReq.Email = contactID, ""
		_, err = d.svc.ContactSessionPages(ctx, pagesReq)
		require.ErrorIs(t, err, domain.ErrContactNotFound)
	})

	t.Run("an id and the address of another contact: a conflict, nothing read", func(t *testing.T) {
		var conflict *domain.ErrContactIdentityConflict

		d := setup(t, both)
		d.workspace.EXPECT().GetByID(gomock.Any(), "ws").Return(enabled, nil)
		d.contacts.EXPECT().GetContactByID(gomock.Any(), "ws", contactID).Return(ann, nil)
		req := visits
		req.ContactID, req.Email = contactID, "bob@example.com"
		_, err := d.svc.ContactVisits(ctx, req)
		require.ErrorAs(t, err, &conflict)

		d = setup(t, both)
		d.workspace.EXPECT().GetByID(gomock.Any(), "ws").Return(enabled, nil)
		d.contacts.EXPECT().GetContactByID(gomock.Any(), "ws", contactID).Return(ann, nil)
		pagesReq := pages
		pagesReq.ContactID, pagesReq.Email = contactID, "bob@example.com"
		_, err = d.svc.ContactSessionPages(ctx, pagesReq)
		require.ErrorAs(t, err, &conflict)
	})

	t.Run("first page: email normalized, summary and sessions", func(t *testing.T) {
		d := setup(t, both)
		d.workspace.EXPECT().GetByID(gomock.Any(), "ws").Return(enabled, nil)
		summary := &domain.ContactVisitsSummary{Sessions: 2}
		d.repo.EXPECT().ContactVisitsSummary(gomock.Any(), "ws", "ann@example.com").Return(summary, nil)
		d.repo.EXPECT().ListContactSessions(gomock.Any(), "ws", "ann@example.com", "all", 20, "").
			Return([]domain.ContactVisitSession{{ID: "s1"}}, "next", nil)

		got, err := d.svc.ContactVisits(ctx, visits)
		require.NoError(t, err)
		assert.Same(t, summary, got.Summary)
		assert.Equal(t, []domain.ContactVisitSession{{ID: "s1"}}, got.Sessions)
		assert.Equal(t, "next", got.NextCursor)
	})

	t.Run("a later page: no summary", func(t *testing.T) {
		d := setup(t, both)
		d.workspace.EXPECT().GetByID(gomock.Any(), "ws").Return(enabled, nil)
		d.repo.EXPECT().ContactVisitsSummary(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		d.repo.EXPECT().ListContactSessions(gomock.Any(), "ws", "ann@example.com", "goal", 20, "cur").
			Return([]domain.ContactVisitSession{}, "", nil)

		req := visits
		req.Cursor, req.Filter = "cur", domain.ContactVisitsFilterGoal
		got, err := d.svc.ContactVisits(ctx, req)
		require.NoError(t, err)
		assert.Nil(t, got.Summary)
	})

	t.Run("repository error returned", func(t *testing.T) {
		d := setup(t, both)
		d.workspace.EXPECT().GetByID(gomock.Any(), "ws").Return(enabled, nil)
		d.repo.EXPECT().ContactVisitsSummary(gomock.Any(), "ws", "ann@example.com").Return(nil, errors.New("boom"))
		_, err := d.svc.ContactVisits(ctx, visits)
		require.ErrorContains(t, err, "boom")
	})

	t.Run("session pages: email normalized before the repository call", func(t *testing.T) {
		d := setup(t, both)
		d.workspace.EXPECT().GetByID(gomock.Any(), "ws").Return(enabled, nil)
		want := &domain.ContactSessionPagesResponse{}
		d.repo.EXPECT().ContactSessionPages(gomock.Any(), "ws", "ann@example.com", "2026-11-03", pages.SessionID).Return(want, nil)

		got, err := d.svc.ContactSessionPages(ctx, pages)
		require.NoError(t, err)
		assert.Same(t, want, got)
	})
}
