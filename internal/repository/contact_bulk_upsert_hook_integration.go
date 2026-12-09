//go:build integration

package repository

import (
	"context"
	"sync"
)

// The integration tests stop BulkUpsertContacts once it has locked the stored contacts of
// its chunk, before its write, to create a contact at an address of the chunk from another
// connection in between.
var (
	contactBulkUpsertHookMu sync.RWMutex
	contactBulkUpsertHook   func(ctx context.Context, emails []string)
)

// SetContactBulkUpsertAfterLockHook installs the function BulkUpsertContacts calls after it
// locked the contacts of its chunk, with the chunk's emails, before its write (nil removes it).
func SetContactBulkUpsertAfterLockHook(hook func(ctx context.Context, emails []string)) {
	contactBulkUpsertHookMu.Lock()
	defer contactBulkUpsertHookMu.Unlock()
	contactBulkUpsertHook = hook
}

func contactBulkUpsertAfterLock(ctx context.Context, emails []string) {
	contactBulkUpsertHookMu.RLock()
	hook := contactBulkUpsertHook
	contactBulkUpsertHookMu.RUnlock()
	if hook != nil {
		hook(ctx, emails)
	}
}
