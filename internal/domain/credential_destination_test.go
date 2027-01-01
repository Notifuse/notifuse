package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSameCredentialHost(t *testing.T) {
	cases := []struct {
		name, a, b string
		want       bool
	}{
		{"identical", "https://openrouter.ai/api/v1", "https://openrouter.ai/api/v1", true},
		{"another path on the same host", "https://openrouter.ai/api/v2", "https://openrouter.ai/api/v1", true},
		{"case and trailing slash", "https://OpenRouter.ai/", "https://openrouter.ai", true},
		{"another host", "https://other.example", "https://openrouter.ai/api/v1", false},
		{"https to http", "http://openrouter.ai", "https://openrouter.ai", false},
		{"the default port written out asks again", "https://openrouter.ai:443", "https://openrouter.ai", false},
		{"another port", "https://openrouter.ai:8443", "https://openrouter.ai", false},
		{"a host after an @", "https://openrouter.ai@other.example", "https://openrouter.ai", false},
		{"a longer host", "https://openrouter.ai.other.example", "https://openrouter.ai", false},
		{"a dotted capital I is another letter", "https://ap\u0130.example.com", "https://api.example.com", false},
		{"the same letter, percent-encoded", "https://ap%C4%B0.example.com", "https://api.example.com", false},
		{"an international name and its ASCII form", "https://B\u00fccher.example", "https://xn--bcher-kva.example", true},
		{"an international name on another port", "https://b\u00fccher.example:8443", "https://xn--bcher-kva.example", false},
		{"IPv6", "https://[2001:DB8::1]:8443/v1", "https://[2001:db8::1]:8443", true},
		{"a host with an underscore", "https://my_host.example/v2", "https://My_Host.example", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, SameCredentialHost(tc.a, tc.b)) })
	}
}

func TestSameProviderServerTreatsAnEmptyAddressAsTheDefaultOne(t *testing.T) {
	assert.True(t, SameOpenAIServer(OpenAISettings{}, OpenAISettings{BaseURL: "https://api.openai.com/v1"}))
	assert.False(t, SameOpenAIServer(OpenAISettings{BaseURL: "https://other.example"}, OpenAISettings{}))
	assert.True(t, SameFirecrawlServer(FirecrawlSettings{}, FirecrawlSettings{BaseURL: "https://api.firecrawl.dev"}))
	assert.False(t, SameFirecrawlServer(FirecrawlSettings{BaseURL: "http://127.0.0.1:8080"}, FirecrawlSettings{}))
	assert.True(t, SameSparkPostServer(SparkPostSettings{}, SparkPostSettings{Endpoint: "https://api.sparkpost.com"}))
	assert.False(t, SameSparkPostServer(SparkPostSettings{Endpoint: "https://api.eu.sparkpost.com"}, SparkPostSettings{}))
}

func TestSameSMTPServer(t *testing.T) {
	stored := SMTPSettings{Host: "smtp.example.com", Port: 587, UseTLS: true}
	assert.True(t, SameSMTPServer(SMTPSettings{Host: " SMTP.example.com ", Port: 587, UseTLS: true}, stored))
	assert.False(t, SameSMTPServer(SMTPSettings{Host: "other.example", Port: 587, UseTLS: true}, stored))
	assert.True(t, SameSMTPServer(SMTPSettings{Host: "smtp.example.com", Port: 465, UseTLS: true}, stored), "another port of the same server")
	assert.False(t, SameSMTPServer(SMTPSettings{Host: "smtp.example.com", Port: 587}, stored), "turning TLS off asks for the password again")
	assert.True(t, SameSMTPServer(stored, SMTPSettings{Host: "smtp.example.com", Port: 587}), "turning TLS on is safe")
	assert.False(t, SameSMTPServer(SMTPSettings{Host: "smtp.example.com", UseTLS: true}, SMTPSettings{Host: "smtp\u0130.example.com", UseTLS: true}))
	assert.False(t, SameSMTPServer(SMTPSettings{Host: "ap\u0130.example.com", UseTLS: true}, SMTPSettings{Host: "api.example.com", UseTLS: true}))
}
