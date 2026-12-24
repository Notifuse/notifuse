package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupCustomEventTest(t *testing.T) (*mocks.MockWorkspaceRepository, *customEventRepository, sqlmock.Sqlmock, *sql.DB, func()) {
	ctrl := gomock.NewController(t)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)

	// Create a real DB connection with sqlmock
	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	repo := NewCustomEventRepository(mockWorkspaceRepo)

	// Set up cleanup function
	cleanup := func() {
		_ = db.Close()
		ctrl.Finish()
	}

	return mockWorkspaceRepo, repo.(*customEventRepository), mock, db, cleanup
}

const (
	customEventContactID      = "0198c0de-0000-7000-8000-00000000000a"
	customEventOtherContactID = "0198c0de-0000-7000-8000-00000000000b"
)

// contactFound is what an upsert answers: the id and the address of the contact the event
// was written to, or nothing when the contact it designates does not exist.
func contactFound(found bool) *sqlmock.Rows {
	rows := sqlmock.NewRows([]string{"id", "email"})
	if found {
		return rows.AddRow(customEventContactID, "user@example.com")
	}
	return rows.AddRow(nil, nil)
}

func TestCustomEventRepository_Upsert(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	now := time.Now()

	event := &domain.CustomEvent{
		ExternalID: "order_12345",
		Email:      "user@example.com",
		EventName:  "orders/fulfilled",
		Properties: map[string]interface{}{
			"total":    99.99,
			"items":    3,
			"currency": "USD",
		},
		OccurredAt: now,
		Source:     "api",
	}

	t.Run("successful create", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		propertiesJSON, _ := json.Marshal(event.Properties)

		mock.ExpectQuery(`INSERT INTO custom_events`).
			WithArgs(
				event.EventName,
				event.ExternalID,
				event.Email,
				propertiesJSON,
				event.OccurredAt,
				event.Source,
				event.IntegrationID,
				event.GoalName,
				event.GoalType,
				event.GoalValue,
				event.DeletedAt,
				sqlmock.AnyArg(),
				sqlmock.AnyArg(),
				true,
			).
			WillReturnRows(contactFound(true))

		err := repo.Upsert(ctx, workspaceID, event)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	// The statement answers with the contact it wrote the event to, which an event given by
	// id alone, or deleted where it is stored, cannot state itself.
	t.Run("the event carries the id and the address of the contact it was written to", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)
		deletedAt := now
		byID := &domain.CustomEvent{
			ExternalID: "order_9", ContactID: customEventContactID, EventName: "orders/fulfilled",
			OccurredAt: now, Source: "api", DeletedAt: &deletedAt,
		}
		mock.ExpectQuery(`INSERT INTO custom_events`).WillReturnRows(contactFound(true))

		require.NoError(t, repo.Upsert(ctx, workspaceID, byID))
		assert.Equal(t, customEventContactID, byID.ContactID)
		assert.Equal(t, "user@example.com", byID.Email)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("successful upsert with integration_id", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		integrationID := "shopify_integration_1"
		eventWithIntegration := &domain.CustomEvent{
			ExternalID:    "webhook_123",
			Email:         "user@example.com",
			EventName:     "customers/create",
			Properties:    map[string]interface{}{},
			OccurredAt:    now,
			Source:        "integration",
			IntegrationID: &integrationID,
		}

		propertiesJSON, _ := json.Marshal(eventWithIntegration.Properties)

		mock.ExpectQuery(`INSERT INTO custom_events`).
			WithArgs(
				eventWithIntegration.EventName,
				eventWithIntegration.ExternalID,
				eventWithIntegration.Email,
				propertiesJSON,
				eventWithIntegration.OccurredAt,
				eventWithIntegration.Source,
				eventWithIntegration.IntegrationID,
				eventWithIntegration.GoalName,
				eventWithIntegration.GoalType,
				eventWithIntegration.GoalValue,
				eventWithIntegration.DeletedAt,
				sqlmock.AnyArg(),
				sqlmock.AnyArg(),
				true,
			).
			WillReturnRows(contactFound(true))

		err := repo.Upsert(ctx, workspaceID, eventWithIntegration)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.Upsert(ctx, workspaceID, event)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("execution error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		propertiesJSON, _ := json.Marshal(event.Properties)

		mock.ExpectQuery(`INSERT INTO custom_events`).
			WithArgs(
				event.EventName,
				event.ExternalID,
				event.Email,
				propertiesJSON,
				event.OccurredAt,
				event.Source,
				event.IntegrationID,
				event.GoalName,
				event.GoalType,
				event.GoalValue,
				event.DeletedAt,
				sqlmock.AnyArg(),
				sqlmock.AnyArg(),
				true,
			).
			WillReturnError(errors.New("execution error"))

		err := repo.Upsert(ctx, workspaceID, event)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to upsert custom event")
	})
}

func TestCustomEventRepository_BatchUpsert(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	now := time.Now()

	events := []*domain.CustomEvent{
		{
			ExternalID: "event_1",
			Email:      "user1@example.com",
			EventName:  "orders/fulfilled",
			Properties: map[string]interface{}{"total": 99.99},
			OccurredAt: now,
			Source:     "api",
		},
		{
			ExternalID: "event_2",
			Email:      "user2@example.com",
			EventName:  "payment.succeeded",
			Properties: map[string]interface{}{"amount": 50.00},
			OccurredAt: now,
			Source:     "integration",
		},
	}

	t.Run("successful batch upsert", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectBegin()

		for _, event := range events {
			propertiesJSON, _ := json.Marshal(event.Properties)
			mock.ExpectQuery(`INSERT INTO custom_events`).
				WithArgs(
					event.EventName,
					event.ExternalID,
					event.Email,
					propertiesJSON,
					event.OccurredAt,
					event.Source,
					event.IntegrationID,
					event.GoalName,
					event.GoalType,
					event.GoalValue,
					event.DeletedAt,
					sqlmock.AnyArg(),
					sqlmock.AnyArg(),
					true,
				).
				WillReturnRows(contactFound(true))
		}

		mock.ExpectCommit()

		err := repo.BatchUpsert(ctx, workspaceID, events)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.BatchUpsert(ctx, workspaceID, events)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("begin transaction error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectBegin().WillReturnError(errors.New("begin error"))

		err := repo.BatchUpsert(ctx, workspaceID, events)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to begin transaction")
	})

	t.Run("execution error triggers rollback", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectBegin()

		// First event succeeds
		propertiesJSON, _ := json.Marshal(events[0].Properties)
		mock.ExpectQuery(`INSERT INTO custom_events`).
			WithArgs(
				events[0].EventName,
				events[0].ExternalID,
				events[0].Email,
				propertiesJSON,
				events[0].OccurredAt,
				events[0].Source,
				events[0].IntegrationID,
				events[0].GoalName,
				events[0].GoalType,
				events[0].GoalValue,
				events[0].DeletedAt,
				sqlmock.AnyArg(),
				sqlmock.AnyArg(),
				true,
			).
			WillReturnRows(contactFound(true))

		// Second event fails
		propertiesJSON2, _ := json.Marshal(events[1].Properties)
		mock.ExpectQuery(`INSERT INTO custom_events`).
			WithArgs(
				events[1].EventName,
				events[1].ExternalID,
				events[1].Email,
				propertiesJSON2,
				events[1].OccurredAt,
				events[1].Source,
				events[1].IntegrationID,
				events[1].GoalName,
				events[1].GoalType,
				events[1].GoalValue,
				events[1].DeletedAt,
				sqlmock.AnyArg(),
				sqlmock.AnyArg(),
				true,
			).
			WillReturnError(errors.New("execution error"))

		mock.ExpectRollback()

		err := repo.BatchUpsert(ctx, workspaceID, events)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to upsert event")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestCustomEventRepository_GetByID(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	eventName := "orders/fulfilled"
	externalID := "order_12345"
	now := time.Now()

	t.Run("successful retrieval", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		properties := map[string]interface{}{"total": 99.99, "items": 3}
		propertiesJSON, _ := json.Marshal(properties)

		rows := sqlmock.NewRows([]string{
			"event_name", "external_id", "contact_id", "email", "properties",
			"occurred_at", "source", "integration_id",
			"goal_name", "goal_type", "goal_value", "deleted_at",
			"created_at", "updated_at",
		}).AddRow(
			eventName, externalID, customEventContactID, "user@example.com", propertiesJSON,
			now, "api", nil,
			nil, nil, nil, nil,
			now, now,
		)

		mock.ExpectQuery(`SELECT (.+) FROM custom_events e JOIN contacts c ON c.id = e.contact_id WHERE e.event_name = \$1 AND e.external_id = \$2 AND e.deleted_at IS NULL`).
			WithArgs(eventName, externalID).
			WillReturnRows(rows)

		result, err := repo.GetByID(ctx, workspaceID, eventName, externalID)
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, eventName, result.EventName)
		assert.Equal(t, externalID, result.ExternalID)
		assert.Equal(t, customEventContactID, result.ContactID)
		assert.Equal(t, "user@example.com", result.Email, "the email is the one the contact holds")
		assert.Equal(t, 99.99, result.Properties["total"])
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("not found", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`SELECT (.+) FROM custom_events e JOIN contacts c ON c.id = e.contact_id WHERE e.event_name = \$1 AND e.external_id = \$2 AND e.deleted_at IS NULL`).
			WithArgs(eventName, externalID).
			WillReturnError(sql.ErrNoRows)

		result, err := repo.GetByID(ctx, workspaceID, eventName, externalID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "custom event not found")
		assert.Nil(t, result)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		result, err := repo.GetByID(ctx, workspaceID, eventName, externalID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
		assert.Nil(t, result)
	})
}

func TestCustomEventRepository_ListByContact(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "user@example.com"
	limit := 50
	offset := 0
	now := time.Now()

	t.Run("successful list with results", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		properties1 := map[string]interface{}{"total": 99.99}
		properties2 := map[string]interface{}{"amount": 50.00}
		json1, _ := json.Marshal(properties1)
		json2, _ := json.Marshal(properties2)

		rows := sqlmock.NewRows([]string{
			"event_name", "external_id", "contact_id", "email", "properties",
			"occurred_at", "source", "integration_id",
			"goal_name", "goal_type", "goal_value", "deleted_at",
			"created_at", "updated_at",
		}).
			AddRow("orders/fulfilled", "order_1", customEventContactID, email, json1, now, "api", nil, nil, nil, nil, nil, now, now).
			AddRow("payment.succeeded", "payment_1", customEventContactID, email, json2, now, "integration", nil, nil, nil, nil, nil, now, now)

		mock.ExpectQuery(`SELECT (.+) FROM custom_events e JOIN contacts c ON c.id = e.contact_id WHERE c.email = \$1 AND e.deleted_at IS NULL ORDER BY e.occurred_at DESC LIMIT \$2 OFFSET \$3`).
			WithArgs(email, limit, offset).
			WillReturnRows(rows)

		results, err := repo.ListByContact(ctx, workspaceID, email, limit, offset)
		require.NoError(t, err)
		require.Len(t, results, 2)
		assert.Equal(t, "orders/fulfilled", results[0].EventName)
		assert.Equal(t, "payment.succeeded", results[1].EventName)
		assert.Equal(t, customEventContactID, results[0].ContactID)
		assert.Equal(t, email, results[0].Email)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("successful list with no results", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{
			"event_name", "external_id", "contact_id", "email", "properties",
			"occurred_at", "source", "integration_id",
			"goal_name", "goal_type", "goal_value", "deleted_at",
			"created_at", "updated_at",
		})

		mock.ExpectQuery(`SELECT (.+) FROM custom_events e JOIN contacts c ON c.id = e.contact_id WHERE c.email = \$1 AND e.deleted_at IS NULL ORDER BY e.occurred_at DESC LIMIT \$2 OFFSET \$3`).
			WithArgs(email, limit, offset).
			WillReturnRows(rows)

		results, err := repo.ListByContact(ctx, workspaceID, email, limit, offset)
		require.NoError(t, err)
		require.Empty(t, results)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		results, err := repo.ListByContact(ctx, workspaceID, email, limit, offset)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
		assert.Nil(t, results)
	})

	t.Run("query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`SELECT (.+) FROM custom_events e JOIN contacts c ON c.id = e.contact_id WHERE c.email = \$1 AND e.deleted_at IS NULL ORDER BY e.occurred_at DESC LIMIT \$2 OFFSET \$3`).
			WithArgs(email, limit, offset).
			WillReturnError(errors.New("query error"))

		results, err := repo.ListByContact(ctx, workspaceID, email, limit, offset)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to query custom events")
		assert.Nil(t, results)
	})
}

