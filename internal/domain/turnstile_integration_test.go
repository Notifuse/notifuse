package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const turnstileTestPassphrase = "test-passphrase-32-chars-long!!"

func TestTurnstileSettings_Validate(t *testing.T) {
	t.Run("an empty site key is refused", func(t *testing.T) {
		settings := &TurnstileSettings{SecretKey: "secret"}
		err := settings.Validate(turnstileTestPassphrase)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "site key is required")
	})

	t.Run("a site key made of spaces is refused", func(t *testing.T) {
		settings := &TurnstileSettings{SiteKey: "   ", SecretKey: "secret"}
		require.Error(t, settings.Validate(turnstileTestPassphrase))
	})

	t.Run("a missing secret key is refused", func(t *testing.T) {
		settings := &TurnstileSettings{SiteKey: "0x4AAA"}
		err := settings.Validate(turnstileTestPassphrase)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "secret key is required")
	})

	t.Run("a secret key made of spaces is refused", func(t *testing.T) {
		settings := &TurnstileSettings{SiteKey: "0x4AAA", SecretKey: " \t "}
		require.Error(t, settings.Validate(turnstileTestPassphrase))
	})

	t.Run("the secret key is encrypted, then cleared, and both keys are trimmed", func(t *testing.T) {
		settings := &TurnstileSettings{SiteKey: " 0x4AAA ", SecretKey: " 0x4AAA-secret "}
		require.NoError(t, settings.Validate(turnstileTestPassphrase))
		assert.Equal(t, "0x4AAA", settings.SiteKey)
		assert.Empty(t, settings.SecretKey)
		require.NotEmpty(t, settings.EncryptedSecretKey)

		require.NoError(t, settings.DecryptSecretKeys(turnstileTestPassphrase))
		assert.Equal(t, "0x4AAA-secret", settings.SecretKey)
	})

	t.Run("an already encrypted secret key is accepted", func(t *testing.T) {
		first := &TurnstileSettings{SiteKey: "0x4AAA", SecretKey: "secret"}
		require.NoError(t, first.Validate(turnstileTestPassphrase))

		second := &TurnstileSettings{SiteKey: "0x4AAA", EncryptedSecretKey: first.EncryptedSecretKey}
		require.NoError(t, second.Validate(turnstileTestPassphrase))
		assert.Equal(t, first.EncryptedSecretKey, second.EncryptedSecretKey)
	})
}

func TestTurnstileSettings_ValidateForUpdate(t *testing.T) {
	t.Run("a missing secret key is accepted: the stored one is kept", func(t *testing.T) {
		settings := &TurnstileSettings{SiteKey: "0x4AAA"}
		require.NoError(t, settings.ValidateForUpdate(turnstileTestPassphrase))
		assert.Empty(t, settings.EncryptedSecretKey)
	})

	t.Run("a secret key sent is encrypted", func(t *testing.T) {
		settings := &TurnstileSettings{SiteKey: "0x4AAA", SecretKey: "new-secret"}
		require.NoError(t, settings.ValidateForUpdate(turnstileTestPassphrase))
		assert.Empty(t, settings.SecretKey)
		assert.NotEmpty(t, settings.EncryptedSecretKey)
	})

	t.Run("an empty site key is refused", func(t *testing.T) {
		settings := &TurnstileSettings{SecretKey: "secret"}
		require.Error(t, settings.ValidateForUpdate(turnstileTestPassphrase))
	})
}

func TestTurnstileSettings_EncryptDecryptRoundTrip(t *testing.T) {
	settings := &TurnstileSettings{SiteKey: "0x4AAA", SecretKey: "round-trip"}
	require.NoError(t, settings.EncryptSecretKeys(turnstileTestPassphrase))
	assert.Empty(t, settings.SecretKey)

	require.NoError(t, settings.DecryptSecretKeys(turnstileTestPassphrase))
	assert.Equal(t, "round-trip", settings.SecretKey)

	empty := &TurnstileSettings{SiteKey: "0x4AAA"}
	require.NoError(t, empty.DecryptSecretKeys(turnstileTestPassphrase))
	assert.Empty(t, empty.SecretKey)

	wrong := &TurnstileSettings{EncryptedSecretKey: "not-hex"}
	require.Error(t, wrong.DecryptSecretKeys(turnstileTestPassphrase))
}
