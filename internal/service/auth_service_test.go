package service

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang-jwt/jwt/v5"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
)

func setupAuthTest(t *testing.T) (
	*mocks.MockAuthRepository,
	*mocks.MockWorkspaceRepository,
	*pkgmocks.MockLogger,
	*AuthService,
) {
	ctrl := gomock.NewController(t)
	mockAuthRepo := mocks.NewMockAuthRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	// Generate test JWT secret (32 bytes minimum for HS256)
	jwtSecret := []byte("test-jwt-secret-key-1234567890123456")

	service := NewAuthService(AuthServiceConfig{
		Repository:          mockAuthRepo,
		WorkspaceRepository: mockWorkspaceRepo,
		GetSecret: func() ([]byte, error) {
			return jwtSecret, nil
		},
		Logger: mockLogger,
	})

	return mockAuthRepo, mockWorkspaceRepo, mockLogger, service
}

func TestAuthService_AuthenticateUserFromContext(t *testing.T) {
	mockAuthRepo, _, mockLogger, service := setupAuthTest(t)

	userID := "user123"
	sessionID := "session123"

	t.Run("successful authentication with user type", func(t *testing.T) {
		user := &domain.User{
			ID:    userID,
			Email: "test@example.com",
			Type:  domain.UserTypeUser,
		}

		expiresAt := time.Now().Add(1 * time.Hour)

		ctx := context.WithValue(
			context.WithValue(
				context.WithValue(
					context.Background(),
					domain.UserIDKey,
					userID,
				),
				domain.SessionIDKey,
				sessionID,
			),
			domain.UserTypeKey,
			string(domain.UserTypeUser),
		)

		mockAuthRepo.EXPECT().
			GetSessionByID(ctx, sessionID, userID).
			Return(&domain.SessionAuth{ExpiresAt: expiresAt}, nil)

		mockAuthRepo.EXPECT().
			GetUserByID(ctx, userID).
			Return(user, nil)

		result, err := service.AuthenticateUserFromContext(ctx)

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, userID, result.ID)
	})

	t.Run("successful authentication with API key type", func(t *testing.T) {
		user := &domain.User{
			ID:    userID,
			Email: "test@example.com",
			Type:  domain.UserTypeAPIKey,
		}

		ctx := context.WithValue(
			context.WithValue(
				context.Background(),
				domain.UserIDKey,
				userID,
			),
			domain.UserTypeKey,
			string(domain.UserTypeAPIKey),
		)

		mockAuthRepo.EXPECT().
			GetUserByID(ctx, userID).
			Return(user, nil)

		result, err := service.AuthenticateUserFromContext(ctx)

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, userID, result.ID)
	})

	// Revoking an API key deletes its user row, and that delete is the whole of
	// the revocation: the token carries no jti, has no denylist, and stays signed
	// and valid for ten years. So a missing user row on the API-key branch means
	// "this key was revoked", and it has to be typed for a handler to answer 401
	// instead of collapsing it into a 500 that reads as "our server is broken".
	t.Run("a deleted API key user is a revoked key, not an unclassifiable error", func(t *testing.T) {
		ctx := context.WithValue(
			context.WithValue(
				context.Background(),
				domain.UserIDKey,
				userID,
			),
			domain.UserTypeKey,
			string(domain.UserTypeAPIKey),
		)

		mockAuthRepo.EXPECT().
			GetUserByID(ctx, userID).
			Return(nil, sql.ErrNoRows)

		result, err := service.AuthenticateUserFromContext(ctx)

		require.Error(t, err)
		require.Nil(t, result)
		require.ErrorIs(t, err, domain.ErrAPIKeyRevoked)
		// The underlying cause survives for logs and for anything still matching
		// on it.
		require.ErrorIs(t, err, ErrUserNotFound)
	})

	// A database that could not answer is not a revoked key. Only a proven
	// authentication failure may reach the client as 401: the console discards
	// its stored token on any 401, and an API client is told to re-issue a
	// credential that is perfectly good.
	t.Run("a failed lookup is not reported as a revoked key", func(t *testing.T) {
		mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
		mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

		ctx := context.WithValue(
			context.WithValue(
				context.Background(),
				domain.UserIDKey,
				userID,
			),
			domain.UserTypeKey,
			string(domain.UserTypeAPIKey),
		)

		mockAuthRepo.EXPECT().
			GetUserByID(ctx, userID).
			Return(nil, errors.New("pq: sorry, too many clients already"))

		result, err := service.AuthenticateUserFromContext(ctx)

		require.Error(t, err)
		require.Nil(t, result)
		require.NotErrorIs(t, err, domain.ErrAPIKeyRevoked)
	})

	// An API key token is a bearer credential with no session behind it, so it may
	// only ever stand for an API key account. Naming a regular user must not make it
	// that user's session.
	t.Run("an API key token naming a regular user is refused", func(t *testing.T) {
		ctx := context.WithValue(
			context.WithValue(
				context.Background(),
				domain.UserIDKey,
				userID,
			),
			domain.UserTypeKey,
			string(domain.UserTypeAPIKey),
		)

		mockAuthRepo.EXPECT().
			GetUserByID(ctx, userID).
			Return(&domain.User{ID: userID, Email: "owner@example.com", Type: domain.UserTypeUser}, nil)

		result, err := service.AuthenticateUserFromContext(ctx)

		require.Error(t, err)
		require.Nil(t, result)
		// Answered like a key whose account is gone: the credential is dead.
		require.ErrorIs(t, err, domain.ErrAPIKeyRevoked)
		require.ErrorIs(t, err, ErrUserNotFound)
	})

	t.Run("a session token naming an API key user is refused", func(t *testing.T) {
		mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
		mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

		expiresAt := time.Now().Add(1 * time.Hour)
		ctx := context.WithValue(
			context.WithValue(
				context.WithValue(
					context.Background(),
					domain.UserIDKey,
					userID,
				),
				domain.SessionIDKey,
				sessionID,
			),
			domain.UserTypeKey,
			string(domain.UserTypeUser),
		)

		mockAuthRepo.EXPECT().
			GetSessionByID(ctx, sessionID, userID).
			Return(&domain.SessionAuth{ExpiresAt: expiresAt}, nil)
		mockAuthRepo.EXPECT().
			GetUserByID(ctx, userID).
			Return(&domain.User{ID: userID, Email: "key@example.com", Type: domain.UserTypeAPIKey}, nil)

		result, err := service.AuthenticateUserFromContext(ctx)

		require.Error(t, err)
		require.Nil(t, result)
		require.ErrorIs(t, err, ErrUserNotFound)
	})

	t.Run("missing user_id in context", func(t *testing.T) {
		ctx := context.WithValue(
			context.WithValue(
				context.Background(),
				domain.SessionIDKey,
				sessionID,
			),
			domain.UserTypeKey,
			string(domain.UserTypeUser),
		)

		result, err := service.AuthenticateUserFromContext(ctx)

		require.Error(t, err)
		require.ErrorIs(t, err, ErrUserNotFound)
		require.ErrorIs(t, err, domain.ErrSessionAuthFailed)
		require.Nil(t, result)
	})

	t.Run("missing user type in context", func(t *testing.T) {
		ctx := context.WithValue(
			context.Background(),
			domain.UserIDKey,
			userID,
		)

		result, err := service.AuthenticateUserFromContext(ctx)

		require.Error(t, err)
		require.ErrorIs(t, err, ErrUserNotFound)
		require.ErrorIs(t, err, domain.ErrSessionAuthFailed)
		require.Nil(t, result)
	})

	t.Run("missing session_id in context for user type", func(t *testing.T) {
		ctx := context.WithValue(
			context.WithValue(
				context.Background(),
				domain.UserIDKey,
				userID,
			),
			domain.UserTypeKey,
			string(domain.UserTypeUser),
		)

		result, err := service.AuthenticateUserFromContext(ctx)

		require.Error(t, err)
		require.ErrorIs(t, err, ErrUserNotFound)
		require.ErrorIs(t, err, domain.ErrSessionAuthFailed)
		require.Nil(t, result)
	})

	t.Run("invalid user type in context", func(t *testing.T) {
		ctx := context.WithValue(
			context.WithValue(
				context.Background(),
				domain.UserIDKey,
				userID,
			),
			domain.UserTypeKey,
			"invalid_type",
		)

		result, err := service.AuthenticateUserFromContext(ctx)

		require.Error(t, err)
		require.ErrorIs(t, err, ErrUserNotFound)
		require.ErrorIs(t, err, domain.ErrSessionAuthFailed)
		require.Nil(t, result)
	})
}

