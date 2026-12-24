package domain

import (
	"fmt"
	"reflect"
	"strings"
)

// credentialSlot is one credential of a settings struct: the field holding it in clear and
// the Encrypted field holding what is stored.
type credentialSlot struct {
	path      string // JSON path of the encrypted field
	encrypted reflect.Value
	plain     reflect.Value
}

// credentialSlots lists the credentials reachable from v, a non-nil pointer to a struct, under
// the JSON path prefix. Derived from the types like EncryptedFieldPaths, so a credential added
// to them is included. An Encrypted field pairs with the field of the same name without the
// prefix.
func credentialSlots(v any, prefix string) []credentialSlot {
	return structCredentialSlots(reflect.ValueOf(v), prefix)
}

func structCredentialSlots(v reflect.Value, prefix string) []credentialSlot {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return nil
	}

	var slots []credentialSlot
	for i := 0; i < v.NumField(); i++ {
		field := v.Type().Field(i)
		if !field.IsExported() {
			continue
		}
		path := strings.Split(field.Tag.Get("json"), ",")[0]
		if path == "" || path == "-" {
			continue
		}
		if prefix != "" {
			path = prefix + "." + path
		}
		if name, ok := strings.CutPrefix(field.Name, "Encrypted"); ok && field.Type.Kind() == reflect.String {
			slots = append(slots, credentialSlot{path: path, encrypted: v.Field(i), plain: v.FieldByName(name)})
			continue
		}
		slots = append(slots, structCredentialSlots(v.Field(i), path)...)
	}
	return slots
}

// checkSentCiphertexts refuses the encrypted credentials of a request, except the ones the
// integration already stores in the same place.
//
// Every workspace of an instance encrypts with the same key: a value copied from another
// workspace, or from another field, would open here and be used or shown as if its sender
// knew it. A credential comes in clear, or is left out to keep the stored one.
//
// An encrypted value sent along with the credential in clear is dropped: the one in clear is
// what the caller sets, and it is encrypted on save.
func checkSentCiphertexts(sent, stored []credentialSlot) error {
	kept := make(map[string]string, len(stored))
	for _, slot := range stored {
		kept[slot.path] = slot.encrypted.String()
	}
	for _, slot := range sent {
		value := slot.encrypted.String()
		if value == "" {
			continue
		}
		if slot.plain.String() != "" {
			slot.encrypted.SetString("")
			continue
		}
		if value != kept[slot.path] {
			return NewValidationError(fmt.Sprintf(
				"%s is not accepted: send the credential itself, or leave it out of an update to keep the stored one", slot.path))
		}
	}
	return nil
}

// integrationCredentialSlots lists the credentials of an integration's settings, under the
// names the integration requests give them.
func integrationCredentialSlots(email *EmailProvider, supabase *SupabaseIntegrationSettings, llm *LLMProvider,
	firecrawl *FirecrawlSettings, turnstile *TurnstileSettings) []credentialSlot {
	slots := credentialSlots(email, "provider")
	slots = append(slots, credentialSlots(supabase, "supabase_settings")...)
	slots = append(slots, credentialSlots(llm, "llm_provider")...)
	slots = append(slots, credentialSlots(firecrawl, "firecrawl_settings")...)
	return append(slots, credentialSlots(turnstile, "turnstile_settings")...)
}

// checkSentCiphertexts refuses any encrypted credential: a new integration stores none yet.
// It runs before the settings are validated, which encrypts the credentials sent in clear.
func (r *CreateIntegrationRequest) checkSentCiphertexts() error {
	return checkSentCiphertexts(integrationCredentialSlots(&r.Provider, r.SupabaseSettings, r.LLMProvider,
		r.FirecrawlSettings, r.TurnstileSettings), nil)
}

// CheckSentCiphertexts refuses an encrypted credential that stored does not hold in the same
// place.
func (r *UpdateIntegrationRequest) CheckSentCiphertexts(stored *Integration) error {
	return checkSentCiphertexts(
		integrationCredentialSlots(&r.Provider, r.SupabaseSettings, r.LLMProvider, r.FirecrawlSettings, r.TurnstileSettings),
		integrationCredentialSlots(&stored.EmailProvider, stored.SupabaseSettings, stored.LLMProvider,
			stored.FirecrawlSettings, stored.TurnstileSettings))
}

// CheckSentCiphertext refuses an encrypted S3 secret key that stored does not hold, for the
// reason checkSentCiphertexts gives.
func (f *FileManagerSettings) CheckSentCiphertext(stored FileManagerSettings) error {
	return checkSentCiphertexts(credentialSlots(f, "file_manager"), credentialSlots(&stored, "file_manager"))
}
