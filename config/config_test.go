package config

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsDevelopment(t *testing.T) {
	// Test development environment
	cfg := &Config{
		Environment: "development",
	}
	assert.True(t, cfg.IsDevelopment())

	// Test production environment
	cfg = &Config{
		Environment: "production",
	}
	assert.False(t, cfg.IsDevelopment())

	// Test staging environment
	cfg = &Config{
		Environment: "staging",
	}
	assert.False(t, cfg.IsDevelopment())
}

func TestLoadWithOptions(t *testing.T) {
	// Set environment variables for the test
	_ = os.Setenv("SECRET_KEY", "test-secret-key-1234567890123456") // 32 bytes
	_ = os.Setenv("ROOT_EMAIL", "test@example.com")
	_ = os.Setenv("SERVER_PORT", "9000")
	_ = os.Setenv("SERVER_HOST", "127.0.0.1")
	_ = os.Setenv("DB_HOST", "testhost")
	_ = os.Setenv("DB_PORT", "5432")
	_ = os.Setenv("DB_USER", "testuser")
	_ = os.Setenv("DB_PASSWORD", "testpass")
	_ = os.Setenv("DB_PREFIX", "test")
	_ = os.Setenv("DB_NAME", "test_system")
	_ = os.Setenv("ENVIRONMENT", "development")

	// Clean up after the test
	defer func() {
		_ = os.Unsetenv("SECRET_KEY")
		_ = os.Unsetenv("ROOT_EMAIL")
		_ = os.Unsetenv("SERVER_PORT")
		_ = os.Unsetenv("SERVER_HOST")
		_ = os.Unsetenv("DB_HOST")
		_ = os.Unsetenv("DB_PORT")
		_ = os.Unsetenv("DB_USER")
		_ = os.Unsetenv("DB_PASSWORD")
		_ = os.Unsetenv("DB_PREFIX")
		_ = os.Unsetenv("DB_NAME")
		_ = os.Unsetenv("ENVIRONMENT")
	}()

	// Load config with env vars
	cfg, err := LoadWithOptions(LoadOptions{
		// Don't specify EnvFile to force it to use environment variables
	})
	require.NoError(t, err)

	// Verify loaded config values
	assert.Equal(t, 9000, cfg.Server.Port)
	assert.Equal(t, "127.0.0.1", cfg.Server.Host)
	assert.Equal(t, "testhost", cfg.Database.Host)
	assert.Equal(t, 5432, cfg.Database.Port)
	assert.Equal(t, "testuser", cfg.Database.User)
	assert.Equal(t, "testpass", cfg.Database.Password)
	assert.Equal(t, "test", cfg.Database.Prefix)
	assert.Equal(t, "test_system", cfg.Database.DBName)
	assert.Equal(t, "test@example.com", cfg.RootEmail)
	assert.Equal(t, "development", cfg.Environment)

	// Verify JWT secret and SecretKey
	assert.Equal(t, "test-secret-key-1234567890123456", cfg.Security.SecretKey)
	assert.NotNil(t, cfg.Security.JWTSecret)
	assert.GreaterOrEqual(t, len(cfg.Security.JWTSecret), 32)

	// Test development environment flag
	assert.True(t, cfg.IsDevelopment())
}

func TestLoad_DataFeedSSRFProtectionDefault(t *testing.T) {
	// SECRET_KEY is required for the config to load successfully.
	_ = os.Setenv("SECRET_KEY", "test-secret-key-1234567890123456")
	defer func() { _ = os.Unsetenv("SECRET_KEY") }()

	t.Run("defaults to off (SSRF protection enabled)", func(t *testing.T) {
		_ = os.Unsetenv("BROADCAST_DATA_FEED_ALLOW_PRIVATE_HOSTS")

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		// Secure by default: a missing/typo'd env key must NOT disable protection.
		assert.False(t, cfg.Broadcast.AllowPrivateDataFeedHosts,
			"broadcast data-feed SSRF protection must be ON by default")
	})

	t.Run("opt-in via env var", func(t *testing.T) {
		_ = os.Setenv("BROADCAST_DATA_FEED_ALLOW_PRIVATE_HOSTS", "true")
		defer func() { _ = os.Unsetenv("BROADCAST_DATA_FEED_ALLOW_PRIVATE_HOSTS") }()

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.True(t, cfg.Broadcast.AllowPrivateDataFeedHosts)
	})
}

