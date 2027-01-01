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
// The encrypted forms go too. They open under the instance secret key, which every
// workspace shares, and no client needs them: an integration says which credentials are set
// in ConfiguredCredentials. Non-secret context (hostnames, usernames, access key ids) is left
// alone, so the settings UI can still say which account an integration is connected as.

// credentialHintMinLength is the shortest secret that earns a hint. Four
// characters of a six-character secret is most of it; below this threshold the
// console still knows the credential is set, from ConfiguredCredentials.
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
// Redact() is calibrated for a member: it says which credentials are configured, and
// keeps a few characters of each as a recognition hint. Both assume the caller is
// inside the workspace. On the invitation route they are not — they hold a token and
// may never accept it — so neither applies.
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

// Redact removes every credential from the workspace, in place.
//
// Safe on a nil receiver so boundary call sites need no guard.
func (w *Workspace) Redact() {
	if w == nil {
		return
	}

	// Signs every notification center link and encrypts message data.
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

// Redact removes every credential from a single integration, encrypted or not.
func (i *Integration) Redact() {
	if i == nil {
		return
	}

	hints := map[string]string{}
	var configured []string
	record := func(key, secret, encrypted string) {
		if secret != "" || encrypted != "" {
			configured = append(configured, key)
		}
		if h := credentialHint(secret); h != "" {
			hints[key] = h
		}
	}

	if e := &i.EmailProvider; true {
		if e.SES != nil {
			record("ses.secret_key", e.SES.SecretKey, e.SES.EncryptedSecretKey)
		}
		if e.SMTP != nil {
			record("smtp.password", e.SMTP.Password, e.SMTP.EncryptedPassword)
			record("smtp.oauth2_client_secret", e.SMTP.OAuth2ClientSecret, e.SMTP.EncryptedOAuth2ClientSecret)
			record("smtp.oauth2_refresh_token", e.SMTP.OAuth2RefreshToken, e.SMTP.EncryptedOAuth2RefreshToken)
		}
		if e.SparkPost != nil {
			record("sparkpost.api_key", e.SparkPost.APIKey, e.SparkPost.EncryptedAPIKey)
		}
		if e.Postmark != nil {
			record("postmark.server_token", e.Postmark.ServerToken, e.Postmark.EncryptedServerToken)
		}
		if e.Mailgun != nil {
			record("mailgun.api_key", e.Mailgun.APIKey, e.Mailgun.EncryptedAPIKey)
		}
		if e.Mailjet != nil {
			record("mailjet.api_key", e.Mailjet.APIKey, e.Mailjet.EncryptedAPIKey)
			record("mailjet.secret_key", e.Mailjet.SecretKey, e.Mailjet.EncryptedSecretKey)
		}
		if e.SendGrid != nil {
			record("sendgrid.api_key", e.SendGrid.APIKey, e.SendGrid.EncryptedAPIKey)
		}
	}
	if i.LLMProvider != nil {
		if i.LLMProvider.Anthropic != nil {
			record("anthropic.api_key", i.LLMProvider.Anthropic.APIKey, i.LLMProvider.Anthropic.EncryptedAPIKey)
		}
		if i.LLMProvider.OpenAI != nil {
			record("openai.api_key", i.LLMProvider.OpenAI.APIKey, i.LLMProvider.OpenAI.EncryptedAPIKey)
		}
		if i.LLMProvider.Gemini != nil {
			record("gemini.api_key", i.LLMProvider.Gemini.APIKey, i.LLMProvider.Gemini.EncryptedAPIKey)
		}
	}
	if i.FirecrawlSettings != nil {
		record("firecrawl.api_key", i.FirecrawlSettings.APIKey, i.FirecrawlSettings.EncryptedAPIKey)
	}
	if i.TurnstileSettings != nil {
		record("turnstile.secret_key", i.TurnstileSettings.SecretKey, i.TurnstileSettings.EncryptedSecretKey)
	}
	if i.SupabaseSettings != nil {
		record("supabase.auth_email_hook.signature_key", i.SupabaseSettings.AuthEmailHook.SignatureKey, i.SupabaseSettings.AuthEmailHook.EncryptedSignatureKey)
		record("supabase.before_user_created_hook.signature_key", i.SupabaseSettings.BeforeUserCreatedHook.SignatureKey, i.SupabaseSettings.BeforeUserCreatedHook.EncryptedSignatureKey)
	}

	// It never has a hint: the one of SES is not secret, but tells the AWS account.
	if i.WebhookSecret != WebhookSecretMissing {
		record("webhook_secret", "", i.EncryptedWebhookSecret)
	}

	// nil rather than an empty map, so "no credentials configured" serialises as
	// an absent field instead of {}.
	if len(hints) > 0 {
		i.CredentialHints = hints
	} else {
		i.CredentialHints = nil
	}
	i.ConfiguredCredentials = configured

	for _, slot := range credentialSlots(i, "") {
		slot.encrypted.SetString("")
	}

	i.EmailProvider.Redact()
	i.WebhookSecret = ""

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
		e.SMTP.Username = MaskSMTPUsername(e.SMTP.Username, e.SMTP.Password)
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
