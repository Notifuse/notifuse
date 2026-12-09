//go:build !integration

package repository

import "context"

// SetCompanyDeletionBeforeFinalizeHook does nothing outside integration builds: see
// company_deletion_hook_integration.go.
func SetCompanyDeletionBeforeFinalizeHook(func(ctx context.Context, companyID string)) {}

func companyDeletionBeforeFinalize(context.Context, string) {}