func TestLoad_WebhookDeliverySSRFProtectionDefault(t *testing.T) {
	// SECRET_KEY is required for the config to load successfully.
	_ = os.Setenv("SECRET_KEY", "test-secret-key-1234567890123456")
	defer func() { _ = os.Unsetenv("SECRET_KEY") }()

	t.Run("defaults to off (SSRF protection enabled)", func(t *testing.T) {
		_ = os.Unsetenv("WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS")

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		// Secure by default: a missing/typo'd env key must NOT disable protection.
		assert.False(t, cfg.Webhook.AllowPrivateDeliveryHosts,
			"outgoing webhook delivery SSRF protection must be ON by default")
	})

	t.Run("opt-in via env var", func(t *testing.T) {
		_ = os.Setenv("WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS", "true")
		defer func() { _ = os.Unsetenv("WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS") }()

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.True(t, cfg.Webhook.AllowPrivateDeliveryHosts)
	})

	// The two opt-outs are separate controls. Relaxing data feeds must not
	// quietly relax webhook delivery, or an operator who enabled one would be
	// granting the other without ever naming it.
	t.Run("independent of the data-feed opt-out", func(t *testing.T) {
		_ = os.Setenv("BROADCAST_DATA_FEED_ALLOW_PRIVATE_HOSTS", "true")
		_ = os.Unsetenv("WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS")
		defer func() { _ = os.Unsetenv("BROADCAST_DATA_FEED_ALLOW_PRIVATE_HOSTS") }()

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.True(t, cfg.Broadcast.AllowPrivateDataFeedHosts)
		assert.False(t, cfg.Webhook.AllowPrivateDeliveryHosts,
			"enabling the data-feed opt-out must not enable the webhook one")
	})
}

func TestInvalidKeysHandling(t *testing.T) {
	t.Run("missing_secret_key", func(t *testing.T) {
		// Clear any existing environment variables
		_ = os.Unsetenv("SECRET_KEY")
		_ = os.Unsetenv("PASETO_PRIVATE_KEY")

		// Test missing SECRET_KEY
		_, err := LoadWithOptions(LoadOptions{})
		require.Error(t, err)
		assert.Equal(t, "SECRET_KEY (or PASETO_PRIVATE_KEY for backward compatibility) must be set", err.Error())
	})

	t.Run("valid_secret_key", func(t *testing.T) {
		// Clear any existing environment variables first
		_ = os.Unsetenv("SECRET_KEY")
		_ = os.Unsetenv("PASETO_PRIVATE_KEY")

		// Set SECRET_KEY with valid length
		_ = os.Setenv("SECRET_KEY", "test-secret-key-1234567890123456")
		defer func() { _ = os.Unsetenv("SECRET_KEY") }()

		// Should succeed
		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.NotNil(t, cfg.Security.JWTSecret)
		assert.Equal(t, "test-secret-key-1234567890123456", cfg.Security.SecretKey)
	})

	t.Run("backward_compatibility_paseto_private_key", func(t *testing.T) {
		// Clear any existing environment variables first
		_ = os.Unsetenv("SECRET_KEY")
		_ = os.Unsetenv("PASETO_PRIVATE_KEY")

		// Set only PASETO_PRIVATE_KEY (backward compatibility)
		_ = os.Setenv("PASETO_PRIVATE_KEY", "8OSonZEkrCTlDd612EBoORCKVMZ4OjbWlrq03n0FIEgEJK+qb95F4pwewi+Dd++qOjQ9zkviUjFdIaBUz3nzgA==")
		defer func() { _ = os.Unsetenv("PASETO_PRIVATE_KEY") }()

		// Should succeed with base64-decoded secret
		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.NotNil(t, cfg.Security.JWTSecret)
		assert.GreaterOrEqual(t, len(cfg.Security.JWTSecret), 32)
	})
}