func TestCustomEventRepository_ListByEventName(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	eventName := "orders/fulfilled"
	limit := 50
	offset := 0
	now := time.Now()

	t.Run("successful list with results", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		properties1 := map[string]interface{}{"total": 99.99}
		properties2 := map[string]interface{}{"total": 149.99}
		json1, _ := json.Marshal(properties1)
		json2, _ := json.Marshal(properties2)

		rows := sqlmock.NewRows([]string{
			"event_name", "external_id", "contact_id", "email", "properties",
			"occurred_at", "source", "integration_id",
			"goal_name", "goal_type", "goal_value", "deleted_at",
			"created_at", "updated_at",
		}).
			AddRow(eventName, "order_1", customEventContactID, "user1@example.com", json1, now, "api", nil, nil, nil, nil, nil, now, now).
			AddRow(eventName, "order_2", customEventOtherContactID, "user2@example.com", json2, now, "api", nil, nil, nil, nil, nil, now, now)

		mock.ExpectQuery(`SELECT (.+) FROM custom_events e JOIN contacts c ON c.id = e.contact_id WHERE e.event_name = \$1 AND e.deleted_at IS NULL ORDER BY e.occurred_at DESC LIMIT \$2 OFFSET \$3`).
			WithArgs(eventName, limit, offset).
			WillReturnRows(rows)

		results, err := repo.ListByEventName(ctx, workspaceID, eventName, limit, offset)
		require.NoError(t, err)
		require.Len(t, results, 2)
		assert.Equal(t, "order_1", results[0].ExternalID)
		assert.Equal(t, "order_2", results[1].ExternalID)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		results, err := repo.ListByEventName(ctx, workspaceID, eventName, limit, offset)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
		assert.Nil(t, results)
	})
}

