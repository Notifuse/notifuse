package domain

import "unicode/utf8"

// Redaction of decrypted credentials before a workspace leaves the process.
//
// INVARIANT: a Workspace must never be serialised to a client as-loaded.
//
// Every repository read path calls Workspace.AfterLoad, which decrypts each
// integration's credentials into plain JSON-tagged fields, because that is what
// the sending code needs. Those fields are for internal use only.
//
// Redact belongs at the HTTP boundary, not in the service or repository, because
// the same loaded workspace is what the email path signs and sends with. Any new
// endpoint that returns a Workspace must call it.
//
// An integration's encrypted forms are left in place: the console distinguishes
// "configured" from "not set" by their presence. They are only as safe as the
// instance secret key.
// The workspace's own encrypted secret key is not left in place: no client reads
// it, and a settings save never takes it from the request. Non-secret context —
// hostnames, usernames, access key ids — is left alone, so the settings UI can
// still say which account an integration is connected as.

// credentialHintMinLength is the shortest secret that earns a hint. Four
// characters of a six-character secret is most of it; below this threshold the
// console still knows the credential is set, from the encrypted field.
const credentialHintMinLength = 8

// credentialHintLength is how much of the tail is shown.
const credentialHintLength = 4

// credentialHint returns the last few characters of a secret, or "" when the
// secret is unset or too short to give any away safely.
//
// Counted in runes, not bytes, so a multi-byte character cannot be sliced in
// half into invalid UTF-8.
func credentialHint(secret string) string {
	if utf8.RuneCountInString(secret) < credentialHintMinLength {
		return ""
	}
	r := []rune(secret)
	return string(r[len(r)-credentialHintLength:])
}

// RedactForPublic strips a workspace down to what an UNAUTHENTICATED caller may
// see, for /api/workspaces.verifyInvitationToken.
//
// Redact() is calibrated for a member: it keeps the encrypted forms so the
// console can show "configured", and keeps a few characters of each credential as
// a recognition hint. Both assume the caller is inside the workspace. On the
// invitation route they are not — they hold a token and may never accept it — so
// neither applies.
//
// The invitation page renders the workspace's name and nothing else, so the
// integrations and the file storage settings go entirely: which email provider,
// LLM or bucket a workspace uses is not an invitee's business before they have
// joined.
func (w *Workspace) RedactForPublic() {
	if w == nil {
		return
	}
	w.Redact()
	w.Integrations = nil
	w.Settings.FileManager = FileManagerSettings{}
}

// Redact removes every decrypted credential from the workspace, in place.
//
// Safe on a nil receiver so boundary call sites need no guard.
func (w *Workspace) Redact() {
	if w == nil {
		return
	}

	// Signs every notification center link and encrypts message data. Its
	// encrypted form needs only the instance secret key, which an installation may
	// have taken from a published example.
	w.Settings.EncryptedSecretKey = ""

	// The console reads DKIM keys from workspaces.listDKIMDomains only: neither the
	// public nor the encrypted private keys go out with the workspace.
	w.Settings.DKIMKeys = nil

	// The file storage secret is used server-side only: the backend lists, deletes
	// and signs the upload URLs (files.* endpoints), so no client needs it. The
	// response says whether one is set, with a hint when it is long enough to give
	// one, as the integrations do.
	fm := &w.Settings.FileManager
	fm.HasSecretKey = fm.SecretKey != "" || fm.EncryptedSecretKey != ""
	fm.SecretKeyHint = credentialHint(fm.SecretKey)
	fm.SecretKey = ""
	fm.EncryptedSecretKey = ""

	for i := range w.Integrations {
		w.Integrations[i].Redact()
	}
}

