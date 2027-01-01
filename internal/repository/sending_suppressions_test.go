package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

func TestListSuppressions(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	workspaces := mocks.NewMockWorkspaceRepository(gomock.NewController(t))
	workspaces.EXPECT().GetConnection(gomock.Any(), "ws1").Return(db, nil).Times(3)
	repo, at := NewSendingRepository(workspaces), time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	columns := []string{"cause", "active", "suppressed_at", "origin", "lifted_at", "lifted_origin", "lifted_by"}
	const query = `FROM suppressions WHERE address_hash = contact_opt_out_hash\(\$1\)`

	mock.ExpectQuery(query).WithArgs("ada@example.com").WillReturnRows(sqlmock.NewRows(columns).
		AddRow("complaint", true, at, "provider_webhook", nil, nil, nil).
		AddRow("soft_bounce", false, at, "soft_bounce_threshold", at, "manual", "owner"))
	found, err := repo.ListSuppressions(context.Background(), "ws1", "ada@example.com")
	require.NoError(t, err)
	assert.Equal(t, []domain.Suppression{
		{Cause: domain.SuppressionCauseComplaint, Active: true, SuppressedAt: &at, Origin: "provider_webhook"},
		{Cause: domain.SuppressionCauseSoftBounce, SuppressedAt: &at, Origin: "soft_bounce_threshold", LiftedAt: &at, LiftedOrigin: "manual", LiftedBy: "owner"},
	}, found)

	down := errors.New("connection refused")
	mock.ExpectQuery(query).WillReturnError(down)
	_, err = repo.ListSuppressions(context.Background(), "ws1", "ada@example.com")
	assert.ErrorIs(t, err, down)
	mock.ExpectQuery(query).WillReturnRows(sqlmock.NewRows(columns).AddRow("complaint", "maybe", at, nil, nil, nil, nil))
	_, err = repo.ListSuppressions(context.Background(), "ws1", "ada@example.com")
	assert.ErrorContains(t, err, "failed to read a suppression")
}