func TestCustomEventRepository_DeleteForEmail(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "user@example.com"

	t.Run("successful delete", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`DELETE FROM custom_events WHERE contact_id = \(SELECT designated\.id FROM contacts designated WHERE designated\.email = \$1\)`).
			WithArgs(email).
			WillReturnResult(sqlmock.NewResult(0, 3))

		err := repo.DeleteForEmail(ctx, workspaceID, email)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.DeleteForEmail(ctx, workspaceID, email)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("execution error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`DELETE FROM custom_events WHERE contact_id = \(SELECT designated\.id FROM contacts designated WHERE designated\.email = \$1\)`).
			WithArgs(email).
			WillReturnError(errors.New("delete error"))

		err := repo.DeleteForEmail(ctx, workspaceID, email)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete custom events")
	})
}

// A nil Properties map is the caller saying nothing about properties; an empty map
// is the caller emptying them. json.Marshal flattens the first into the literal
// null and the second into {}, so the distinction has to travel as its own
// parameter rather than inside the payload.
func TestCustomEventRepository_Upsert_OmittedPropertiesPreserveTheStoredRow(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	now := time.Now()

	t.Run("nil properties send an inert payload and do not claim the column", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)

		event := &domain.CustomEvent{
			ExternalID: "order_12345",
			Email:      "user@example.com",
			EventName:  "orders/fulfilled",
			OccurredAt: now,
			Source:     "api",
		}

		mock.ExpectQuery(`properties = CASE WHEN`).
			WithArgs(
				event.EventName,
				event.ExternalID,
				event.Email,
				[]byte("{}"),
				event.OccurredAt,
				event.Source,
				event.IntegrationID,
				event.GoalName,
				event.GoalType,
				event.GoalValue,
				event.DeletedAt,
				sqlmock.AnyArg(),
				sqlmock.AnyArg(),
				false,
			).
			WillReturnRows(contactFound(true))

		require.NoError(t, repo.Upsert(ctx, workspaceID, event))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an explicit empty map still claims the column", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)

		event := &domain.CustomEvent{
			ExternalID: "order_12345",
			Email:      "user@example.com",
			EventName:  "orders/fulfilled",
			Properties: map[string]interface{}{},
			OccurredAt: now,
			Source:     "api",
		}

		mock.ExpectQuery(`properties = CASE WHEN`).
			WithArgs(
				event.EventName,
				event.ExternalID,
				event.Email,
				[]byte("{}"),
				event.OccurredAt,
				event.Source,
				event.IntegrationID,
				event.GoalName,
				event.GoalType,
				event.GoalValue,
				event.DeletedAt,
				sqlmock.AnyArg(),
				sqlmock.AnyArg(),
				true,
			).
			WillReturnRows(contactFound(true))

		require.NoError(t, repo.Upsert(ctx, workspaceID, event))
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// integration_id already arrives as a faithful *string, so it only needs the
// COALESCE its goal_* neighbours in the same clause already have: an API upsert
// that never mentions the integration must not unlink the event from it.
func TestCustomEventRepository_Upsert_OmittedIntegrationIDIsCoalesced(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"

	mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)

	event := &domain.CustomEvent{
		ExternalID: "order_12345",
		Email:      "user@example.com",
		EventName:  "orders/fulfilled",
		Properties: map[string]interface{}{"total": 1},
		OccurredAt: time.Now(),
		Source:     "api",
	}

	mock.ExpectQuery(`integration_id = COALESCE\(EXCLUDED\.integration_id, custom_events\.integration_id\)`).
		WillReturnRows(contactFound(true))

	require.NoError(t, repo.Upsert(ctx, workspaceID, event))
	require.NoError(t, mock.ExpectationsWereMet())
}