func TestAuthService_AuthenticateUserForWorkspace(t *testing.T) {
	mockAuthRepo, mockWorkspaceRepo, _, service := setupAuthTest(t)

	userID := "user123"
	sessionID := "session123"
	workspaceID := "workspace123"

	t.Run("successful authentication", func(t *testing.T) {
		user := &domain.User{
			ID:    userID,
			Email: "test@example.com",
			Type:  domain.UserTypeUser,
		}

		workspace := &domain.Workspace{
			ID:   workspaceID,
			Name: "Test Workspace",
		}

		expiresAt := time.Now().Add(1 * time.Hour)

		ctx := context.WithValue(
			context.WithValue(
				context.WithValue(
					context.Background(),
					domain.UserIDKey,
					userID,
				),
				domain.SessionIDKey,
				sessionID,
			),
			domain.UserTypeKey,
			string(domain.UserTypeUser),
		)

		mockAuthRepo.EXPECT().
			GetSessionByID(ctx, sessionID, userID).
			Return(&domain.SessionAuth{ExpiresAt: expiresAt}, nil)

		mockAuthRepo.EXPECT().
			GetUserByID(ctx, userID).
			Return(user, nil)

		mockWorkspaceRepo.EXPECT().
			GetByID(ctx, workspaceID).
			Return(workspace, nil)

		mockWorkspaceRepo.EXPECT().
			GetUserWorkspace(ctx, userID, workspaceID).
			Return(&domain.UserWorkspace{
				UserID:      userID,
				WorkspaceID: workspaceID,
				Role:        "member",
				CreatedAt:   time.Now(),
				UpdatedAt:   time.Now(),
			}, nil)

		newCtx, result, userWorkspace, err := service.AuthenticateUserForWorkspace(ctx, workspaceID)

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, userID, result.ID)
		require.NotNil(t, userWorkspace)

		// Verify that the user is stored in the context
		storedUser, ok := newCtx.Value(domain.WorkspaceUserKey(workspaceID)).(*domain.User)
		require.True(t, ok)
		require.Equal(t, userID, storedUser.ID)
	})

	t.Run("successful authentication with API key", func(t *testing.T) {
		user := &domain.User{
			ID:    userID,
			Email: "test@example.com",
			Type:  domain.UserTypeAPIKey,
		}

		workspace := &domain.Workspace{
			ID:   workspaceID,
			Name: "Test Workspace",
		}

		ctx := context.WithValue(
			context.WithValue(
				context.Background(),
				domain.UserIDKey,
				userID,
			),
			domain.UserTypeKey,
			string(domain.UserTypeAPIKey),
		)

		mockAuthRepo.EXPECT().
			GetUserByID(ctx, userID).
			Return(user, nil)

		mockWorkspaceRepo.EXPECT().
			GetByID(ctx, workspaceID).
			Return(workspace, nil)

		mockWorkspaceRepo.EXPECT().
			GetUserWorkspace(ctx, userID, workspaceID).
			Return(&domain.UserWorkspace{
				UserID:      userID,
				WorkspaceID: workspaceID,
				Role:        "member",
				CreatedAt:   time.Now(),
				UpdatedAt:   time.Now(),
			}, nil)

		newCtx, result, userWorkspace, err := service.AuthenticateUserForWorkspace(ctx, workspaceID)

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, userID, result.ID)
		require.NotNil(t, userWorkspace)

		// Verify that the user is stored in the context
		storedUser, ok := newCtx.Value(domain.WorkspaceUserKey(workspaceID)).(*domain.User)
		require.True(t, ok)
		require.Equal(t, userID, storedUser.ID)
	})

	t.Run("user already in context", func(t *testing.T) {
		user := &domain.User{
			ID:    userID,
			Email: "test@example.com",
		}

		userWorkspace := &domain.UserWorkspace{
			UserID:      userID,
			WorkspaceID: workspaceID,
			Role:        "owner",
		}

		// Create a context with both user and userWorkspace already stored
		ctx := context.WithValue(
			context.WithValue(context.Background(), domain.WorkspaceUserKey(workspaceID), user),
			domain.WorkspaceMembershipKey(workspaceID), userWorkspace,
		)

		// No mock expectations should be called since the user is already in context

		newCtx, result, returnedUserWorkspace, err := service.AuthenticateUserForWorkspace(ctx, workspaceID)

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, userID, result.ID)
		require.NotNil(t, returnedUserWorkspace)
		require.Equal(t, userWorkspace, returnedUserWorkspace)
		require.Equal(t, ctx, newCtx) // Context should be unchanged
	})

	t.Run("user not in workspace", func(t *testing.T) {
		user := &domain.User{
			ID:    userID,
			Email: "test@example.com",
			Type:  domain.UserTypeUser,
		}

		workspace := &domain.Workspace{
			ID:   workspaceID,
			Name: "Test Workspace",
		}

		expiresAt := time.Now().Add(1 * time.Hour)

		ctx := context.WithValue(
			context.WithValue(
				context.WithValue(
					context.Background(),
					domain.UserIDKey,
					userID,
				),
				domain.SessionIDKey,
				sessionID,
			),
			domain.UserTypeKey,
			string(domain.UserTypeUser),
		)

		mockAuthRepo.EXPECT().
			GetSessionByID(ctx, sessionID, userID).
			Return(&domain.SessionAuth{ExpiresAt: expiresAt}, nil)

		mockAuthRepo.EXPECT().
			GetUserByID(ctx, userID).
			Return(user, nil)

		mockWorkspaceRepo.EXPECT().
			GetByID(ctx, workspaceID).
			Return(workspace, nil)

		mockWorkspaceRepo.EXPECT().
			GetUserWorkspace(ctx, userID, workspaceID).
			Return(nil, errors.New("not found"))

		newCtx, result, userWorkspace, err := service.AuthenticateUserForWorkspace(ctx, workspaceID)

		require.Error(t, err)
		require.Nil(t, result)
		require.Nil(t, userWorkspace)
		require.Equal(t, ctx, newCtx) // Context should be unchanged on error
	})
}

