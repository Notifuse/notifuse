//go:build integration

package repository

import (
	"context"
	"sync"
)

// The integration tests stop a fan-out batch once its statement has run, its locks held, before
// its commit: to show how long it holds them, and to interrupt it before the commit.
var (
	companyFanOutHookMu         sync.RWMutex
	companyFanOutAfterBatchHook func(ctx context.Context, companyID string)
)

// SetCompanyFanOutAfterBatchHook installs the function a fan-out batch calls after its
// statement and before its commit (nil removes it).
func SetCompanyFanOutAfterBatchHook(hook func(ctx context.Context, companyID string)) {
	companyFanOutHookMu.Lock()
	defer companyFanOutHookMu.Unlock()
	companyFanOutAfterBatchHook = hook
}

func companyFanOutAfterBatch(ctx context.Context, companyID string) {
	companyFanOutHookMu.RLock()
	hook := companyFanOutAfterBatchHook
	companyFanOutHookMu.RUnlock()
	if hook != nil {
		hook(ctx, companyID)
	}
}

// CompanyFanOutBatchStatement is the statement of a fan-out batch, for the integration tests
// that read its plan.
const CompanyFanOutBatchStatement = companyFanOutBatchSQL