// The batch import path writes through the same ON CONFLICT clause, and the public
// batch-import examples omit properties entirely.
func TestCustomEventRepository_BatchUpsert_OmittedPropertiesPreserveTheStoredRow(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	now := time.Now()

	mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)

	events := []*domain.CustomEvent{
		{
			ExternalID: "order_1",
			Email:      "user@example.com",
			EventName:  "orders/fulfilled",
			OccurredAt: now,
			Source:     "import",
		},
		{
			ExternalID: "order_2",
			Email:      "user@example.com",
			EventName:  "orders/fulfilled",
			Properties: map[string]interface{}{"total": 12},
			OccurredAt: now,
			Source:     "import",
		},
	}

	mock.ExpectBegin()
	mock.ExpectQuery(`properties = CASE WHEN`).
		WithArgs(
			events[0].EventName, events[0].ExternalID, events[0].Email, []byte("{}"), events[0].OccurredAt,
			events[0].Source, events[0].IntegrationID, events[0].GoalName, events[0].GoalType, events[0].GoalValue,
			events[0].DeletedAt, sqlmock.AnyArg(), sqlmock.AnyArg(), false,
		).
		WillReturnRows(contactFound(true))

	propertiesJSON, err := json.Marshal(events[1].Properties)
	require.NoError(t, err)
	mock.ExpectQuery(`properties = CASE WHEN`).
		WithArgs(
			events[1].EventName, events[1].ExternalID, events[1].Email, propertiesJSON, events[1].OccurredAt,
			events[1].Source, events[1].IntegrationID, events[1].GoalName, events[1].GoalType, events[1].GoalValue,
			events[1].DeletedAt, sqlmock.AnyArg(), sqlmock.AnyArg(), true,
		).
		WillReturnRows(contactFound(true))
	mock.ExpectCommit()

	require.NoError(t, repo.BatchUpsert(ctx, workspaceID, events))
	require.NoError(t, mock.ExpectationsWereMet())
}

