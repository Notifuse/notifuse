//go:build integration

package service

import (
	"context"
	"sync"
)

// The integration tests stop the contact service between two of its reads:
//   - BatchImportContacts after it read which email domains belong to a company, before it
//     writes the first line, to delete a company or move a domain in between;
//   - ContactsWithCompanies after the contacts were read, before their companies are, to
//     change which contact holds an address in between.
var (
	contactCompanyHookMu               sync.RWMutex
	contactImportAfterDomainReadHookFn func(ctx context.Context)
	contactsWithCompaniesBeforeReadFn  func(ctx context.Context, contactIDs []string)
)

// SetContactImportAfterDomainReadHook installs the function BatchImportContacts calls after
// its read of the companies' email domains, before it writes any line (nil removes it).
func SetContactImportAfterDomainReadHook(hook func(ctx context.Context)) {
	contactCompanyHookMu.Lock()
	defer contactCompanyHookMu.Unlock()
	contactImportAfterDomainReadHookFn = hook
}

func contactImportAfterDomainRead(ctx context.Context) {
	contactCompanyHookMu.RLock()
	hook := contactImportAfterDomainReadHookFn
	contactCompanyHookMu.RUnlock()
	if hook != nil {
		hook(ctx)
	}
}

// SetContactsWithCompaniesBeforeReadHook installs the function ContactsWithCompanies calls
// with the ids of the contacts it was given, before it reads their companies (nil removes it).
func SetContactsWithCompaniesBeforeReadHook(hook func(ctx context.Context, contactIDs []string)) {
	contactCompanyHookMu.Lock()
	defer contactCompanyHookMu.Unlock()
	contactsWithCompaniesBeforeReadFn = hook
}

func contactsWithCompaniesBeforeRead(ctx context.Context, contactIDs []string) {
	contactCompanyHookMu.RLock()
	hook := contactsWithCompaniesBeforeReadFn
	contactCompanyHookMu.RUnlock()
	if hook != nil {
		hook(ctx, contactIDs)
	}
}
