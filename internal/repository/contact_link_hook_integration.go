//go:build integration

package repository

import (
	"context"
	"sync"
)

// The integration tests stop WriteContactLinks:
//   - once its links are written, before its commit, while it holds the contact's row: another
//     transaction then deletes the contact or waits on a lock the commit's deferred triggers take;
//   - after each read of the company aliases, to change a company between the two reads.
var (
	contactLinksHookMu             sync.RWMutex
	contactLinksBeforeCommitHook   func(ctx context.Context, contactID string)
	contactLinksAfterAliasReadHook func(ctx context.Context, contactID string, read int)
)

// SetContactLinksBeforeCommitHook installs the function WriteContactLinks calls after its
// last link write, before tx.Commit(), on every attempt (nil removes it).
func SetContactLinksBeforeCommitHook(hook func(ctx context.Context, contactID string)) {
	contactLinksHookMu.Lock()
	defer contactLinksHookMu.Unlock()
	contactLinksBeforeCommitHook = hook
}

func contactLinksBeforeCommit(ctx context.Context, contactID string) {
	contactLinksHookMu.RLock()
	hook := contactLinksBeforeCommitHook
	contactLinksHookMu.RUnlock()
	if hook != nil {
		hook(ctx, contactID)
	}
}

// SetContactLinksAfterAliasReadHook installs the function WriteContactLinks calls after each
// read of the company aliases of an attempt: read is 1 after the first read, 2 after the read
// made once the companies are locked (nil removes it).
func SetContactLinksAfterAliasReadHook(hook func(ctx context.Context, contactID string, read int)) {
	contactLinksHookMu.Lock()
	defer contactLinksHookMu.Unlock()
	contactLinksAfterAliasReadHook = hook
}

func contactLinksAfterAliasRead(ctx context.Context, contactID string, read int) {
	contactLinksHookMu.RLock()
	hook := contactLinksAfterAliasReadHook
	contactLinksHookMu.RUnlock()
	if hook != nil {
		hook(ctx, contactID, read)
	}
}
