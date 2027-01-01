package domain

import "strings"

// A stored credential is only reused for the server it was entered for: another server asks
// for it again.
// These functions tell whether two settings reach the same server; SameStorageAccount is
// their sibling for the file storage.

// SameCredentialHost reports whether two URLs have the same scheme and host.
func SameCredentialHost(a, b string) bool {
	return storageHost(strings.TrimSpace(a)) == storageHost(strings.TrimSpace(b))
}

// SameSMTPServer reports whether two settings reach the same SMTP server, without turning TLS
// off. The port may change: 587 to 465 is an ordinary edit.
func SameSMTPServer(updated, stored SMTPSettings) bool {
	return comparableHost(strings.TrimSpace(updated.Host)) == comparableHost(strings.TrimSpace(stored.Host)) &&
		(updated.UseTLS || !stored.UseTLS)
}

// SameSparkPostServer reports whether two settings call the same SparkPost API.
func SameSparkPostServer(a, b SparkPostSettings) bool {
	return SameCredentialHost(orDefault(a.Endpoint, defaultSparkPostEndpoint), orDefault(b.Endpoint, defaultSparkPostEndpoint))
}

// SameOpenAIServer reports whether two settings call the same OpenAI-compatible API.
func SameOpenAIServer(a, b OpenAISettings) bool {
	return SameCredentialHost(orDefault(a.BaseURL, defaultOpenAIBaseURL), orDefault(b.BaseURL, defaultOpenAIBaseURL))
}

// SameFirecrawlServer reports whether two settings call the same Firecrawl API.
func SameFirecrawlServer(a, b FirecrawlSettings) bool {
	return SameCredentialHost(a.GetBaseURL(), b.GetBaseURL())
}

const (
	defaultSparkPostEndpoint = "https://api.sparkpost.com"
	defaultOpenAIBaseURL     = "https://api.openai.com"
)

func orDefault(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}