// conflictAssignedColumns returns, in order, the columns the ON CONFLICT clause of
// a custom-events upsert rewrites. It reads the statement rather than a database
// because sqlmock never runs the SQL, and which columns a second write is allowed
// to touch is the whole substance of the clause.
func conflictAssignedColumns(t *testing.T, query string) []string {
	t.Helper()

	_, conflict, found := strings.Cut(query, "DO UPDATE SET")
	require.True(t, found, "the upsert must still be an ON CONFLICT ... DO UPDATE")

	assignment := regexp.MustCompile(`^([a-z_]+) =`)
	columns := []string{}
	for _, line := range strings.Split(conflict, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "WHERE ") {
			// The clause's own guard; the assignments end here.
			break
		}
		if match := assignment.FindStringSubmatch(line); match != nil {
			columns = append(columns, match[1])
		}
	}
	return columns
}

// source records where a row came from, and webhook_custom_events_trigger gates
// its entire web-analytics exclusion on it: flip a bridged row's source to 'api'
// and it starts fanning pageview-scale conversions — client-supplied properties
// included — out to third-party subscribers that asked for commerce events.
// Nothing a caller sends is meant to move a row's origin: UpsertCustomEventRequest
// has no source field at all and the service stamps "api" for the insert, while an
// import entry's source describes the entry rather than the resource it names. So
// a conflict leaves the stored origin alone, and this pins the exact set of
// columns a second write may rewrite.
func TestCustomEventRepository_UpsertQuery_ConflictLeavesTheStoredOriginAlone(t *testing.T) {
	assert.Equal(t, []string{
		"contact_id",
		"properties",
		"occurred_at",
		"integration_id",
		"goal_name",
		"goal_type",
		"goal_value",
		"deleted_at",
		"updated_at",
	}, conflictAssignedColumns(t, upsertCustomEventQuery("user@example.com")))

	// A first write still has to record where the row came from.
	insert, _, _ := strings.Cut(upsertCustomEventQuery("user@example.com"), "ON CONFLICT")
	assert.Contains(t, insert, "source", "a brand-new row must still record its origin")
}