// Redact removes every decrypted credential from a single integration.
func (i *Integration) Redact() {
	if i == nil {
		return
	}

	hints := map[string]string{}
	record := func(key, secret string) {
		if h := credentialHint(secret); h != "" {
			hints[key] = h
		}
	}

	if e := &i.EmailProvider; true {
		if e.SES != nil {
			record("ses.secret_key", e.SES.SecretKey)
		}
		if e.SMTP != nil {
			record("smtp.password", e.SMTP.Password)
			record("smtp.oauth2_client_secret", e.SMTP.OAuth2ClientSecret)
			record("smtp.oauth2_refresh_token", e.SMTP.OAuth2RefreshToken)
		}
		if e.SparkPost != nil {
			record("sparkpost.api_key", e.SparkPost.APIKey)
		}
		if e.Postmark != nil {
			record("postmark.server_token", e.Postmark.ServerToken)
		}
		if e.Mailgun != nil {
			record("mailgun.api_key", e.Mailgun.APIKey)
		}
		if e.Mailjet != nil {
			record("mailjet.api_key", e.Mailjet.APIKey)
			record("mailjet.secret_key", e.Mailjet.SecretKey)
		}
		if e.SendGrid != nil {
			record("sendgrid.api_key", e.SendGrid.APIKey)
		}
	}
	if i.LLMProvider != nil {
		if i.LLMProvider.Anthropic != nil {
			record("anthropic.api_key", i.LLMProvider.Anthropic.APIKey)
		}
		if i.LLMProvider.OpenAI != nil {
			record("openai.api_key", i.LLMProvider.OpenAI.APIKey)
		}
		if i.LLMProvider.Gemini != nil {
			record("gemini.api_key", i.LLMProvider.Gemini.APIKey)
		}
	}
	if i.FirecrawlSettings != nil {
		record("firecrawl.api_key", i.FirecrawlSettings.APIKey)
	}
	if i.TurnstileSettings != nil {
		record("turnstile.secret_key", i.TurnstileSettings.SecretKey)
	}
	if i.SupabaseSettings != nil {
		record("supabase.auth_email_hook.signature_key", i.SupabaseSettings.AuthEmailHook.SignatureKey)
		record("supabase.before_user_created_hook.signature_key", i.SupabaseSettings.BeforeUserCreatedHook.SignatureKey)
	}

	// nil rather than an empty map, so "no credentials configured" serialises as
	// an absent field instead of {}.
	if len(hints) > 0 {
		i.CredentialHints = hints
	} else {
		i.CredentialHints = nil
	}

	i.EmailProvider.Redact()

	if i.LLMProvider != nil {
		if i.LLMProvider.Anthropic != nil {
			i.LLMProvider.Anthropic.APIKey = ""
		}
		if i.LLMProvider.OpenAI != nil {
			i.LLMProvider.OpenAI.APIKey = ""
		}
		if i.LLMProvider.Gemini != nil {
			i.LLMProvider.Gemini.APIKey = ""
		}
	}

	if i.FirecrawlSettings != nil {
		i.FirecrawlSettings.APIKey = ""
	}

	if i.TurnstileSettings != nil {
		i.TurnstileSettings.SecretKey = ""
	}

	if i.SupabaseSettings != nil {
		i.SupabaseSettings.AuthEmailHook.SignatureKey = ""
		i.SupabaseSettings.BeforeUserCreatedHook.SignatureKey = ""
	}
}

// Redact removes every decrypted credential from an email provider.
//
// Deliberately NOT gated on Kind, unlike EncryptSecretKeys. Kind says which
// provider is active, not which structs hold data: switching a workspace from
// SES to SMTP leaves the SES block populated, and a Kind-gated redaction would
// serve those stale credentials to every member.
func (e *EmailProvider) Redact() {
	if e == nil {
		return
	}

	if e.SES != nil {
		e.SES.SecretKey = ""
	}
	if e.SMTP != nil {
		e.SMTP.Password = ""
		e.SMTP.OAuth2ClientSecret = ""
		e.SMTP.OAuth2RefreshToken = ""
	}
	if e.SparkPost != nil {
		e.SparkPost.APIKey = ""
	}
	if e.Postmark != nil {
		e.Postmark.ServerToken = ""
	}
	if e.Mailgun != nil {
		e.Mailgun.APIKey = ""
	}
	if e.Mailjet != nil {
		e.Mailjet.APIKey = ""
		e.Mailjet.SecretKey = ""
	}
	if e.SendGrid != nil {
		e.SendGrid.APIKey = ""
	}
}
