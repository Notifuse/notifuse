//go:build integration

package repository

import (
	"context"
	"sync"
)

// The integration tests stop UpsertCompany between its resolution and its writes, to create
// the same company from another call in between.
var (
	companyUpsertHookMu sync.RWMutex
	companyUpsertHook   func(ctx context.Context, firstDomain string)
)

// SetCompanyUpsertAfterResolveHook installs the function UpsertCompany calls after each
// resolution, with the first requested domain, before any write (nil removes it).
func SetCompanyUpsertAfterResolveHook(hook func(ctx context.Context, firstDomain string)) {
	companyUpsertHookMu.Lock()
	defer companyUpsertHookMu.Unlock()
	companyUpsertHook = hook
}

func companyUpsertAfterResolve(ctx context.Context, firstDomain string) {
	companyUpsertHookMu.RLock()
	hook := companyUpsertHook
	companyUpsertHookMu.RUnlock()
	if hook != nil {
		hook(ctx, firstDomain)
	}
}