func TestAuthService_VerifyUserSession(t *testing.T) {
	mockAuthRepo, _, mockLogger, service := setupAuthTest(t)

	userID := "user123"
	sessionID := "session123"

	t.Run("successful verification", func(t *testing.T) {
		user := &domain.User{
			ID:    userID,
			Email: "test@example.com",
			Type:  domain.UserTypeUser,
		}

		expiresAt := time.Now().Add(1 * time.Hour)

		mockAuthRepo.EXPECT().
			GetSessionByID(context.Background(), sessionID, userID).
			Return(&domain.SessionAuth{ExpiresAt: expiresAt}, nil)

		mockAuthRepo.EXPECT().
			GetUserByID(context.Background(), userID).
			Return(user, nil)

		result, err := service.VerifyUserSession(context.Background(), userID, sessionID)

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, userID, result.ID)
	})

	t.Run("session not found", func(t *testing.T) {
		mockAuthRepo.EXPECT().
			GetSessionByID(context.Background(), sessionID, userID).
			Return(nil, sql.ErrNoRows)

		mockLogger.EXPECT().
			WithField(string(domain.UserIDKey), userID).
			Return(mockLogger)

		mockLogger.EXPECT().
			WithField(string(domain.SessionIDKey), sessionID).
			Return(mockLogger)

		mockLogger.EXPECT().
			Error("Session not found")

		result, err := service.VerifyUserSession(context.Background(), userID, sessionID)

		require.Error(t, err)
		require.ErrorIs(t, err, ErrSessionExpired)
		require.ErrorIs(t, err, domain.ErrSessionAuthFailed)
		require.Nil(t, result)
	})

	t.Run("session expired", func(t *testing.T) {
		expiresAt := time.Now().Add(-1 * time.Hour)

		mockAuthRepo.EXPECT().
			GetSessionByID(context.Background(), sessionID, userID).
			Return(&domain.SessionAuth{ExpiresAt: expiresAt}, nil)

		mockLogger.EXPECT().
			WithField(string(domain.UserIDKey), userID).
			Return(mockLogger)

		mockLogger.EXPECT().
			WithField(string(domain.SessionIDKey), sessionID).
			Return(mockLogger)

		mockLogger.EXPECT().
			WithField("expires_at", expiresAt).
			Return(mockLogger)

		mockLogger.EXPECT().
			Error("Session expired")

		result, err := service.VerifyUserSession(context.Background(), userID, sessionID)

		require.Error(t, err)
		require.ErrorIs(t, err, ErrSessionExpired)
		require.ErrorIs(t, err, domain.ErrSessionAuthFailed)
		require.Nil(t, result)
	})

	t.Run("user not found", func(t *testing.T) {
		expiresAt := time.Now().Add(1 * time.Hour)

		mockAuthRepo.EXPECT().
			GetSessionByID(context.Background(), sessionID, userID).
			Return(&domain.SessionAuth{ExpiresAt: expiresAt}, nil)

		mockAuthRepo.EXPECT().
			GetUserByID(context.Background(), userID).
			Return(nil, sql.ErrNoRows)

		mockLogger.EXPECT().
			WithField(string(domain.UserIDKey), userID).
			Return(mockLogger)

		mockLogger.EXPECT().
			Error("User not found")

		result, err := service.VerifyUserSession(context.Background(), userID, sessionID)

		require.Error(t, err)
		require.ErrorIs(t, err, ErrUserNotFound)
		require.ErrorIs(t, err, domain.ErrSessionAuthFailed)
		require.Nil(t, result)
	})

	t.Run("a session never authenticates an API key account", func(t *testing.T) {
		expiresAt := time.Now().Add(1 * time.Hour)

		mockAuthRepo.EXPECT().
			GetSessionByID(context.Background(), sessionID, userID).
			Return(&domain.SessionAuth{ExpiresAt: expiresAt}, nil)
		mockAuthRepo.EXPECT().
			GetUserByID(context.Background(), userID).
			Return(&domain.User{ID: userID, Email: "key@example.com", Type: domain.UserTypeAPIKey}, nil)

		mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
		mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

		result, err := service.VerifyUserSession(context.Background(), userID, sessionID)

		require.Error(t, err)
		require.ErrorIs(t, err, ErrUserNotFound)
		require.ErrorIs(t, err, domain.ErrSessionAuthFailed)
		require.Nil(t, result)
	})
}

func TestAuthService_GenerateAuthToken(t *testing.T) {
	_, _, _, service := setupAuthTest(t)

	userID := "user123"
	sessionID := "session123"
	expiresAt := time.Now().Add(1 * time.Hour)

	t.Run("successful token generation", func(t *testing.T) {
		user := &domain.User{
			ID:    userID,
			Email: "test@example.com",
		}

		token := service.GenerateUserAuthToken(user, sessionID, expiresAt)

		require.NotEmpty(t, token)
		require.NotNil(t, token)
	})

	t.Run("failed token generation with invalid secret", func(t *testing.T) {
		// Create a service with invalid secret provider
		service := NewAuthService(AuthServiceConfig{
			Repository:          nil,
			WorkspaceRepository: nil,
			GetSecret: func() ([]byte, error) {
				return nil, errors.New("secret not available")
			},
			Logger: nil,
		})

		// Token generation should return empty string when secret is not available
		user := &domain.User{ID: "user1", Email: "test@example.com"}
		sessionID := "session123"
		expiresAt := time.Now().Add(time.Hour)
		token := service.GenerateUserAuthToken(user, sessionID, expiresAt)
		require.Empty(t, token)
	})
}

func TestAuthService_GenerateInvitationToken(t *testing.T) {
	_, _, _, service := setupAuthTest(t)

	invitationID := "invitation123"
	workspaceID := "workspace123"
	inviterID := "inviter123"
	email := "test@example.com"

	t.Run("successful token generation", func(t *testing.T) {
		invitation := &domain.WorkspaceInvitation{
			ID:          invitationID,
			WorkspaceID: workspaceID,
			InviterID:   inviterID,
			Email:       email,
			ExpiresAt:   time.Now().Add(15 * 24 * time.Hour),
			CreatedAt:   time.Now(),
			UpdatedAt:   time.Now(),
		}

		token := service.GenerateInvitationToken(invitation)

		require.NotEmpty(t, token)
		require.NotNil(t, token)
	})

	t.Run("failed token generation with invalid secret", func(t *testing.T) {
		// Create a service with invalid secret provider
		service := NewAuthService(AuthServiceConfig{
			Repository:          nil,
			WorkspaceRepository: nil,
			GetSecret: func() ([]byte, error) {
				return nil, errors.New("secret not available")
			},
			Logger: nil,
		})

		// Token generation should return empty string when secret is not available
		invitation := &domain.WorkspaceInvitation{
			ID:          "inv1",
			WorkspaceID: "ws1",
			Email:       "test@example.com",
			ExpiresAt:   time.Now().Add(time.Hour),
		}
		token := service.GenerateInvitationToken(invitation)
		require.Empty(t, token)
	})
}

func TestAuthService_GetUserByID(t *testing.T) {
	mockAuthRepo, _, mockLogger, service := setupAuthTest(t)

	userID := "user123"

	t.Run("successful user retrieval", func(t *testing.T) {
		user := &domain.User{
			ID:    userID,
			Email: "test@example.com",
		}

		mockAuthRepo.EXPECT().
			GetUserByID(context.Background(), userID).
			Return(user, nil)

		result, err := service.GetUserByID(context.Background(), userID)

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, userID, result.ID)
	})

	t.Run("user not found", func(t *testing.T) {
		mockAuthRepo.EXPECT().
			GetUserByID(context.Background(), userID).
			Return(nil, sql.ErrNoRows)

		result, err := service.GetUserByID(context.Background(), userID)

		require.Error(t, err)
		require.Equal(t, ErrUserNotFound, err)
		require.Nil(t, result)
	})

	t.Run("error retrieving user", func(t *testing.T) {
		mockAuthRepo.EXPECT().
			GetUserByID(context.Background(), userID).
			Return(nil, errors.New("database error"))

		mockLogger.EXPECT().
			WithField("error", "database error").
			Return(mockLogger)

		mockLogger.EXPECT().
			WithField(string(domain.UserIDKey), userID).
			Return(mockLogger)

		mockLogger.EXPECT().
			Error("Failed to get user by ID")

		result, err := service.GetUserByID(context.Background(), userID)

		require.Error(t, err)
		require.Nil(t, result)
	})
}

func TestAuthService_GenerateAPIAuthToken(t *testing.T) {
	_, _, _, service := setupAuthTest(t)

	userID := "user123"
	email := "test@example.com"

	t.Run("successful API token generation", func(t *testing.T) {
		user := &domain.User{
			ID:    userID,
			Email: email,
		}

		token := service.GenerateAPIAuthToken(user)

		require.NotEmpty(t, token)
		require.NotNil(t, token)

		// Verify the token can be parsed and contains expected claims
		secret, err := service.getSecret()
		require.NoError(t, err)

		claims := &UserClaims{}
		parsedToken, err := jwt.ParseWithClaims(token, claims, func(token *jwt.Token) (interface{}, error) {
			return secret, nil
		})
		require.NoError(t, err)
		require.NotNil(t, parsedToken)
		require.True(t, parsedToken.Valid)

		// Verify token claims
		require.Equal(t, userID, claims.UserID)
		require.Equal(t, string(domain.UserTypeAPIKey), claims.Type)

		// Verify expiration is set to 10 years from now (approximately)
		expectedExpiration := time.Now().Add(time.Hour * 24 * 365 * 10)
		require.WithinDuration(t, expectedExpiration, claims.ExpiresAt.Time, time.Minute)
	})

	t.Run("token generation with invalid secret", func(t *testing.T) {
		service := NewAuthService(AuthServiceConfig{
			Repository:          nil,
			WorkspaceRepository: nil,
			GetSecret: func() ([]byte, error) {
				return nil, errors.New("secret not available")
			},
			Logger: nil,
		})

		user := &domain.User{
			ID:    userID,
			Email: email,
		}

		token := service.GenerateAPIAuthToken(user)
		require.Empty(t, token) // Should be empty due to unavailable secret
	})

	t.Run("token generation with nil user", func(t *testing.T) {
		// This test verifies that the method panics with nil user (current behavior)
		require.Panics(t, func() {
			service.GenerateAPIAuthToken(nil)
		})
	})
}

