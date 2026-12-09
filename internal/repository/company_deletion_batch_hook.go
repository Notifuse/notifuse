//go:build !integration

package repository

import "context"

// SetCompanyDeletionAfterLinkReadHook does nothing outside integration builds: see
// company_deletion_batch_hook_integration.go.
func SetCompanyDeletionAfterLinkReadHook(func(ctx context.Context, companyID string, contactIDs []string)) {
}

func companyDeletionAfterLinkRead(context.Context, string, []string) {}
