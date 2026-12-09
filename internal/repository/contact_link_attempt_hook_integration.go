//go:build integration

package repository

import (
	"context"
	"sync"
)

// The integration tests stop WriteContactLinks inside an attempt and between two attempts:
//   - between its two reads of the company identifiers, once the companies are locked, to
//     move a domain or an external_id to another company in between;
//   - after an attempt that must start again, before the next one begins, to change the
//     contact from another connection once the failed attempt released it.
var (
	contactLinkAttemptHookMu      sync.RWMutex
	contactLinksBetweenAliasHook  func(ctx context.Context, contactID string)
	contactLinksBeforeRetryHookFn func(ctx context.Context, attempt int)
)

// SetContactLinksBetweenAliasReadsHook installs the function WriteContactLinks calls on
// every attempt after its first read of the company identifiers and the lock of the
// companies, before its second read (nil removes it).
func SetContactLinksBetweenAliasReadsHook(hook func(ctx context.Context, contactID string)) {
	contactLinkAttemptHookMu.Lock()
	defer contactLinkAttemptHookMu.Unlock()
	contactLinksBetweenAliasHook = hook
}

func contactLinksBetweenAliasReads(ctx context.Context, contactID string) {
	contactLinkAttemptHookMu.RLock()
	hook := contactLinksBetweenAliasHook
	contactLinkAttemptHookMu.RUnlock()
	if hook != nil {
		hook(ctx, contactID)
	}
}

// SetContactLinksBeforeRetryHook installs the function WriteContactLinks calls before each
// attempt after the first, with the number of that attempt (nil removes it).
func SetContactLinksBeforeRetryHook(hook func(ctx context.Context, attempt int)) {
	contactLinkAttemptHookMu.Lock()
	defer contactLinkAttemptHookMu.Unlock()
	contactLinksBeforeRetryHookFn = hook
}

func contactLinksBeforeRetry(ctx context.Context, attempt int) {
	contactLinkAttemptHookMu.RLock()
	hook := contactLinksBeforeRetryHookFn
	contactLinkAttemptHookMu.RUnlock()
	if hook != nil {
		hook(ctx, attempt)
	}
}