func TestAuthService_ValidateInvitationToken(t *testing.T) {
	_, _, _, service := setupAuthTest(t)

	invitationID := "invitation123"
	workspaceID := "workspace123"
	email := "test@example.com"

	t.Run("successful token validation", func(t *testing.T) {
		// First generate a valid token
		invitation := &domain.WorkspaceInvitation{
			ID:          invitationID,
			WorkspaceID: workspaceID,
			InviterID:   "inviter123",
			Email:       email,
			ExpiresAt:   time.Now().Add(15 * 24 * time.Hour),
			CreatedAt:   time.Now(),
			UpdatedAt:   time.Now(),
		}

		token := service.GenerateInvitationToken(invitation)
		require.NotEmpty(t, token)

		// Now validate the token
		parsedInvitationID, parsedWorkspaceID, parsedEmail, err := service.ValidateInvitationToken(token)

		require.NoError(t, err)
		require.Equal(t, invitationID, parsedInvitationID)
		require.Equal(t, workspaceID, parsedWorkspaceID)
		require.Equal(t, email, parsedEmail)
	})

	t.Run("expired token", func(t *testing.T) {
		// Generate a token that's already expired
		invitation := &domain.WorkspaceInvitation{
			ID:          invitationID,
			WorkspaceID: workspaceID,
			InviterID:   "inviter123",
			Email:       email,
			ExpiresAt:   time.Now().Add(-1 * time.Hour), // Expired 1 hour ago
			CreatedAt:   time.Now().Add(-2 * time.Hour),
			UpdatedAt:   time.Now().Add(-2 * time.Hour),
		}

		token := service.GenerateInvitationToken(invitation)
		require.NotEmpty(t, token)

		// Now try to validate the expired token
		parsedInvitationID, parsedWorkspaceID, parsedEmail, err := service.ValidateInvitationToken(token)

		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid invitation token")
		require.Empty(t, parsedInvitationID)
		require.Empty(t, parsedWorkspaceID)
		require.Empty(t, parsedEmail)
	})

	t.Run("invalid token format", func(t *testing.T) {
		invalidToken := "invalid.token.format"

		parsedInvitationID, parsedWorkspaceID, parsedEmail, err := service.ValidateInvitationToken(invalidToken)

		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid invitation token")
		require.Empty(t, parsedInvitationID)
		require.Empty(t, parsedWorkspaceID)
		require.Empty(t, parsedEmail)
	})

	t.Run("empty token", func(t *testing.T) {
		parsedInvitationID, parsedWorkspaceID, parsedEmail, err := service.ValidateInvitationToken("")

		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid invitation token")
		require.Empty(t, parsedInvitationID)
		require.Empty(t, parsedWorkspaceID)
		require.Empty(t, parsedEmail)
	})

	// Every invitation token Notifuse issues carries the invitation's expiry, so a
	// token without one was not issued by it.
	t.Run("token without an expiry is refused", func(t *testing.T) {
		claims := InvitationClaims{
			InvitationID: invitationID,
			WorkspaceID:  workspaceID,
			Email:        email,
			RegisteredClaims: jwt.RegisteredClaims{
				IssuedAt: jwt.NewNumericDate(time.Now()),
			},
		}

		signedToken, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).
			SignedString([]byte("test-jwt-secret-key-1234567890123456"))
		require.NoError(t, err)

		parsedInvitationID, parsedWorkspaceID, parsedEmail, err := service.ValidateInvitationToken(signedToken)

		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid invitation token")
		require.Empty(t, parsedInvitationID)
		require.Empty(t, parsedWorkspaceID)
		require.Empty(t, parsedEmail)
	})

	// Every token this installation signs shares the key, and a session token
	// carries an exp and an email too: it must not pass for an invitation that
	// names nothing.
	t.Run("a session token is not an invitation token", func(t *testing.T) {
		sessionToken := service.GenerateUserAuthToken(
			&domain.User{ID: "user-1", Email: email, Type: domain.UserTypeUser}, "session-1", time.Now().Add(time.Hour))
		require.NotEmpty(t, sessionToken)

		parsedInvitationID, parsedWorkspaceID, parsedEmail, err := service.ValidateInvitationToken(sessionToken)

		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid invitation token")
		require.Empty(t, parsedInvitationID)
		require.Empty(t, parsedWorkspaceID)
		require.Empty(t, parsedEmail)
	})

	t.Run("token signed with wrong secret", func(t *testing.T) {
		// Create a token signed with a different secret
		wrongSecret := []byte("wrong-secret-key-0987654321098765")

		claims := InvitationClaims{
			InvitationID: invitationID,
			WorkspaceID:  workspaceID,
			Email:        email,
			RegisteredClaims: jwt.RegisteredClaims{
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
				IssuedAt:  jwt.NewNumericDate(time.Now()),
				NotBefore: jwt.NewNumericDate(time.Now()),
			},
		}

		token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
		signedToken, err := token.SignedString(wrongSecret)
		require.NoError(t, err)
		require.NotEmpty(t, signedToken)

		parsedInvitationID, parsedWorkspaceID, parsedEmail, err := service.ValidateInvitationToken(signedToken)

		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid invitation token")
		require.Empty(t, parsedInvitationID)
		require.Empty(t, parsedWorkspaceID)
		require.Empty(t, parsedEmail)
	})
}

func TestAuthService_InvalidateSecretCache(t *testing.T) {
	var loads atomic.Int32
	service := NewAuthService(AuthServiceConfig{GetSecret: func() ([]byte, error) {
		loads.Add(1)
		return []byte("0123456789abcdef0123456789abcdef"), nil
	}})

	_, err := service.jwtSecret()
	require.NoError(t, err)
	_, err = service.jwtSecret()
	require.NoError(t, err)
	require.Equal(t, int32(1), loads.Load(), "the secret is cached")

	service.InvalidateSecretCache()
	_, err = service.jwtSecret()
	require.NoError(t, err)
	require.Equal(t, int32(2), loads.Load(), "an invalidated secret is loaded again")
}

// Every request that checks a token reads the cached secret while a setup or
// a secret change may invalidate it. Run with -race: an unguarded cache is a
// data race the detector reports.
func TestAuthService_SecretCacheConcurrentInvalidation(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	service := NewAuthService(AuthServiceConfig{GetSecret: func() ([]byte, error) { return secret, nil }})
	key := &domain.User{ID: "key-1", Email: "key@example.com", Type: domain.UserTypeAPIKey}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				got, err := service.jwtSecret()
				if err != nil || string(got) != string(secret) {
					t.Errorf("read %q, %v", got, err)
					return
				}
				if service.GenerateAPIAuthToken(key) == "" {
					t.Error("no token signed")
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				service.InvalidateSecretCache()
			}
		}()
	}
	wg.Wait()
}

