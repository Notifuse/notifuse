package domain

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsValidLanguage(t *testing.T) {
	tests := []struct {
		name     string
		code     string
		expected bool
	}{
		{"valid English", "en", true},
		{"valid French", "fr", true},
		{"valid Portuguese Brazil", "pt-BR", true},
		{"valid Chinese Traditional", "zh-TW", true},
		{"valid Arabic", "ar", true},
		{"valid Japanese", "ja", true},
		{"valid Czech", "cs", true},
		{"valid Slovak", "sk", true},
		{"invalid empty", "", false},
		{"invalid unknown", "xx", false},
		{"invalid case sensitive", "EN", false},
		{"invalid with space", "en ", false},
		{"invalid full name", "English", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := IsValidLanguage(tc.code)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func TestDefaultLanguageCode(t *testing.T) {
	assert.Equal(t, "en", DefaultLanguageCode)
	assert.True(t, IsValidLanguage(DefaultLanguageCode), "DefaultLanguageCode must be a valid language")
}

func TestSupportedLanguages(t *testing.T) {
	// Verify we have a reasonable number of languages
	assert.True(t, len(SupportedLanguages) >= 30, "should have at least 30 supported languages")

	// Verify key languages are present
	expectedLanguages := []string{"en", "fr", "de", "es", "pt", "pt-BR", "zh", "zh-TW", "ja", "ko", "ar"}
	for _, code := range expectedLanguages {
		_, ok := SupportedLanguages[code]
		assert.True(t, ok, "expected language %s to be in SupportedLanguages", code)
	}
}

func TestIsSupportedUILanguage(t *testing.T) {
	for _, code := range []string{"en", "fr", "es", "de", "ca", "pt-BR", "ja", "it"} {
		assert.True(t, IsSupportedUILanguage(code), "expected %s to be a supported UI language", code)
	}

	for _, code := range []string{"", "xx", "EN", "en ", "ru", "zh", "English"} {
		assert.False(t, IsSupportedUILanguage(code), "expected %s to NOT be a supported UI language", code)
	}

	// DefaultLanguageCode must itself be a supported UI language.
	assert.True(t, IsSupportedUILanguage(DefaultLanguageCode))
	// Every supported UI language must also be a generally valid language.
	for code := range SupportedUILanguages {
		assert.True(t, IsValidLanguage(code), "UI language %s must be in SupportedLanguages", code)
	}
}

// sourceBlock returns the part of a source file between the line that opens a
// declaration and the first line that closes it, so that a check reads one list
// and not another list of the same shape further down the file.
func sourceBlock(t *testing.T, source []byte, opening, closing string) string {
	t.Helper()
	block := regexp.MustCompile(`(?s)` + regexp.QuoteMeta(opening) + `(.*?)\n` + regexp.QuoteMeta(closing)).FindSubmatch(source)
	require.NotNil(t, block, "no block opened by %q and closed by %q", opening, closing)
	return string(block[1])
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// The console offers workspace content languages from its own copy of
// SupportedLanguages (console/src/lib/languages.ts). A language the server accepts
// and the console does not offer cannot be picked; one the console offers and the
// server refuses fails on save. The console cannot import this package and its CI
// runs only when console files change, so the two lists are compared here.
func TestTheConsoleOffersTheSameContentLanguagesAsTheServer(t *testing.T) {
	source, err := os.ReadFile(filepath.Join(repoRoot(t), "console", "src", "lib", "languages.ts"))
	require.NoError(t, err)

	block := sourceBlock(t, source, "export const SUPPORTED_LANGUAGES: Record<string, string> = {", "}")
	var consoleCodes []string
	for _, m := range regexp.MustCompile(`(?m)^\s*'?([A-Za-z-]+)'?\s*:`).FindAllStringSubmatch(block, -1) {
		consoleCodes = append(consoleCodes, m[1])
	}
	sort.Strings(consoleCodes)

	assert.Equal(t, sortedKeys(SupportedLanguages), consoleCodes,
		"console SUPPORTED_LANGUAGES and domain.SupportedLanguages list different content languages")
}

// A recipient reads the notification center in their language and the workspace
// writes its templates in its content languages. A language the notification center
// speaks must therefore be one a workspace can also write in, or its recipients get
// the unsubscribe page in their language and every email in another.
func TestEveryNotificationCenterLanguageIsAContentLanguage(t *testing.T) {
	source, err := os.ReadFile(filepath.Join(repoRoot(t), "notification_center", "src", "translations.ts"))
	require.NoError(t, err)

	block := sourceBlock(t, source, "export const SUPPORTED_LANGUAGES = [", "] as const")
	codes := regexp.MustCompile(`'([A-Za-z-]+)'`).FindAllStringSubmatch(block, -1)
	require.NotEmpty(t, codes, "no language found in the notification center's SUPPORTED_LANGUAGES")

	for _, m := range codes {
		assert.True(t, IsValidLanguage(m[1]),
			"the notification center speaks %q, which is not a workspace content language", m[1])
	}
}
