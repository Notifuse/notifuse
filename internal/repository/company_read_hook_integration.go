//go:build integration

package repository

import (
	"context"
	"sync"
)

// The integration tests stop a company read right after it has read the company rows, to commit
// a write in between and check that the read still returns one version of each company.
var (
	companyReadHookMu sync.RWMutex
	companyReadHook   func(ctx context.Context)
)

// SetCompanyReadAfterRowsHook installs the function a company read (get or list) calls once it
// has read the company rows (nil removes it). Reads inside an upsert call it too.
func SetCompanyReadAfterRowsHook(hook func(ctx context.Context)) {
	companyReadHookMu.Lock()
	defer companyReadHookMu.Unlock()
	companyReadHook = hook
}

func companyReadAfterRows(ctx context.Context) {
	companyReadHookMu.RLock()
	hook := companyReadHook
	companyReadHookMu.RUnlock()
	if hook != nil {
		hook(ctx)
	}
}