// TestAuthService_AuthenticateUserForWorkspace_PlatformAdmin covers the ROOT_EMAIL
// platform-admin override: a configured root email gets synthesized owner access to a
// workspace even without a membership row, while non-root users and real errors are
// unaffected.
func TestAuthService_AuthenticateUserForWorkspace_PlatformAdmin(t *testing.T) {
	const (
		userID      = "rootuser"
		sessionID   = "rootsession"
		workspaceID = "workspace123"
		rootEmail   = "root@example.com"
	)

	// buildService wires an AuthService whose IsRootEmail recognises rootEmail.
	buildService := func(t *testing.T) (*mocks.MockAuthRepository, *mocks.MockWorkspaceRepository, *AuthService) {
		ctrl := gomock.NewController(t)
		mockAuthRepo := mocks.NewMockAuthRepository(ctrl)
		// A root user without two-factor authentication: the access these tests are about.
		mockAuthRepo.EXPECT().IsTwoFactorEnabled(gomock.Any(), gomock.Any()).Return(false, nil).AnyTimes()
		mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)
		svc := NewAuthService(AuthServiceConfig{
			Repository:          mockAuthRepo,
			WorkspaceRepository: mockWorkspaceRepo,
			GetSecret:           func() ([]byte, error) { return []byte("test-jwt-secret-key-1234567890123456"), nil },
			Logger:              mockLogger,
			IsRootEmail:         func(email string) bool { return email == rootEmail },
		})
		return mockAuthRepo, mockWorkspaceRepo, svc
	}

	// authedCtx builds a user-type session context and primes the auth repo to resolve `email`.
	authedCtx := func(mockAuthRepo *mocks.MockAuthRepository, email string) context.Context {
		ctx := context.WithValue(
			context.WithValue(
				context.WithValue(context.Background(), domain.UserIDKey, userID),
				domain.SessionIDKey, sessionID,
			),
			domain.UserTypeKey, string(domain.UserTypeUser),
		)
		expiresAt := time.Now().Add(1 * time.Hour)
		mockAuthRepo.EXPECT().GetSessionByID(ctx, sessionID, userID).Return(&domain.SessionAuth{ExpiresAt: expiresAt}, nil)
		mockAuthRepo.EXPECT().GetUserByID(ctx, userID).Return(&domain.User{ID: userID, Email: email, Type: domain.UserTypeUser}, nil)
		return ctx
	}

	t.Run("root email with no membership gets synthesized owner", func(t *testing.T) {
		mockAuthRepo, mockWorkspaceRepo, svc := buildService(t)
		ctx := authedCtx(mockAuthRepo, rootEmail)
		mockWorkspaceRepo.EXPECT().GetByID(ctx, workspaceID).Return(&domain.Workspace{ID: workspaceID}, nil)
		mockWorkspaceRepo.EXPECT().GetUserWorkspace(ctx, userID, workspaceID).Return(nil, domain.ErrUserNotInWorkspace)

		_, user, uw, err := svc.AuthenticateUserForWorkspace(ctx, workspaceID)
		require.NoError(t, err)
		require.NotNil(t, user)
		require.NotNil(t, uw)
		require.Equal(t, "owner", uw.Role)
		require.Equal(t, domain.FullPermissions, uw.Permissions)
		require.Equal(t, workspaceID, uw.WorkspaceID)
	})

	t.Run("root email cannot access a non-existent workspace", func(t *testing.T) {
		mockAuthRepo, mockWorkspaceRepo, svc := buildService(t)
		ctx := authedCtx(mockAuthRepo, rootEmail)
		// GetByID fails first; the override must NOT fire, and GetUserWorkspace is never called.
		mockWorkspaceRepo.EXPECT().GetByID(ctx, workspaceID).Return(nil, &domain.ErrWorkspaceNotFound{WorkspaceID: workspaceID})

		_, _, uw, err := svc.AuthenticateUserForWorkspace(ctx, workspaceID)
		require.Error(t, err)
		require.Nil(t, uw)
	})

	t.Run("non-root non-member is still denied", func(t *testing.T) {
		mockAuthRepo, mockWorkspaceRepo, svc := buildService(t)
		ctx := authedCtx(mockAuthRepo, "member@example.com")
		mockWorkspaceRepo.EXPECT().GetByID(ctx, workspaceID).Return(&domain.Workspace{ID: workspaceID}, nil)
		mockWorkspaceRepo.EXPECT().GetUserWorkspace(ctx, userID, workspaceID).Return(nil, domain.ErrUserNotInWorkspace)

		_, _, uw, err := svc.AuthenticateUserForWorkspace(ctx, workspaceID)
		require.Error(t, err)
		require.ErrorIs(t, err, domain.ErrUserNotInWorkspace)
		require.Nil(t, uw)
	})

	t.Run("root email does not mask a real DB error", func(t *testing.T) {
		mockAuthRepo, mockWorkspaceRepo, svc := buildService(t)
		ctx := authedCtx(mockAuthRepo, rootEmail)
		dbErr := errors.New("database connection lost")
		mockWorkspaceRepo.EXPECT().GetByID(ctx, workspaceID).Return(&domain.Workspace{ID: workspaceID}, nil)
		mockWorkspaceRepo.EXPECT().GetUserWorkspace(ctx, userID, workspaceID).Return(nil, dbErr)

		_, _, uw, err := svc.AuthenticateUserForWorkspace(ctx, workspaceID)
		require.Error(t, err)
		require.ErrorIs(t, err, dbErr)
		require.Nil(t, uw)
	})

	t.Run("root email holding a non-owner row is elevated to owner", func(t *testing.T) {
		mockAuthRepo, mockWorkspaceRepo, svc := buildService(t)
		ctx := authedCtx(mockAuthRepo, rootEmail)
		mockWorkspaceRepo.EXPECT().GetByID(ctx, workspaceID).Return(&domain.Workspace{ID: workspaceID}, nil)
		mockWorkspaceRepo.EXPECT().GetUserWorkspace(ctx, userID, workspaceID).
			Return(&domain.UserWorkspace{UserID: userID, WorkspaceID: workspaceID, Role: "member"}, nil)

		_, _, uw, err := svc.AuthenticateUserForWorkspace(ctx, workspaceID)
		require.NoError(t, err)
		require.NotNil(t, uw)
		require.Equal(t, "owner", uw.Role)
		require.Equal(t, domain.FullPermissions, uw.Permissions)
	})

	t.Run("non-root member keeps their role", func(t *testing.T) {
		mockAuthRepo, mockWorkspaceRepo, svc := buildService(t)
		ctx := authedCtx(mockAuthRepo, "member@example.com")
		mockWorkspaceRepo.EXPECT().GetByID(ctx, workspaceID).Return(&domain.Workspace{ID: workspaceID}, nil)
		mockWorkspaceRepo.EXPECT().GetUserWorkspace(ctx, userID, workspaceID).
			Return(&domain.UserWorkspace{UserID: userID, WorkspaceID: workspaceID, Role: "member"}, nil)

		_, _, uw, err := svc.AuthenticateUserForWorkspace(ctx, workspaceID)
		require.NoError(t, err)
		require.Equal(t, "member", uw.Role)
	})
}

// newWorkspaceAuthService wires an AuthService whose IsRootEmail recognises rootEmail.
func newWorkspaceAuthService(t *testing.T, rootEmail string) (*mocks.MockAuthRepository, *mocks.MockWorkspaceRepository, *AuthService) {
	ctrl := gomock.NewController(t)
	mockAuthRepo := mocks.NewMockAuthRepository(ctrl)
	// A root user without two-factor authentication unless a test says otherwise first.
	mockAuthRepo.EXPECT().IsTwoFactorEnabled(gomock.Any(), gomock.Any()).Return(false, nil).AnyTimes()
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	svc := NewAuthService(AuthServiceConfig{
		Repository:          mockAuthRepo,
		WorkspaceRepository: mockWorkspaceRepo,
		GetSecret:           func() ([]byte, error) { return []byte("test-jwt-secret-key-1234567890123456"), nil },
		Logger:              pkgmocks.NewMockLogger(ctrl),
		IsRootEmail:         func(email string) bool { return rootEmail != "" && email == rootEmail },
	})
	return mockAuthRepo, mockWorkspaceRepo, svc
}

// apiKeyContext is the context RequireAuth builds for an API key token.
func apiKeyContext(userID string) context.Context {
	return context.WithValue(
		context.WithValue(context.Background(), domain.UserIDKey, userID),
		domain.UserTypeKey, string(domain.UserTypeAPIKey),
	)
}

