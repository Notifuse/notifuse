//go:build !integration

package repository

import "context"

// SetContactLinksBetweenAliasReadsHook does nothing outside integration builds: see
// contact_link_attempt_hook_integration.go.
func SetContactLinksBetweenAliasReadsHook(func(ctx context.Context, contactID string)) {}

func contactLinksBetweenAliasReads(context.Context, string) {}

// SetContactLinksBeforeRetryHook does nothing outside integration builds: see
// contact_link_attempt_hook_integration.go.
func SetContactLinksBeforeRetryHook(func(ctx context.Context, attempt int)) {}

func contactLinksBeforeRetry(context.Context, int) {}
