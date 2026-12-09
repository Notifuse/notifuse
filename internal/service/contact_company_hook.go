//go:build !integration

package service

import "context"

// SetContactImportAfterDomainReadHook does nothing outside integration builds: see
// contact_company_hook_integration.go.
func SetContactImportAfterDomainReadHook(func(ctx context.Context)) {}

func contactImportAfterDomainRead(context.Context) {}

// SetContactsWithCompaniesBeforeReadHook does nothing outside integration builds: see
// contact_company_hook_integration.go.
func SetContactsWithCompaniesBeforeReadHook(func(ctx context.Context, contactIDs []string)) {}

func contactsWithCompaniesBeforeRead(context.Context, []string) {}