func TestAuthService_AuthenticateUserForWorkspace_CacheIsKeyedByWorkspace(t *testing.T) {
	const (
		userID    = "user-1"
		sessionID = "session-1"
	)
	mockAuthRepo, mockWorkspaceRepo, svc := newWorkspaceAuthService(t, "")

	ctx := context.WithValue(
		context.WithValue(
			context.WithValue(context.Background(), domain.UserIDKey, userID),
			domain.SessionIDKey, sessionID,
		),
		domain.UserTypeKey, string(domain.UserTypeUser),
	)
	expiresAt := time.Now().Add(time.Hour)
	mockAuthRepo.EXPECT().GetSessionByID(gomock.Any(), sessionID, userID).Return(&domain.SessionAuth{ExpiresAt: expiresAt}, nil).Times(2)
	mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), userID).
		Return(&domain.User{ID: userID, Email: "person@example.com", Type: domain.UserTypeUser}, nil).Times(2)

	membershipA := &domain.UserWorkspace{UserID: userID, WorkspaceID: "workspaceA", Role: "owner"}
	membershipB := &domain.UserWorkspace{UserID: userID, WorkspaceID: "workspaceB", Role: "member"}
	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "workspaceA").Return(&domain.Workspace{ID: "workspaceA"}, nil)
	mockWorkspaceRepo.EXPECT().GetUserWorkspace(gomock.Any(), userID, "workspaceA").Return(membershipA, nil)
	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "workspaceB").Return(&domain.Workspace{ID: "workspaceB"}, nil)
	mockWorkspaceRepo.EXPECT().GetUserWorkspace(gomock.Any(), userID, "workspaceB").Return(membershipB, nil)

	ctx, _, first, err := svc.AuthenticateUserForWorkspace(ctx, "workspaceA")
	require.NoError(t, err)
	require.Same(t, membershipA, first)

	ctx, _, second, err := svc.AuthenticateUserForWorkspace(ctx, "workspaceB")
	require.NoError(t, err)
	require.Same(t, membershipB, second)

	// The third call is served from the context: no repository call is expected.
	_, _, third, err := svc.AuthenticateUserForWorkspace(ctx, "workspaceA")
	require.NoError(t, err)
	require.Same(t, membershipA, third, "workspace A must get A's membership, not the last one cached")
	require.Equal(t, "owner", third.Role)
}

func TestAuthService_AuthenticateUserForWorkspace_CachedMembershipOfAnotherWorkspaceIsIgnored(t *testing.T) {
	// A context seeded by hand with a membership that names another workspace
	// must not stand for this one.
	const userID = "key-user"
	mockAuthRepo, mockWorkspaceRepo, svc := newWorkspaceAuthService(t, "")

	ctx := context.WithValue(apiKeyContext(userID), domain.WorkspaceUserKey("workspaceA"),
		&domain.User{ID: userID, Type: domain.UserTypeAPIKey})
	ctx = context.WithValue(ctx, domain.WorkspaceMembershipKey("workspaceA"),
		&domain.UserWorkspace{UserID: userID, WorkspaceID: "workspaceB", Role: "owner"})

	stored := &domain.UserWorkspace{UserID: userID, WorkspaceID: "workspaceA", Role: "member"}
	mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), userID).Return(&domain.User{ID: userID, Type: domain.UserTypeAPIKey}, nil)
	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "workspaceA").Return(&domain.Workspace{ID: "workspaceA"}, nil)
	mockWorkspaceRepo.EXPECT().GetUserWorkspace(gomock.Any(), userID, "workspaceA").Return(stored, nil)

	_, _, membership, err := svc.AuthenticateUserForWorkspace(ctx, "workspaceA")
	require.NoError(t, err)
	require.Same(t, stored, membership)
}

func TestAuthService_AuthenticateUserForWorkspace_MCPReachability(t *testing.T) {
	const (
		keyUserID   = "key-user"
		workspaceID = "workspace1"
	)
	keyUser := &domain.User{ID: keyUserID, Email: "key@api.example.com", Type: domain.UserTypeAPIKey}
	membership := func() *domain.UserWorkspace {
		return &domain.UserWorkspace{UserID: keyUserID, WorkspaceID: workspaceID, Role: "member",
			Permissions: domain.UserPermissions{domain.PermissionResourceContacts: {Read: true}}}
	}
	mcpContext := func() context.Context {
		return domain.WithMCPCaller(apiKeyContext(keyUserID), &domain.MCPCaller{Kind: domain.MCPCredentialHeader, APIKeyUserID: keyUserID})
	}
	switchedOff := &domain.Workspace{ID: workspaceID, Settings: domain.WorkspaceSettings{MCP: &domain.MCPSettings{Disabled: true}}}

	type outcome struct {
		err    error
		ctx    context.Context
		inCtx  context.Context
		member *domain.UserWorkspace
	}
	run := func(t *testing.T, prime func(*mocks.MockAuthRepository, *mocks.MockWorkspaceRepository)) outcome {
		mockAuthRepo, mockWorkspaceRepo, svc := newWorkspaceAuthService(t, "")
		prime(mockAuthRepo, mockWorkspaceRepo)
		ctx := mcpContext()
		newCtx, _, member, err := svc.AuthenticateUserForWorkspace(ctx, workspaceID)
		return outcome{err: err, ctx: newCtx, inCtx: ctx, member: member}
	}

	unreachable := map[string]func(*mocks.MockAuthRepository, *mocks.MockWorkspaceRepository){
		"switched off": func(a *mocks.MockAuthRepository, w *mocks.MockWorkspaceRepository) {
			a.EXPECT().GetUserByID(gomock.Any(), keyUserID).Return(keyUser, nil)
			w.EXPECT().GetByID(gomock.Any(), workspaceID).Return(switchedOff, nil)
			w.EXPECT().GetUserWorkspace(gomock.Any(), keyUserID, workspaceID).Return(membership(), nil)
		},
		"no membership": func(a *mocks.MockAuthRepository, w *mocks.MockWorkspaceRepository) {
			a.EXPECT().GetUserByID(gomock.Any(), keyUserID).Return(keyUser, nil)
			w.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{ID: workspaceID}, nil)
			w.EXPECT().GetUserWorkspace(gomock.Any(), keyUserID, workspaceID).Return(nil, domain.ErrUserNotInWorkspace)
		},
		"nonexistent workspace": func(a *mocks.MockAuthRepository, w *mocks.MockWorkspaceRepository) {
			a.EXPECT().GetUserByID(gomock.Any(), keyUserID).Return(keyUser, nil)
			w.EXPECT().GetByID(gomock.Any(), workspaceID).Return(nil, &domain.ErrWorkspaceNotFound{WorkspaceID: workspaceID})
		},
	}

	for name, prime := range unreachable {
		t.Run(name+" answers as a workspace the key is not a member of", func(t *testing.T) {
			got := run(t, prime)
			require.Error(t, got.err)
			require.ErrorIs(t, got.err, domain.ErrUserNotInWorkspace)
			require.Equal(t, "user is not a member of the workspace", got.err.Error(),
				"the three refusals must not be told apart by their message")
			var notFound *domain.ErrWorkspaceNotFound
			require.False(t, errors.As(got.err, &notFound))
			require.Nil(t, got.member)
			require.Equal(t, got.inCtx, got.ctx)
		})
	}

	t.Run("a deleted key is still a revoked key", func(t *testing.T) {
		got := run(t, func(a *mocks.MockAuthRepository, _ *mocks.MockWorkspaceRepository) {
			a.EXPECT().GetUserByID(gomock.Any(), keyUserID).Return(nil, sql.ErrNoRows)
		})
		require.ErrorIs(t, got.err, domain.ErrAPIKeyRevoked)
		require.NotErrorIs(t, got.err, domain.ErrUserNotInWorkspace)
	})

	t.Run("an account other than the caller's key never reaches the workspace", func(t *testing.T) {
		cases := []struct {
			name    string
			account *domain.User
			want    error
		}{
			// Refused already when the account is loaded, as a revoked key (a 401 on /mcp).
			{"a console account", &domain.User{ID: keyUserID, Email: "person@example.com", Type: domain.UserTypeUser}, domain.ErrAPIKeyRevoked},
			// A key, but not the one the MCP credential names.
			{"another key", &domain.User{ID: "other-key", Email: "other@api.example.com", Type: domain.UserTypeAPIKey}, domain.ErrUserNotInWorkspace},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				mockAuthRepo, _, svc := newWorkspaceAuthService(t, "")
				mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), c.account.ID).Return(c.account, nil)
				ctx := domain.WithMCPCaller(apiKeyContext(c.account.ID), &domain.MCPCaller{Kind: domain.MCPCredentialHeader, APIKeyUserID: keyUserID})

				_, _, member, err := svc.AuthenticateUserForWorkspace(ctx, workspaceID)
				require.ErrorIs(t, err, c.want)
				require.Nil(t, member)
			})
		}
	})

	t.Run("a database failure on the workspace read is not hidden", func(t *testing.T) {
		dbErr := errors.New("connection reset")
		got := run(t, func(a *mocks.MockAuthRepository, w *mocks.MockWorkspaceRepository) {
			a.EXPECT().GetUserByID(gomock.Any(), keyUserID).Return(keyUser, nil)
			w.EXPECT().GetByID(gomock.Any(), workspaceID).Return(nil, dbErr)
		})
		require.ErrorIs(t, got.err, dbErr)
		require.NotErrorIs(t, got.err, domain.ErrUserNotInWorkspace)
	})

	t.Run("an enabled workspace with a membership is reachable", func(t *testing.T) {
		for name, workspace := range map[string]*domain.Workspace{
			"no settings":   {ID: workspaceID},
			"explicitly on": {ID: workspaceID, Settings: domain.WorkspaceSettings{MCP: &domain.MCPSettings{Disabled: false}}},
		} {
			t.Run(name, func(t *testing.T) {
				got := run(t, func(a *mocks.MockAuthRepository, w *mocks.MockWorkspaceRepository) {
					a.EXPECT().GetUserByID(gomock.Any(), keyUserID).Return(keyUser, nil)
					w.EXPECT().GetByID(gomock.Any(), workspaceID).Return(workspace, nil)
					w.EXPECT().GetUserWorkspace(gomock.Any(), keyUserID, workspaceID).Return(membership(), nil)
				})
				require.NoError(t, got.err)
				require.Equal(t, "member", got.member.Role)
			})
		}
	})
}