// Contacts hold their email normalised, so an address sent with capitals designates the
// contact that holds it in lower case.
func TestCustomEventRepository_ListByContact_NormalisesTheAddress(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()
	mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil)

	mock.ExpectQuery(`WHERE c\.email = \$1 AND e\.deleted_at IS NULL`).
		WithArgs("bob@example.com", 10, 0).
		WillReturnRows(sqlmock.NewRows([]string{"event_name", "external_id", "contact_id", "email", "properties", "occurred_at",
			"source", "integration_id", "goal_name", "goal_type", "goal_value", "deleted_at", "created_at", "updated_at"}))

	_, err := repo.ListByContact(context.Background(), "ws", "Bob@Example.COM", 10, 0)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// A contact designated by its id is matched on the id: its events are found whatever email
// it holds now.
func TestCustomEventRepository_ListByContact_ByID(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()
	mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil)

	now := time.Now()
	mock.ExpectQuery(`FROM custom_events e JOIN contacts c ON c\.id = e\.contact_id WHERE c\.id = \$1::uuid AND e\.deleted_at IS NULL`).
		WithArgs(customEventContactID, 10, 0).
		WillReturnRows(sqlmock.NewRows([]string{"event_name", "external_id", "contact_id", "email", "properties", "occurred_at",
			"source", "integration_id", "goal_name", "goal_type", "goal_value", "deleted_at", "created_at", "updated_at"}).
			AddRow("purchase", "o-1", customEventContactID, "renamed@example.com", []byte(`{}`), now, "api", nil, nil, nil, nil, nil, now, now))

	events, err := repo.ListByContact(context.Background(), "ws", customEventContactID, 10, 0)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, customEventContactID, events[0].ContactID)
	assert.Equal(t, "renamed@example.com", events[0].Email)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCustomEventRepository_DeleteForEmail_ByContactID(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()
	mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil)

	mock.ExpectExec(`DELETE FROM custom_events WHERE contact_id = \$1::uuid`).
		WithArgs(customEventContactID).
		WillReturnResult(sqlmock.NewResult(0, 2))

	require.NoError(t, repo.DeleteForEmail(context.Background(), "ws", customEventContactID))
	require.NoError(t, mock.ExpectationsWereMet())
}

