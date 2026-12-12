//go:build !integration

package repository

import "context"

// SetCompanyReadAfterRowsHook does nothing outside integration builds: see
// company_read_hook_integration.go.
func SetCompanyReadAfterRowsHook(func(ctx context.Context)) {}

func companyReadAfterRows(context.Context) {}