func TestAuthService_AuthenticateUserForWorkspace_WorkspaceURLReachesItsWorkspaceOnly(t *testing.T) {
	// A caller of /mcp/<workspace ID> reaches that workspace only, even where
	// its key holds another membership, and even from a context that already
	// caches another workspace.
	const keyUserID = "key-user"
	keyUser := &domain.User{ID: keyUserID, Email: "key@api.example.com", Type: domain.UserTypeAPIKey}
	member := func(workspaceID string) *domain.UserWorkspace {
		return &domain.UserWorkspace{UserID: keyUserID, WorkspaceID: workspaceID, Role: "member"}
	}
	pinned := func(workspaceID string) context.Context {
		return domain.WithMCPCaller(apiKeyContext(keyUserID), &domain.MCPCaller{Kind: domain.MCPCredentialOAuth, APIKeyUserID: keyUserID, WorkspaceID: workspaceID})
	}

	t.Run("the URL's workspace is reachable", func(t *testing.T) {
		mockAuthRepo, mockWorkspaceRepo, svc := newWorkspaceAuthService(t, "")
		mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), keyUserID).Return(keyUser, nil)
		mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "workspaceA").Return(&domain.Workspace{ID: "workspaceA"}, nil)
		mockWorkspaceRepo.EXPECT().GetUserWorkspace(gomock.Any(), keyUserID, "workspaceA").Return(member("workspaceA"), nil)

		_, _, membership, err := svc.AuthenticateUserForWorkspace(pinned("workspaceA"), "workspaceA")
		require.NoError(t, err)
		require.Equal(t, "workspaceA", membership.WorkspaceID)
	})

	t.Run("another workspace of the key answers as one it is not a member of, with no read", func(t *testing.T) {
		_, _, svc := newWorkspaceAuthService(t, "")
		ctx := pinned("workspaceA")
		newCtx, user, membership, err := svc.AuthenticateUserForWorkspace(ctx, "workspaceB")
		require.ErrorIs(t, err, domain.ErrUserNotInWorkspace)
		require.Equal(t, "user is not a member of the workspace", err.Error())
		require.Nil(t, user)
		require.Nil(t, membership)
		require.Equal(t, ctx, newCtx)
	})

	t.Run("a cached membership of another workspace does not get past the URL", func(t *testing.T) {
		_, _, svc := newWorkspaceAuthService(t, "")
		ctx := context.WithValue(pinned("workspaceA"), domain.WorkspaceUserKey("workspaceB"), keyUser)
		ctx = context.WithValue(ctx, domain.WorkspaceMembershipKey("workspaceB"), member("workspaceB"))

		_, _, membership, err := svc.AuthenticateUserForWorkspace(ctx, "workspaceB")
		require.ErrorIs(t, err, domain.ErrUserNotInWorkspace)
		require.Nil(t, membership)
	})

	t.Run("on /mcp the key reaches each of its workspaces", func(t *testing.T) {
		mockAuthRepo, mockWorkspaceRepo, svc := newWorkspaceAuthService(t, "")
		mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), keyUserID).Return(keyUser, nil)
		mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "workspaceB").Return(&domain.Workspace{ID: "workspaceB"}, nil)
		mockWorkspaceRepo.EXPECT().GetUserWorkspace(gomock.Any(), keyUserID, "workspaceB").Return(member("workspaceB"), nil)

		_, _, membership, err := svc.AuthenticateUserForWorkspace(pinned(""), "workspaceB")
		require.NoError(t, err)
		require.Equal(t, "workspaceB", membership.WorkspaceID)
	})
}

func TestAuthService_AuthenticateUserForWorkspace_SwitchOnlyHidesFromMCP(t *testing.T) {
	// Without an MCP caller, a switched-off workspace authenticates as before:
	// the switch hides the workspace from MCP and nothing else.
	const (
		keyUserID   = "key-user"
		workspaceID = "workspace1"
	)
	mockAuthRepo, mockWorkspaceRepo, svc := newWorkspaceAuthService(t, "")
	mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), keyUserID).Return(&domain.User{ID: keyUserID, Type: domain.UserTypeAPIKey}, nil)
	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).
		Return(&domain.Workspace{ID: workspaceID, Settings: domain.WorkspaceSettings{MCP: &domain.MCPSettings{Disabled: true}}}, nil)
	mockWorkspaceRepo.EXPECT().GetUserWorkspace(gomock.Any(), keyUserID, workspaceID).
		Return(&domain.UserWorkspace{UserID: keyUserID, WorkspaceID: workspaceID, Role: "member"}, nil)

	_, user, membership, err := svc.AuthenticateUserForWorkspace(apiKeyContext(keyUserID), workspaceID)
	require.NoError(t, err)
	require.Equal(t, keyUserID, user.ID)
	require.Equal(t, "member", membership.Role)
}

func TestAuthService_AuthenticateUserForWorkspace_PlainPathErrorsUnchanged(t *testing.T) {
	// Without an MCP caller a nonexistent workspace still answers
	// ErrWorkspaceNotFound, and a non-member ErrUserNotInWorkspace.
	const (
		keyUserID   = "key-user"
		workspaceID = "workspace1"
	)
	t.Run("nonexistent workspace", func(t *testing.T) {
		mockAuthRepo, mockWorkspaceRepo, svc := newWorkspaceAuthService(t, "")
		mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), keyUserID).Return(&domain.User{ID: keyUserID, Type: domain.UserTypeAPIKey}, nil)
		mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(nil, &domain.ErrWorkspaceNotFound{WorkspaceID: workspaceID})

		_, _, _, err := svc.AuthenticateUserForWorkspace(apiKeyContext(keyUserID), workspaceID)
		var notFound *domain.ErrWorkspaceNotFound
		require.True(t, errors.As(err, &notFound))
	})

	t.Run("no membership", func(t *testing.T) {
		mockAuthRepo, mockWorkspaceRepo, svc := newWorkspaceAuthService(t, "")
		mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), keyUserID).Return(&domain.User{ID: keyUserID, Type: domain.UserTypeAPIKey}, nil)
		mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{ID: workspaceID}, nil)
		mockWorkspaceRepo.EXPECT().GetUserWorkspace(gomock.Any(), keyUserID, workspaceID).Return(nil, domain.ErrUserNotInWorkspace)

		_, _, _, err := svc.AuthenticateUserForWorkspace(apiKeyContext(keyUserID), workspaceID)
		require.ErrorIs(t, err, domain.ErrUserNotInWorkspace)
	})
}

