//go:build !integration

package repository

import "context"

// SetContactUpsertAfterLookupHook does nothing outside integration builds: see
// contact_upsert_hook_integration.go.
func SetContactUpsertAfterLookupHook(func(ctx context.Context, email string)) {}

func contactUpsertAfterLookup(context.Context, string) {}

// SetContactUpsertBeforeLockHook does nothing outside integration builds: see
// contact_upsert_hook_integration.go.
func SetContactUpsertBeforeLockHook(func(ctx context.Context, contactID string)) {}

func contactUpsertBeforeLock(context.Context, string) {}

// SetContactUpsertAfterCommitHook does nothing outside integration builds: see
// contact_upsert_hook_integration.go.
func SetContactUpsertAfterCommitHook(func(ctx context.Context, contactID string)) {}

func contactUpsertAfterCommit(context.Context, string) {}
