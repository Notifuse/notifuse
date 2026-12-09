//go:build integration

package repository

import (
	"context"
	"sync"
)

// The integration tests stop a deletion attempt between its empty batch, committed, and its
// end step, to let another worker finalize the same company in between.
var (
	companyDeletionHookMu             sync.RWMutex
	companyDeletionBeforeFinalizeHook func(ctx context.Context, companyID string)
)

// SetCompanyDeletionBeforeFinalizeHook installs the function RunCompanyDeletionAttempt calls
// once the empty batch of a company is committed, before its end step (nil removes it).
func SetCompanyDeletionBeforeFinalizeHook(hook func(ctx context.Context, companyID string)) {
	companyDeletionHookMu.Lock()
	defer companyDeletionHookMu.Unlock()
	companyDeletionBeforeFinalizeHook = hook
}

func companyDeletionBeforeFinalize(ctx context.Context, companyID string) {
	companyDeletionHookMu.RLock()
	hook := companyDeletionBeforeFinalizeHook
	companyDeletionHookMu.RUnlock()
	if hook != nil {
		hook(ctx, companyID)
	}
}
