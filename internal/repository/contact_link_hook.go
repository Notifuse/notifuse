//go:build !integration

package repository

import "context"

// SetContactLinksBeforeCommitHook does nothing outside integration builds: see
// contact_link_hook_integration.go.
func SetContactLinksBeforeCommitHook(func(ctx context.Context, contactID string)) {}

func contactLinksBeforeCommit(context.Context, string) {}
