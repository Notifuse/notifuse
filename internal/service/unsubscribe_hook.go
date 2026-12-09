//go:build !integration

package service

import "context"

// SetUnsubscribeBeforeRecipientReadHook does nothing outside integration builds: see
// unsubscribe_hook_integration.go.
func SetUnsubscribeBeforeRecipientReadHook(func(ctx context.Context, messageID string)) {}

func unsubscribeBeforeRecipientRead(context.Context, string) {}
