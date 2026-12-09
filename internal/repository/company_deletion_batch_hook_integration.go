//go:build integration

package repository

import (
	"context"
	"sync"
)

// The integration tests stop a deletion batch once it has read the links it removes, before
// it locks their contacts, to let another transaction delete one of those contacts in between.
var (
	companyDeletionBatchHookMu       sync.RWMutex
	companyDeletionAfterLinkReadHook func(ctx context.Context, companyID string, contactIDs []string)
)

// SetCompanyDeletionAfterLinkReadHook installs the function a deletion batch calls once it has
// read the contacts of the company's links, before it locks them (nil removes it).
func SetCompanyDeletionAfterLinkReadHook(hook func(ctx context.Context, companyID string, contactIDs []string)) {
	companyDeletionBatchHookMu.Lock()
	defer companyDeletionBatchHookMu.Unlock()
	companyDeletionAfterLinkReadHook = hook
}

func companyDeletionAfterLinkRead(ctx context.Context, companyID string, contactIDs []string) {
	companyDeletionBatchHookMu.RLock()
	hook := companyDeletionAfterLinkReadHook
	companyDeletionBatchHookMu.RUnlock()
	if hook != nil {
		hook(ctx, companyID, contactIDs)
	}
}