func TestLoad(t *testing.T) {
	// Test the Load function by temporarily setting the required environment variables
	// Set environment variables for the test
	_ = os.Setenv("SECRET_KEY", "test-secret-key-1234567890123456")
	_ = os.Setenv("ROOT_EMAIL", "test@example.com")

	// Clean up after the test
	defer func() {
		_ = os.Unsetenv("SECRET_KEY")
		_ = os.Unsetenv("ROOT_EMAIL")
	}()

	// Call Load() directly
	cfg, err := Load()

	// We may get an error if the .env file doesn't exist, but the environment variables
	// should still be processed
	if err != nil {
		// This is an acceptable error if it relates to file loading
		if err.Error() == "SECRET_KEY (or PASETO_PRIVATE_KEY for backward compatibility) must be set" {
			t.Fatal("Environment variables not properly loaded")
		}
	} else {
		assert.NotNil(t, cfg)
		assert.Equal(t, "test@example.com", cfg.RootEmail)
		assert.NotNil(t, cfg.Security.JWTSecret)
	}
}

func TestDatabaseConnectionConfig_Defaults(t *testing.T) {
	// Set minimal required env vars
	_ = os.Setenv("SECRET_KEY", "test-secret-key-long-enough-to-sign")
	_ = os.Setenv("DB_PASSWORD", "testpass")
	defer func() { _ = os.Unsetenv("SECRET_KEY") }()
	defer func() { _ = os.Unsetenv("DB_PASSWORD") }()

	cfg, err := LoadWithOptions(LoadOptions{})
	require.NoError(t, err)

	// Test default values
	assert.Equal(t, 100, cfg.Database.MaxConnections)
	assert.Equal(t, 3, cfg.Database.MaxConnectionsPerDB)
	assert.Equal(t, 10*time.Minute, cfg.Database.ConnectionMaxLifetime)
	assert.Equal(t, 5*time.Minute, cfg.Database.ConnectionMaxIdleTime)
}

func TestLoad_DatabaseExpectExisting(t *testing.T) {
	_ = os.Setenv("SECRET_KEY", "test-secret-key-long-enough-to-sign")
	defer func() { _ = os.Unsetenv("SECRET_KEY") }()

	t.Run("off when unset: a new installation creates its databases", func(t *testing.T) {
		_ = os.Unsetenv("DB_EXPECT_EXISTING")

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.False(t, cfg.Database.ExpectExisting)
	})

	t.Run("on when set to true", func(t *testing.T) {
		_ = os.Setenv("DB_EXPECT_EXISTING", "true")
		defer func() { _ = os.Unsetenv("DB_EXPECT_EXISTING") }()

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.True(t, cfg.Database.ExpectExisting)
	})
}

func TestDatabaseConnectionConfig_CustomValues(t *testing.T) {
	// Set custom connection configuration
	_ = os.Setenv("SECRET_KEY", "test-secret-key-long-enough-to-sign")
	_ = os.Setenv("DB_PASSWORD", "testpass")
	_ = os.Setenv("DB_MAX_CONNECTIONS", "200")
	_ = os.Setenv("DB_MAX_CONNECTIONS_PER_DB", "5")
	_ = os.Setenv("DB_CONNECTION_MAX_LIFETIME", "20m")
	_ = os.Setenv("DB_CONNECTION_MAX_IDLE_TIME", "10m")

	defer func() { _ = os.Unsetenv("SECRET_KEY") }()
	defer func() { _ = os.Unsetenv("DB_PASSWORD") }()
	defer func() { _ = os.Unsetenv("DB_MAX_CONNECTIONS") }()
	defer func() { _ = os.Unsetenv("DB_MAX_CONNECTIONS_PER_DB") }()
	defer func() { _ = os.Unsetenv("DB_CONNECTION_MAX_LIFETIME") }()
	defer func() { _ = os.Unsetenv("DB_CONNECTION_MAX_IDLE_TIME") }()

	cfg, err := LoadWithOptions(LoadOptions{})
	require.NoError(t, err)

	// Test custom values
	assert.Equal(t, 200, cfg.Database.MaxConnections)
	assert.Equal(t, 5, cfg.Database.MaxConnectionsPerDB)
	assert.Equal(t, 20*time.Minute, cfg.Database.ConnectionMaxLifetime)
	assert.Equal(t, 10*time.Minute, cfg.Database.ConnectionMaxIdleTime)
}

