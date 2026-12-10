//go:build integration

package templatecompanies

import (
	"context"
	"sync"
	"time"
)

// The integration tests hold a send at Load's start, before the budget is computed, to bring
// it close to its deadline.
var (
	beforeReadHookMu sync.RWMutex
	beforeReadHook   func(ctx context.Context, deadline time.Time)
)

// SetBeforeReadHook installs the function Load calls first, with the send's deadline (nil
// removes it).
func SetBeforeReadHook(hook func(ctx context.Context, deadline time.Time)) {
	beforeReadHookMu.Lock()
	defer beforeReadHookMu.Unlock()
	beforeReadHook = hook
}

func beforeRead(ctx context.Context, deadline time.Time) {
	beforeReadHookMu.RLock()
	hook := beforeReadHook
	beforeReadHookMu.RUnlock()
	if hook != nil {
		hook(ctx, deadline)
	}
}