// An event is written from its contact. The statement answers whether that contact exists,
// and writes nothing without one.
func TestCustomEventRepository_Upsert_WritesFromTheContact(t *testing.T) {
	now := time.Now()
	newEvent := func() *domain.CustomEvent {
		return &domain.CustomEvent{
			ExternalID: "order_1", EventName: "purchase", Properties: map[string]interface{}{"total": 1},
			OccurredAt: now, Source: "api",
		}
	}

	t.Run("by the contact that has the event, or else the holder of the email, normalised", func(t *testing.T) {
		mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
		defer cleanup()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil)

		event := newEvent()
		event.Email = "Bob@Example.COM"
		mock.ExpectQuery(`WITH target AS \(\s*SELECT c\.id, c\.email FROM contacts c WHERE c\.id = COALESCE\(\s*\(SELECT o\.id FROM custom_events e JOIN contacts o ON o\.id = e\.contact_id WHERE e\.event_name = \$1 AND e\.external_id = \$2\),\s*\(SELECT h\.id FROM contacts h WHERE h\.email = \$3\)\) FOR KEY SHARE\s*\), written AS \(\s*INSERT INTO custom_events \(\s*event_name, external_id, contact_id,`).
			WithArgs("purchase", "order_1", "bob@example.com", sqlmock.AnyArg(), now, "api", nil, nil, nil, nil, nil,
				sqlmock.AnyArg(), sqlmock.AnyArg(), true).
			WillReturnRows(contactFound(true))

		require.NoError(t, repo.Upsert(context.Background(), "ws", event))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("by its id when the event has one", func(t *testing.T) {
		mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
		defer cleanup()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil)

		event := newEvent()
		event.ContactID = customEventContactID
		event.Email = "bob@example.com"
		mock.ExpectQuery(`SELECT c\.id, c\.email FROM contacts c WHERE c\.id = \$3::uuid FOR KEY SHARE`).
			WithArgs("purchase", "order_1", customEventContactID, sqlmock.AnyArg(), now, "api", nil, nil, nil, nil, nil,
				sqlmock.AnyArg(), sqlmock.AnyArg(), true).
			WillReturnRows(contactFound(true))

		require.NoError(t, repo.Upsert(context.Background(), "ws", event))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a contact that does not exist is reported", func(t *testing.T) {
		mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
		defer cleanup()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil)

		event := newEvent()
		event.Email = "nobody@example.com"
		mock.ExpectQuery(`INSERT INTO custom_events`).WillReturnRows(contactFound(false))

		err := repo.Upsert(context.Background(), "ws", event)
		require.ErrorIs(t, err, domain.ErrContactNotFound)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("the statement ends on the contact it wrote to, or NULLs", func(t *testing.T) {
		query := upsertCustomEventQuery("bob@example.com")
		assert.Regexp(t, `SELECT \$1, \$2, target\.id, `, query, "the row takes its contact from the locked contact")
		assert.Regexp(t, `SELECT \(SELECT id::text FROM target\), \(SELECT email FROM target\)\s*$`, query)
	})
}

func TestCustomEventRepository_HasContact(t *testing.T) {
	const query = `SELECT EXISTS \(SELECT 1 FROM custom_events e JOIN contacts c ON c\.id = e\.contact_id\s+WHERE e\.event_name = \$1 AND e\.external_id = \$2\)$`
	for _, want := range []bool{true, false} {
		t.Run(fmt.Sprintf("answers %t", want), func(t *testing.T) {
			mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
			defer cleanup()
			mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil)
			mock.ExpectQuery(query).WithArgs("purchase", "order_1").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(want))

			got, err := repo.HasContact(context.Background(), "ws", "purchase", "order_1")
			require.NoError(t, err)
			assert.Equal(t, want, got)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
	t.Run("a failure is reported", func(t *testing.T) {
		mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
		defer cleanup()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil)
		mock.ExpectQuery(query).WillReturnError(errors.New("connection lost"))

		_, err := repo.HasContact(context.Background(), "ws", "purchase", "order_1")
		require.EqualError(t, err, "failed to look for the contact of the custom event: connection lost")
	})
}

// An import skips the events whose contact does not exist, and writes the others.
func TestCustomEventRepository_BatchUpsert_SkipsEventsWithoutContact(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()
	mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil)

	now := time.Now()
	events := []*domain.CustomEvent{
		{ExternalID: "gone_1", Email: "nobody@example.com", EventName: "purchase", OccurredAt: now, Source: "api", DeletedAt: &now},
		{ExternalID: "order_2", ContactID: customEventContactID, EventName: "purchase", OccurredAt: now, Source: "api"},
	}

	mock.ExpectBegin()
	// An event given by email targets the contact the stored event has, or else the holder of the email.
	mock.ExpectQuery(`FROM contacts c WHERE c\.id = COALESCE\(\s*\(SELECT o\.id FROM custom_events e JOIN contacts o ON o\.id = e\.contact_id WHERE e\.event_name = \$1 AND e\.external_id = \$2\),\s*\(SELECT h\.id FROM contacts h WHERE h\.email = \$3\)\) FOR KEY SHARE`).
		WithArgs("purchase", "gone_1", "nobody@example.com", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
			sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), false).
		WillReturnRows(contactFound(false))
	mock.ExpectQuery(`FROM contacts c WHERE c\.id = \$3::uuid FOR KEY SHARE`).
		WithArgs("purchase", "order_2", customEventContactID, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
			sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), false).
		WillReturnRows(contactFound(true))
	mock.ExpectCommit()

	require.NoError(t, repo.BatchUpsert(context.Background(), "ws", events))
	require.NoError(t, mock.ExpectationsWereMet())
}

