//go:build !integration

package repository

import "context"

// SetCompanyFanOutAfterBatchHook does nothing outside integration builds: see
// company_fanout_hook_integration.go.
func SetCompanyFanOutAfterBatchHook(func(ctx context.Context, companyID string)) {}

func companyFanOutAfterBatch(context.Context, string) {}