func TestDatabaseConnectionConfig_ValidationMinimum(t *testing.T) {
	// Test that MaxConnections below minimum fails
	_ = os.Setenv("SECRET_KEY", "test-secret-key-long-enough-to-sign")
	_ = os.Setenv("DB_PASSWORD", "testpass")
	_ = os.Setenv("DB_MAX_CONNECTIONS", "10") // Below minimum of 20

	defer os.Unsetenv("SECRET_KEY")
	defer os.Unsetenv("DB_PASSWORD")
	defer os.Unsetenv("DB_MAX_CONNECTIONS")

	_, err := LoadWithOptions(LoadOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DB_MAX_CONNECTIONS must be at least 20")
}

func TestDatabaseConnectionConfig_ValidationMaximum(t *testing.T) {
	// Test that MaxConnections above maximum fails
	_ = os.Setenv("SECRET_KEY", "test-secret-key-long-enough-to-sign")
	_ = os.Setenv("DB_PASSWORD", "testpass")
	_ = os.Setenv("DB_MAX_CONNECTIONS", "15000") // Above maximum of 10000

	defer os.Unsetenv("SECRET_KEY")
	defer os.Unsetenv("DB_PASSWORD")
	defer os.Unsetenv("DB_MAX_CONNECTIONS")

	_, err := LoadWithOptions(LoadOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DB_MAX_CONNECTIONS cannot exceed 10000")
}

func TestDatabaseConnectionConfig_ValidationPerDBMinimum(t *testing.T) {
	// Test that MaxConnectionsPerDB below minimum fails
	_ = os.Setenv("SECRET_KEY", "test-secret-key-long-enough-to-sign")
	_ = os.Setenv("DB_PASSWORD", "testpass")
	_ = os.Setenv("DB_MAX_CONNECTIONS_PER_DB", "0") // Below minimum of 1

	defer os.Unsetenv("SECRET_KEY")
	defer os.Unsetenv("DB_PASSWORD")
	defer func() { _ = os.Unsetenv("DB_MAX_CONNECTIONS_PER_DB") }()

	_, err := LoadWithOptions(LoadOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DB_MAX_CONNECTIONS_PER_DB must be at least 1")
}

func TestDatabaseConnectionConfig_ValidationPerDBMaximum(t *testing.T) {
	// Test that MaxConnectionsPerDB above maximum fails
	_ = os.Setenv("SECRET_KEY", "test-secret-key-long-enough-to-sign")
	_ = os.Setenv("DB_PASSWORD", "testpass")
	_ = os.Setenv("DB_MAX_CONNECTIONS_PER_DB", "60") // Above maximum of 50

	defer os.Unsetenv("SECRET_KEY")
	defer os.Unsetenv("DB_PASSWORD")
	defer func() { _ = os.Unsetenv("DB_MAX_CONNECTIONS_PER_DB") }()

	_, err := LoadWithOptions(LoadOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DB_MAX_CONNECTIONS_PER_DB cannot exceed 50")
}

func TestEmailQueueConfig(t *testing.T) {
	setRequired := func(t *testing.T) {
		t.Setenv("SECRET_KEY", "test-secret-key-long-enough-to-sign")
		t.Setenv("DB_PASSWORD", "testpass")
		// Empty counts as unset, so values exported in the runner's shell do not leak in.
		t.Setenv("EMAIL_QUEUE_CONCURRENCY", "")
		t.Setenv("EMAIL_QUEUE_SMTP_CONCURRENCY", "")
	}

	t.Run("defaults", func(t *testing.T) {
		setRequired(t)

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)

		assert.Equal(t, 25, cfg.EmailQueue.Concurrency)
		assert.Equal(t, 0, cfg.EmailQueue.FormerSMTPConcurrency)
	})

	t.Run("a former SMTP value out of range does not stop the start", func(t *testing.T) {
		setRequired(t)
		t.Setenv("EMAIL_QUEUE_SMTP_CONCURRENCY", "many")

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.Equal(t, 0, cfg.EmailQueue.FormerSMTPConcurrency)
	})

	t.Run("environment overrides", func(t *testing.T) {
		setRequired(t)
		t.Setenv("EMAIL_QUEUE_CONCURRENCY", "12")
		t.Setenv("EMAIL_QUEUE_SMTP_CONCURRENCY", "4")

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)

		assert.Equal(t, 12, cfg.EmailQueue.Concurrency)
		assert.Equal(t, 4, cfg.EmailQueue.FormerSMTPConcurrency)
	})

	for _, setting := range []struct {
		name  string
		field func(*Config) int
	}{
		{"EMAIL_QUEUE_CONCURRENCY", func(c *Config) int { return c.EmailQueue.Concurrency }},
	} {
		name, field := setting.name, setting.field
		for _, tc := range []struct {
			value   string
			want    int
			wantErr string
		}{
			{value: "0", wantErr: name + " must be at least 1 (got 0)"},
			{value: "1", want: 1},
			{value: "50", want: 50},
			{value: "51", wantErr: name + " cannot exceed 50 (got 51)"},
		} {
			t.Run(name+"="+tc.value, func(t *testing.T) {
				setRequired(t)
				t.Setenv(name, tc.value)

				cfg, err := LoadWithOptions(LoadOptions{})
				if tc.wantErr != "" {
					require.Error(t, err)
					assert.Contains(t, err.Error(), tc.wantErr)
					return
				}
				require.NoError(t, err)
				assert.Equal(t, tc.want, field(cfg))
			})
		}
	}
}

func TestLoadWithOptions_PlanLimits(t *testing.T) {
	// SECRET_KEY is required for the config to load successfully.
	_ = os.Setenv("SECRET_KEY", "test-secret-key-1234567890123456")
	defer func() { _ = os.Unsetenv("SECRET_KEY") }()

	t.Run("all limits set", func(t *testing.T) {
		// Distinct values so a field wired to the wrong variable is caught.
		_ = os.Setenv("PLAN_MAX_ACTIVE_CONTACTS", "10000")
		_ = os.Setenv("PLAN_MAX_STORED_CONTACTS", "20000")
		_ = os.Setenv("PLAN_MAX_MONTHLY_EVENTS", "200000")
		_ = os.Setenv("PLAN_MAX_MONTHLY_PAGEVIEWS", "500000")
		_ = os.Setenv("PLAN_DATA_RETENTION_MONTHS", "12")

		defer func() {
			_ = os.Unsetenv("PLAN_MAX_ACTIVE_CONTACTS")
			_ = os.Unsetenv("PLAN_MAX_STORED_CONTACTS")
			_ = os.Unsetenv("PLAN_MAX_MONTHLY_EVENTS")
			_ = os.Unsetenv("PLAN_MAX_MONTHLY_PAGEVIEWS")
			_ = os.Unsetenv("PLAN_DATA_RETENTION_MONTHS")
		}()

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.Equal(t, 10000, cfg.Plan.MaxActiveContacts)
		assert.Equal(t, 20000, cfg.Plan.MaxStoredContacts)
		assert.Equal(t, 200000, cfg.Plan.MaxMonthlyEvents)
		assert.Equal(t, 500000, cfg.Plan.MaxMonthlyPageviews)
		assert.Equal(t, 12, cfg.Plan.DataRetentionMonths)
	})

	t.Run("unset means unlimited", func(t *testing.T) {
		_ = os.Unsetenv("PLAN_MAX_ACTIVE_CONTACTS")
		_ = os.Unsetenv("PLAN_MAX_STORED_CONTACTS")
		_ = os.Unsetenv("PLAN_MAX_MONTHLY_EVENTS")
		_ = os.Unsetenv("PLAN_MAX_MONTHLY_PAGEVIEWS")
		_ = os.Unsetenv("PLAN_DATA_RETENTION_MONTHS")

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		// Self-hosted installations set none of these: 0 = unlimited.
		assert.Equal(t, 0, cfg.Plan.MaxActiveContacts)
		assert.Equal(t, 0, cfg.Plan.MaxStoredContacts)
		assert.Equal(t, 0, cfg.Plan.MaxMonthlyEvents)
		assert.Equal(t, 0, cfg.Plan.MaxMonthlyPageviews)
		assert.Equal(t, 0, cfg.Plan.DataRetentionMonths)
	})

	t.Run("negative limit fails and names the variable", func(t *testing.T) {
		_ = os.Setenv("PLAN_MAX_MONTHLY_PAGEVIEWS", "-1")
		defer func() { _ = os.Unsetenv("PLAN_MAX_MONTHLY_PAGEVIEWS") }()

		_, err := LoadWithOptions(LoadOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "PLAN_MAX_MONTHLY_PAGEVIEWS cannot be negative")
	})
}

func TestAPIEndpointTrailingSlashStripped(t *testing.T) {
	_ = os.Setenv("SECRET_KEY", "test-secret-key-1234567890123456")
	_ = os.Setenv("API_ENDPOINT", "http://localhost:8081/")
	defer func() { _ = os.Unsetenv("SECRET_KEY") }()
	defer func() { _ = os.Unsetenv("API_ENDPOINT") }()

	cfg, err := LoadWithOptions(LoadOptions{})
	require.NoError(t, err)
	assert.Equal(t, "http://localhost:8081", cfg.APIEndpoint)
}

// NOTIFUSE_LICENSE_KEY is the one licence wiring line whose deletion left every test green:
// nothing at the config layer read it back. It is carried raw and unverified — the licence
// service is what verifies it — so the only fact to pin here is that the variable reaches
// the field at all.
func TestLoadWithOptions_LicenseKey(t *testing.T) {
	_ = os.Setenv("SECRET_KEY", "test-secret-key-1234567890123456")
	_ = os.Setenv("ROOT_EMAIL", "test@example.com")
	_ = os.Setenv("NOTIFUSE_LICENSE_KEY", "NFUSE1.payload.signature")
	defer func() {
		_ = os.Unsetenv("SECRET_KEY")
		_ = os.Unsetenv("ROOT_EMAIL")
		_ = os.Unsetenv("NOTIFUSE_LICENSE_KEY")
	}()

	cfg, err := LoadWithOptions(LoadOptions{})
	require.NoError(t, err)
	assert.Equal(t, "NFUSE1.payload.signature", cfg.LicenseKey)

	_ = os.Unsetenv("NOTIFUSE_LICENSE_KEY")
	cfg, err = LoadWithOptions(LoadOptions{})
	require.NoError(t, err)
	assert.Equal(t, "", cfg.LicenseKey, "unset means no key, not a stale one")
}

// MCP is on unless the operator turns it off, and its origin list accepts what
// an operator types: spaces, trailing slashes and stray commas.
func TestLoad_MCPSettings(t *testing.T) {
	_ = os.Setenv("SECRET_KEY", "test-secret-key-1234567890123456")
	defer func() { _ = os.Unsetenv("SECRET_KEY") }()

	t.Run("on with no extra origin by default", func(t *testing.T) {
		_ = os.Unsetenv("MCP_ENABLED")
		_ = os.Unsetenv("MCP_ALLOWED_ORIGINS")

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.True(t, cfg.MCP.Enabled)
		assert.Empty(t, cfg.MCP.AllowedOrigins)
	})

	t.Run("switched off by the environment", func(t *testing.T) {
		_ = os.Setenv("MCP_ENABLED", "false")
		defer func() { _ = os.Unsetenv("MCP_ENABLED") }()

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.False(t, cfg.MCP.Enabled)
	})

	t.Run("switched on and given origins by the environment", func(t *testing.T) {
		_ = os.Setenv("MCP_ENABLED", "true")
		_ = os.Setenv("MCP_ALLOWED_ORIGINS", " http://localhost:6274/ ,, HTTPS://Inspector.Example.com,  ")
		defer func() {
			_ = os.Unsetenv("MCP_ENABLED")
			_ = os.Unsetenv("MCP_ALLOWED_ORIGINS")
		}()

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.True(t, cfg.MCP.Enabled)
		assert.Equal(t, []string{"http://localhost:6274", "https://inspector.example.com"}, cfg.MCP.AllowedOrigins)
	})

	// A browser leaves the scheme's default port out of its Origin header, so
	// an entry that names it must still match.
	t.Run("the scheme's default port is dropped", func(t *testing.T) {
		_ = os.Setenv("MCP_ALLOWED_ORIGINS", "https://app.example.com:443,http://app.example.com:80,https://[::1]:443,https://app.example.com:8443,http://app.example.com:443")
		defer func() { _ = os.Unsetenv("MCP_ALLOWED_ORIGINS") }()

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.Equal(t, []string{
			"https://app.example.com", "http://app.example.com", "https://[::1]",
			"https://app.example.com:8443", "http://app.example.com:443",
		}, cfg.MCP.AllowedOrigins)
	})

	t.Run("a list of separators only gives no origin", func(t *testing.T) {
		_ = os.Setenv("MCP_ALLOWED_ORIGINS", " , ,")
		defer func() { _ = os.Unsetenv("MCP_ALLOWED_ORIGINS") }()

		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.Empty(t, cfg.MCP.AllowedOrigins)
	})

	for _, invalid := range []string{"*", "https://app.example.com/path", "app.example.com", "ftp://app.example.com"} {
		t.Run("an entry that is not an origin stops the start: "+invalid, func(t *testing.T) {
			_ = os.Setenv("MCP_ALLOWED_ORIGINS", "http://localhost:6274,"+invalid)
			defer func() { _ = os.Unsetenv("MCP_ALLOWED_ORIGINS") }()

			_, err := LoadWithOptions(LoadOptions{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "MCP_ALLOWED_ORIGINS")
		})
	}
}

func TestLoad_FileStorageSSRFProtectionDefault(t *testing.T) {
	_ = os.Setenv("SECRET_KEY", "test-secret-key-1234567890123456")
	defer func() { _ = os.Unsetenv("SECRET_KEY") }()

	t.Run("defaults to off (SSRF protection enabled)", func(t *testing.T) {
		_ = os.Unsetenv("FILE_STORAGE_ALLOW_PRIVATE_HOSTS")
		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.False(t, cfg.FileStorage.AllowPrivateHosts, "file storage SSRF protection must be ON by default")
	})

	t.Run("opt-in via env var", func(t *testing.T) {
		_ = os.Setenv("FILE_STORAGE_ALLOW_PRIVATE_HOSTS", "true")
		defer func() { _ = os.Unsetenv("FILE_STORAGE_ALLOW_PRIVATE_HOSTS") }()
		cfg, err := LoadWithOptions(LoadOptions{})
		require.NoError(t, err)
		assert.True(t, cfg.FileStorage.AllowPrivateHosts)
	})
}
