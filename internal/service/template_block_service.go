package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/google/uuid"
)

type TemplateBlockService struct {
	repo        domain.WorkspaceRepository
	authService domain.AuthService
	logger      logger.Logger
}

func NewTemplateBlockService(
	repo domain.WorkspaceRepository,
	authService domain.AuthService,
	logger logger.Logger,
) *TemplateBlockService {
	return &TemplateBlockService{
		repo:        repo,
		authService: authService,
		logger:      logger,
	}
}

func (s *TemplateBlockService) CreateTemplateBlock(ctx context.Context, workspaceID string, block *domain.TemplateBlock) error {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing templates
	if !userWorkspace.HasPermission(domain.PermissionResourceTemplates, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceTemplates,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to templates required",
		)
	}

	// Ensure block has an ID and timestamps
	if block.ID == "" {
		block.ID = uuid.New().String()
	}
	if block.Created.IsZero() {
		block.Created = time.Now().UTC()
	}
	block.Updated = time.Now().UTC()

	// Validate block
	if block.Name == "" {
		return fmt.Errorf("invalid template block: name is required")
	}
	if len(block.Name) > 255 {
		return fmt.Errorf("invalid template block: name length must be between 1 and 255")
	}
	if block.Block == nil || block.Block.GetType() == "" {
		return fmt.Errorf("invalid template block: block kind is required")
	}

	duplicate := false
	_, err = s.repo.Change(ctx, workspaceID, func(workspace *domain.Workspace) error {
		for _, existingBlock := range workspace.Settings.TemplateBlocks {
			if existingBlock.ID == block.ID {
				duplicate = true
				return fmt.Errorf("template block with id %s already exists", block.ID)
			}
		}
		workspace.Settings.TemplateBlocks = append(workspace.Settings.TemplateBlocks, *block)
		return nil
	})
	if duplicate {
		return err
	}
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("block_id", block.ID).WithField("error", err.Error()).Error("Failed to create template block")
		return fmt.Errorf("failed to create template block: %w", err)
	}

	return nil
}

func (s *TemplateBlockService) GetTemplateBlock(ctx context.Context, workspaceID string, id string) (*domain.TemplateBlock, error) {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading templates
	if !userWorkspace.HasPermission(domain.PermissionResourceTemplates, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceTemplates,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to templates required",
		)
	}

	// Get the workspace
	workspace, err := s.repo.GetByID(ctx, workspaceID)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to get workspace")
		return nil, fmt.Errorf("failed to get workspace: %w", err)
	}

	// Find the block
	for _, block := range workspace.Settings.TemplateBlocks {
		if block.ID == id {
			return &block, nil
		}
	}

	return nil, &domain.ErrTemplateBlockNotFound{Message: fmt.Sprintf("template block with id %s not found", id)}
}

func (s *TemplateBlockService) ListTemplateBlocks(ctx context.Context, workspaceID string) ([]*domain.TemplateBlock, error) {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading templates
	if !userWorkspace.HasPermission(domain.PermissionResourceTemplates, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceTemplates,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to templates required",
		)
	}

	// Get the workspace
	workspace, err := s.repo.GetByID(ctx, workspaceID)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to get workspace")
		return nil, fmt.Errorf("failed to get workspace: %w", err)
	}

	// Return all blocks
	blocks := make([]*domain.TemplateBlock, len(workspace.Settings.TemplateBlocks))
	for i := range workspace.Settings.TemplateBlocks {
		blocks[i] = &workspace.Settings.TemplateBlocks[i]
	}

	return blocks, nil
}

func (s *TemplateBlockService) UpdateTemplateBlock(ctx context.Context, workspaceID string, block *domain.TemplateBlock) error {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing templates
	if !userWorkspace.HasPermission(domain.PermissionResourceTemplates, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceTemplates,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to templates required",
		)
	}

	// Validate block
	if block.Name == "" {
		return fmt.Errorf("invalid template block: name is required")
	}
	if len(block.Name) > 255 {
		return fmt.Errorf("invalid template block: name length must be between 1 and 255")
	}
	if block.Block == nil || block.Block.GetType() == "" {
		return fmt.Errorf("invalid template block: block kind is required")
	}

	// Find and update the block
	_, err = s.repo.Change(ctx, workspaceID, func(workspace *domain.Workspace) error {
		for i := range workspace.Settings.TemplateBlocks {
			if workspace.Settings.TemplateBlocks[i].ID == block.ID {
				// Preserve Created timestamp
				block.Created = workspace.Settings.TemplateBlocks[i].Created
				block.Updated = time.Now().UTC()
				workspace.Settings.TemplateBlocks[i] = *block
				return nil
			}
		}
		return &domain.ErrTemplateBlockNotFound{Message: fmt.Sprintf("template block with id %s not found", block.ID)}
	})
	var notFound *domain.ErrTemplateBlockNotFound
	if errors.As(err, &notFound) {
		return err
	}
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("block_id", block.ID).WithField("error", err.Error()).Error("Failed to update template block")
		return fmt.Errorf("failed to update template block: %w", err)
	}

	return nil
}

func (s *TemplateBlockService) DeleteTemplateBlock(ctx context.Context, workspaceID string, id string) error {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing templates
	if !userWorkspace.HasPermission(domain.PermissionResourceTemplates, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceTemplates,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to templates required",
		)
	}

	// Find and remove the block
	_, err = s.repo.Change(ctx, workspaceID, func(workspace *domain.Workspace) error {
		kept := slices.DeleteFunc(slices.Clone(workspace.Settings.TemplateBlocks), func(block domain.TemplateBlock) bool { return block.ID == id })
		if len(kept) == len(workspace.Settings.TemplateBlocks) {
			return &domain.ErrTemplateBlockNotFound{Message: fmt.Sprintf("template block with id %s not found", id)}
		}
		workspace.Settings.TemplateBlocks = kept
		return nil
	})
	var notFound *domain.ErrTemplateBlockNotFound
	if errors.As(err, &notFound) {
		return err
	}
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("block_id", id).WithField("error", err.Error()).Error("Failed to delete template block")
		return fmt.Errorf("failed to delete template block: %w", err)
	}

	return nil
}
