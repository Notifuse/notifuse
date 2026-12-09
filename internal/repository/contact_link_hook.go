//go:build !integration

package repository

import "context"

// SetContactLinksBeforeCommitHook does nothing outside integration builds: see
// contact_link_hook_integration.go.
func SetContactLinksBeforeCommitHook(func(ctx context.Context, contactID string)) {}

// SetContactLinksAfterAliasReadHook does nothing outside integration builds: see
// contact_link_hook_integration.go.
func SetContactLinksAfterAliasReadHook(func(ctx context.Context, contactID string, read int)) {}

func contactLinksBeforeCommit(context.Context, string) {}

func contactLinksAfterAliasRead(context.Context, string, int) {}
