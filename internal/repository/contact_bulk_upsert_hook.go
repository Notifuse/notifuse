//go:build !integration

package repository

import "context"

// SetContactBulkUpsertAfterLockHook does nothing outside integration builds: see
// contact_bulk_upsert_hook_integration.go.
func SetContactBulkUpsertAfterLockHook(func(ctx context.Context, emails []string)) {}

func contactBulkUpsertAfterLock(context.Context, []string) {}