func TestAuthService_AuthenticateUserForWorkspace_RootElevation(t *testing.T) {
	const (
		rootEmail   = "root@example.com"
		workspaceID = "workspace1"
	)

	t.Run("an api_key account whose email is ROOT_EMAIL is not elevated", func(t *testing.T) {
		keyPermissions := domain.UserPermissions{domain.PermissionResourceContacts: {Read: true}}
		for name, stored := range map[string]*domain.UserWorkspace{
			"member row": {UserID: "key-user", WorkspaceID: workspaceID, Role: "member", Permissions: keyPermissions},
			"no row":     nil,
		} {
			t.Run(name, func(t *testing.T) {
				mockAuthRepo, mockWorkspaceRepo, svc := newWorkspaceAuthService(t, rootEmail)
				mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), "key-user").
					Return(&domain.User{ID: "key-user", Email: rootEmail, Type: domain.UserTypeAPIKey}, nil)
				mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{ID: workspaceID}, nil)
				if stored != nil {
					mockWorkspaceRepo.EXPECT().GetUserWorkspace(gomock.Any(), "key-user", workspaceID).Return(stored, nil)
				} else {
					mockWorkspaceRepo.EXPECT().GetUserWorkspace(gomock.Any(), "key-user", workspaceID).Return(nil, domain.ErrUserNotInWorkspace)
				}

				record := domain.NewAuditRecord("", "", "")
				ctx := domain.WithAuditRecord(apiKeyContext("key-user"), record)
				_, _, membership, err := svc.AuthenticateUserForWorkspace(ctx, workspaceID)

				if stored == nil {
					require.ErrorIs(t, err, domain.ErrUserNotInWorkspace)
					require.Nil(t, membership)
					return
				}
				require.NoError(t, err)
				require.Equal(t, "member", membership.Role)
				require.Equal(t, domain.UserPermissions{domain.PermissionResourceContacts: {Read: true}}, membership.Permissions)
				event, _ := record.Finalize(200)
				require.Equal(t, "member", event.ActorRole, "a key is never recorded as root")
			})
		}
	})

	t.Run("root elevation never hands out FullPermissions itself", func(t *testing.T) {
		before := domain.NewFullPermissions()
		for name, stored := range map[string]*domain.UserWorkspace{
			"member row": {UserID: "root-user", WorkspaceID: workspaceID, Role: "member"},
			"no row":     nil,
		} {
			t.Run(name, func(t *testing.T) {
				mockAuthRepo, mockWorkspaceRepo, svc := newWorkspaceAuthService(t, rootEmail)
				ctx := context.WithValue(
					context.WithValue(
						context.WithValue(context.Background(), domain.UserIDKey, "root-user"),
						domain.SessionIDKey, "root-session",
					),
					domain.UserTypeKey, string(domain.UserTypeUser),
				)
				expiresAt := time.Now().Add(time.Hour)
				mockAuthRepo.EXPECT().GetSessionByID(gomock.Any(), "root-session", "root-user").Return(&domain.SessionAuth{ExpiresAt: expiresAt}, nil)
				mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), "root-user").
					Return(&domain.User{ID: "root-user", Email: rootEmail, Type: domain.UserTypeUser}, nil)
				mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{ID: workspaceID}, nil)
				if stored != nil {
					mockWorkspaceRepo.EXPECT().GetUserWorkspace(gomock.Any(), "root-user", workspaceID).Return(stored, nil)
				} else {
					mockWorkspaceRepo.EXPECT().GetUserWorkspace(gomock.Any(), "root-user", workspaceID).Return(nil, domain.ErrUserNotInWorkspace)
				}

				_, _, membership, err := svc.AuthenticateUserForWorkspace(ctx, workspaceID)
				require.NoError(t, err)
				require.Equal(t, "owner", membership.Role)
				require.Equal(t, before, membership.Permissions)

				membership.Permissions[domain.PermissionResourceContacts] = domain.ResourcePermissions{Read: false, Write: false}
				delete(membership.Permissions, domain.PermissionResourceLists)
				require.Equal(t, before, domain.FullPermissions, "mutating the returned map must leave FullPermissions untouched")
			})
		}
	})
}

func TestAuthService_AuthenticateUserForWorkspace_SetActorOnCacheHit(t *testing.T) {
	const (
		keyUserID   = "key-user"
		workspaceID = "workspace1"
	)
	mockAuthRepo, mockWorkspaceRepo, svc := newWorkspaceAuthService(t, "")
	mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), keyUserID).
		Return(&domain.User{ID: keyUserID, Email: "key@api.example.com", Name: "Zapier", Type: domain.UserTypeAPIKey}, nil)
	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{ID: workspaceID}, nil)
	mockWorkspaceRepo.EXPECT().GetUserWorkspace(gomock.Any(), keyUserID, workspaceID).
		Return(&domain.UserWorkspace{UserID: keyUserID, WorkspaceID: workspaceID, Role: "member"}, nil)

	ctx, _, _, err := svc.AuthenticateUserForWorkspace(apiKeyContext(keyUserID), workspaceID)
	require.NoError(t, err)

	// A record created after the first authentication, as an MCP tool call does.
	record := domain.NewAuditRecord("", "", "")
	_, _, _, err = svc.AuthenticateUserForWorkspace(domain.WithAuditRecord(ctx, record), workspaceID)
	require.NoError(t, err)

	event, skipped := record.Finalize(200)
	require.False(t, skipped)
	require.Equal(t, keyUserID, event.ActorID)
	require.Equal(t, "key@api.example.com", event.ActorEmail)
	require.Equal(t, domain.AuditActorAPIKey, event.ActorType)
	require.Equal(t, "member", event.ActorRole)
	require.Equal(t, workspaceID, event.WorkspaceID)
}

// The authorization page takes what was pasted and resolves it as /mcp resolves its header:
// an API key token of this installation whose account is still an API key.
func TestAuthService_AuthenticateAPIKeyToken(t *testing.T) {
	mockAuthRepo, _, mockLogger, service := setupAuthTest(t)
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()
	key := &domain.User{ID: "key-1", Email: "agent@example.com", Type: domain.UserTypeAPIKey}

	t.Run("an API key token loads its account", func(t *testing.T) {
		mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), "key-1").Return(key, nil)
		user, err := service.AuthenticateAPIKeyToken(context.Background(), service.GenerateAPIAuthToken(key))
		require.NoError(t, err)
		require.Equal(t, "key-1", user.ID)
	})

	t.Run("a deleted key is revoked", func(t *testing.T) {
		mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), "key-1").Return(nil, sql.ErrNoRows)
		_, err := service.AuthenticateAPIKeyToken(context.Background(), service.GenerateAPIAuthToken(key))
		require.ErrorIs(t, err, domain.ErrAPIKeyRevoked)
	})

	t.Run("a key token naming a person's account is refused", func(t *testing.T) {
		mockAuthRepo.EXPECT().GetUserByID(gomock.Any(), "key-1").Return(&domain.User{ID: "key-1", Type: domain.UserTypeUser}, nil)
		_, err := service.AuthenticateAPIKeyToken(context.Background(), service.GenerateAPIAuthToken(key))
		require.ErrorIs(t, err, domain.ErrAPIKeyRevoked)
	})

	session := service.GenerateUserAuthToken(&domain.User{ID: "user-1", Email: "ann@example.com", Type: domain.UserTypeUser}, "session-1", time.Now().Add(time.Hour))
	invitation := service.GenerateInvitationToken(&domain.WorkspaceInvitation{ID: "inv-1", WorkspaceID: "ws1", Email: "bob@example.com", ExpiresAt: time.Now().Add(time.Hour)})
	foreign := jwt.NewWithClaims(jwt.SigningMethodHS256, UserClaims{UserID: "key-1", Type: string(domain.UserTypeAPIKey)})
	foreignToken, err := foreign.SignedString([]byte("another-installation-secret-1234567"))
	require.NoError(t, err)
	for name, token := range map[string]string{
		"a console session token":         session,
		"an invitation token":             invitation,
		"a token of another installation": foreignToken,
		"a malformed string":              "not-a-token",
		"an empty string":                 "",
		"an OAuth access token":           "nfmcp_at_abcdef",
	} {
		t.Run(name+" is not an API key", func(t *testing.T) {
			_, err := service.AuthenticateAPIKeyToken(context.Background(), token)
			require.ErrorIs(t, err, domain.ErrNotAnAPIKey)
		})
	}
}
