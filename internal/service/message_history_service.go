package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/tracing"
)

// MessageHistoryService implements domain.MessageHistoryService interface
type MessageHistoryService struct {
	repo          domain.MessageHistoryRepository
	workspaceRepo domain.WorkspaceRepository
	logger        logger.Logger
	authService   domain.AuthService
	directSender  domain.DirectSender
}

// SetDirectSender gives the service what sends a failed message again.
func (s *MessageHistoryService) SetDirectSender(sender domain.DirectSender) {
	s.directSender = sender
}

// NewMessageHistoryService creates a new message history service
func NewMessageHistoryService(repo domain.MessageHistoryRepository, workspaceRepo domain.WorkspaceRepository, logger logger.Logger, authService domain.AuthService) *MessageHistoryService {
	return &MessageHistoryService{
		repo:          repo,
		workspaceRepo: workspaceRepo,
		logger:        logger,
		authService:   authService,
	}
}

// RelaunchMessage sends again a message that failed. It needs the permission of a transactional send:
// write access to the message history was never checked before, so keys meant to read only hold it.
func (s *MessageHistoryService) RelaunchMessage(ctx context.Context, workspaceID, messageID string) (domain.DirectSendResult, error) {
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return domain.DirectSendResult{}, fmt.Errorf("failed to authenticate user: %w", err)
	}
	if !userWorkspace.HasPermission(domain.PermissionResourceTransactional, domain.PermissionTypeWrite) {
		return domain.DirectSendResult{}, domain.NewPermissionError(
			domain.PermissionResourceTransactional,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to transactional required",
		)
	}
	return s.directSender.Relaunch(ctx, workspaceID, messageID)
}

// CountMessages counts a workspace's messages matching the filter, in total and by status.
// It needs the read permission of messages.list.
func (s *MessageHistoryService) CountMessages(ctx context.Context, workspaceID string, filter domain.MessageFilter) (*domain.MessageCounts, error) {
	// codecov:ignore:start
	ctx, span := tracing.StartServiceSpan(ctx, "MessageHistoryService", "CountMessages")
	defer tracing.EndSpan(span, nil)
	tracing.AddAttribute(ctx, "workspaceID", workspaceID)
	// codecov:ignore:end

	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	if !userWorkspace.HasPermission(domain.PermissionResourceMessageHistory, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceMessageHistory,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to message history required",
		)
	}

	counts, err := s.repo.CountMessages(ctx, workspaceID, filter)
	if err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, fmt.Errorf("failed to count messages: %w", err)
	}
	return counts, nil
}

// ListMessages retrieves messages for a workspace with cursor-based pagination and filters
func (s *MessageHistoryService) ListMessages(ctx context.Context, workspaceID string, params domain.MessageListParams) (*domain.MessageListResult, error) {
	// codecov:ignore:start

	ctx, span := tracing.StartServiceSpan(ctx, "MessageHistoryService", "ListMessages")
	defer tracing.EndSpan(span, nil)
	tracing.AddAttribute(ctx, "workspaceID", workspaceID)
	// codecov:ignore:end

	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading message history
	if !userWorkspace.HasPermission(domain.PermissionResourceMessageHistory, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceMessageHistory,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to message history required",
		)
	}

	// Get workspace to retrieve secret key for decryption
	workspace, err := s.workspaceRepo.GetByID(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace: %w", err)
	}

	// Call repository method with pagination and filtering parameters
	messages, nextCursor, err := s.repo.ListMessages(ctx, workspaceID, workspace.Settings.SecretKey, params)

	// codecov:ignore:start
	if err != nil {
		// A cursor the list cannot read is the caller's mistake, not a failure of the server.
		if !errors.Is(err, domain.ErrInvalidCursor) {
			s.logger.Error(fmt.Sprintf("Failed to list messages: %v", err))
			tracing.MarkSpanError(ctx, err)
		}
		return nil, err
	}
	// codecov:ignore:end

	return &domain.MessageListResult{
		Messages:   messages,
		NextCursor: nextCursor,
		HasMore:    nextCursor != "",
	}, nil
}

func (s *MessageHistoryService) GetBroadcastStats(ctx context.Context, workspaceID string, id string) (*domain.BroadcastDeliveryStats, error) {
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading message history
	if !userWorkspace.HasPermission(domain.PermissionResourceMessageHistory, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceMessageHistory,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to message history required",
		)
	}

	stats, err := s.repo.GetBroadcastStats(ctx, workspaceID, id)
	if err != nil {
		return nil, fmt.Errorf("failed to get broadcast stats: %w", err)
	}

	result := &domain.BroadcastDeliveryStats{Stats: stats}

	// They are not worth failing the whole call for: without them the page only loses what still waits.
	counts, err := s.repo.GetBroadcastQueueCounts(ctx, workspaceID, id)
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"workspace_id": workspaceID,
			"broadcast_id": id,
			"error":        err.Error(),
		}).Warn("Failed to count the emails of the broadcast that wait; returning stats without them")
	} else {
		result.Queue = counts
	}

	return result, nil
}

// GetBroadcastLinkStats retrieves per-URL click statistics for a broadcast
func (s *MessageHistoryService) GetBroadcastLinkStats(ctx context.Context, workspaceID, broadcastID, templateID string) ([]domain.LinkClickStats, error) {
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading message history
	if !userWorkspace.HasPermission(domain.PermissionResourceMessageHistory, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceMessageHistory,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to message history required",
		)
	}

	stats, err := s.repo.GetBroadcastLinkStats(ctx, workspaceID, broadcastID, templateID)
	if err != nil {
		return nil, fmt.Errorf("failed to get broadcast link stats: %w", err)
	}

	return stats, nil
}

// GetBroadcastVariationStats retrieves statistics for a specific variation of a broadcast
func (s *MessageHistoryService) GetBroadcastVariationStats(ctx context.Context, workspaceID, broadcastID, templateID string) (*domain.MessageHistoryStatusSum, error) {
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading message history
	if !userWorkspace.HasPermission(domain.PermissionResourceMessageHistory, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceMessageHistory,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to message history required",
		)
	}

	// Validate input parameters
	if templateID == "" {
		return nil, errors.New("template ID cannot be empty")
	}

	stats, err := s.repo.GetBroadcastVariationStats(ctx, workspaceID, broadcastID, templateID)
	if err != nil {
		return nil, fmt.Errorf("failed to get broadcast variation stats: %w", err)
	}

	return stats, nil
}
