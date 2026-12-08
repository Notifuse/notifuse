//go:build !integration

package repository

import "context"

// SetCompanyUpsertAfterResolveHook does nothing outside integration builds: see
// company_upsert_hook_integration.go.
func SetCompanyUpsertAfterResolveHook(func(ctx context.Context, firstDomain string)) {}

func companyUpsertAfterResolve(context.Context, string) {}
