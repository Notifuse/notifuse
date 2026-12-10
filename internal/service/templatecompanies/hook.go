//go:build !integration

package templatecompanies

import (
	"context"
	"time"
)

// SetBeforeReadHook does nothing outside integration builds: see hook_integration.go.
func SetBeforeReadHook(func(ctx context.Context, deadline time.Time)) {}

func beforeRead(context.Context, time.Time) {}
