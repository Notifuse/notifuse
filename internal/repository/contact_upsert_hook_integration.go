//go:build integration

package repository

import (
	"context"
	"sync"
)

// The integration tests stop UpsertContact between its lookup and its write, to write the
// same contact from another connection in between:
//   - after a lookup that found no contact, before the insert;
//   - after a lookup that found a contact, before the lock of its row;
//   - after the commit, before the caller reads the contact back.
var (
	contactUpsertHookMu          sync.RWMutex
	contactUpsertHook            func(ctx context.Context, email string)
	contactUpsertBeforeLockHook  func(ctx context.Context, contactID string)
	contactUpsertAfterCommitHook func(ctx context.Context, contactID string)
)

// SetContactUpsertAfterLookupHook installs the function UpsertContact calls after a lookup
// that found no contact, before it inserts one (nil removes it).
func SetContactUpsertAfterLookupHook(hook func(ctx context.Context, email string)) {
	contactUpsertHookMu.Lock()
	defer contactUpsertHookMu.Unlock()
	contactUpsertHook = hook
}

func contactUpsertAfterLookup(ctx context.Context, email string) {
	contactUpsertHookMu.RLock()
	hook := contactUpsertHook
	contactUpsertHookMu.RUnlock()
	if hook != nil {
		hook(ctx, email)
	}
}

// SetContactUpsertBeforeLockHook installs the function UpsertContact calls after a lookup
// that found the contact to update, before it locks that contact's row (nil removes it).
func SetContactUpsertBeforeLockHook(hook func(ctx context.Context, contactID string)) {
	contactUpsertHookMu.Lock()
	defer contactUpsertHookMu.Unlock()
	contactUpsertBeforeLockHook = hook
}

func contactUpsertBeforeLock(ctx context.Context, contactID string) {
	contactUpsertHookMu.RLock()
	hook := contactUpsertBeforeLockHook
	contactUpsertHookMu.RUnlock()
	if hook != nil {
		hook(ctx, contactID)
	}
}

// SetContactUpsertAfterCommitHook installs the function UpsertContact calls once its write
// is committed, before it returns the contact's id to its caller (nil removes it).
func SetContactUpsertAfterCommitHook(hook func(ctx context.Context, contactID string)) {
	contactUpsertHookMu.Lock()
	defer contactUpsertHookMu.Unlock()
	contactUpsertAfterCommitHook = hook
}

func contactUpsertAfterCommit(ctx context.Context, contactID string) {
	contactUpsertHookMu.RLock()
	hook := contactUpsertAfterCommitHook
	contactUpsertHookMu.RUnlock()
	if hook != nil {
		hook(ctx, contactID)
	}
}