// An immutable source writes its events from their contact too, and never rewrites a row.
func TestCustomEventRepository_BatchInsertNew_WritesFromTheContact(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupCustomEventTest(t)
	defer cleanup()
	mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil)

	now := time.Now()
	events := []*domain.CustomEvent{
		{ExternalID: "conv_1", ContactID: customEventContactID, EventName: "purchase", OccurredAt: now, Source: "web_analytics"},
		{ExternalID: "conv_2", Email: "Bob@Example.COM", EventName: "purchase", OccurredAt: now, Source: "web_analytics"},
	}

	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO custom_events \((.+)\) SELECT \$1, \$2, c\.id, (.+) FROM contacts c WHERE c\.id = \$3::uuid FOR KEY SHARE ON CONFLICT \(event_name, external_id\) DO NOTHING`).
		WithArgs("purchase", "conv_1", customEventContactID, []byte("{}"), now, "web_analytics", nil, nil, nil, nil, nil,
			sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`FROM contacts c WHERE c\.email = \$3 FOR KEY SHARE ON CONFLICT \(event_name, external_id\) DO NOTHING`).
		WithArgs("purchase", "conv_2", "bob@example.com", []byte("{}"), now, "web_analytics", nil, nil, nil, nil, nil,
			sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()

	require.NoError(t, repo.BatchInsertNew(context.Background(), "ws", events))
	require.NoError(t, mock.ExpectationsWereMet())
}
