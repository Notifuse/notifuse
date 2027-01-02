package http

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"

	"github.com/golang/mock/gomock"

	"github.com/stretchr/testify/assert"

	"github.com/stretchr/testify/require"
)

// Test setup helper
func setupTest(t *testing.T) (*WorkspaceHandler, *mocks.MockWorkspaceServiceInterface, *http.ServeMux, []byte, *mocks.MockAuthService) {
	return setupWorkspaceTest(t, false)
}

// setupDemoTest builds the handler the way app.go builds it on a demo instance:
// the flag goes through the constructor, so the routes are wired from it.
func setupDemoTest(t *testing.T) (*WorkspaceHandler, *mocks.MockWorkspaceServiceInterface, *http.ServeMux, []byte, *mocks.MockAuthService) {
	return setupWorkspaceTest(t, true)
}

func setupWorkspaceTest(t *testing.T, isDemo bool) (*WorkspaceHandler, *mocks.MockWorkspaceServiceInterface, *http.ServeMux, []byte, *mocks.MockAuthService) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	workspaceSvc := mocks.NewMockWorkspaceServiceInterface(ctrl)
	authSvc := mocks.NewMockAuthService(ctrl)
	// Create key pair for testing
	jwtSecret := []byte("test-jwt-secret-key-for-testing-32bytes")
	passphrase := "test-passphrase"

	// Create and configure mock logger
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	// Set up expectations for logger methods that might be called during tests
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Warn(gomock.Any()).AnyTimes()

	handler := NewWorkspaceHandler(workspaceSvc, authSvc, func() ([]byte, error) { return jwtSecret, nil }, mockLogger, passphrase, isDemo)

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	return handler, workspaceSvc, mux, jwtSecret, authSvc
}

func TestWriteJSONError(t *testing.T) {
	testCases := []struct {
		name       string
		message    string
		statusCode int
	}{
		{
			name:       "bad_request",
			message:    "Bad request",
			statusCode: http.StatusBadRequest,
		},
		{
			name:       "unauthorized",
			message:    "Unauthorized access",
			statusCode: http.StatusUnauthorized,
		},
		{
			name:       "internal_server_error",
			message:    "Internal server error",
			statusCode: http.StatusInternalServerError,
		},
		{
			name:       "not_found",
			message:    "Resource not found",
			statusCode: http.StatusNotFound,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Create a response recorder
			w := httptest.NewRecorder()

			// Call the function
			WriteJSONError(w, tc.message, tc.statusCode)

			// Check status code
			assert.Equal(t, tc.statusCode, w.Code)

			// Check content type
			assert.Equal(t, "application/json", w.Header().Get("Content-Type"))

			// Parse the response body
			var response map[string]string
			err := json.NewDecoder(w.Body).Decode(&response)
			require.NoError(t, err)

			// Check error message
			assert.Equal(t, tc.message, response["error"])
		})
	}
}

func TestWriteJSONError_EmptyMessage(t *testing.T) {
	// Create a response recorder
	w := httptest.NewRecorder()

	// Call with empty message
	WriteJSONError(w, "", http.StatusBadRequest)

	// Check status code
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Parse the response body
	var response map[string]string
	err := json.NewDecoder(w.Body).Decode(&response)
	require.NoError(t, err)

	// Check empty error message
	assert.Equal(t, "", response["error"])
}

func TestWriteJSONError_EncoderFailure(t *testing.T) {
	// Create a test response writer that fails after headers are written
	w := &failingResponseWriter{
		ResponseWriter: httptest.NewRecorder(),
		failOnWrite:    true,
	}

	// This should not panic even if encoding fails
	WriteJSONError(w, "Test message", http.StatusBadRequest)

	// Verify the status code was set before failure
	assert.Equal(t, http.StatusBadRequest, w.status)
	assert.Equal(t, "application/json", w.headers.Get("Content-Type"))
}

// A mock response writer that can be made to fail during Write
type failingResponseWriter struct {
	ResponseWriter http.ResponseWriter
	failOnWrite    bool
	status         int
	headers        http.Header
}

func (f *failingResponseWriter) Header() http.Header {
	if f.headers == nil {
		f.headers = make(http.Header)
	}
	return f.headers
}

func (f *failingResponseWriter) Write(b []byte) (int, error) {
	if f.failOnWrite {
		return 0, assert.AnError
	}
	return f.ResponseWriter.Write(b)
}

func (f *failingResponseWriter) WriteHeader(statusCode int) {
	f.status = statusCode
	f.ResponseWriter.WriteHeader(statusCode)
}

func TestWritePermissionError(t *testing.T) {
	denial := domain.NewPermissionError(
		domain.PermissionResourceAutomations,
		domain.PermissionTypeWrite,
		"Insufficient permissions: write access to automations required",
	)

	testCases := []struct {
		name            string
		err             error
		expectedHandled bool
		expectedStatus  int
		expectedMessage string
	}{
		{
			name:            "bare permission error",
			err:             denial,
			expectedHandled: true,
			expectedStatus:  http.StatusForbidden,
			expectedMessage: denial.Message,
		},
		{
			// Services wrap on the way up — the authenticate step that precedes every
			// permission check already does. A type assertion would miss this and the
			// caller would answer an opaque 500 to what is really a 403.
			name:            "wrapped permission error",
			err:             fmt.Errorf("failed to authenticate: %w", denial),
			expectedHandled: true,
			expectedStatus:  http.StatusForbidden,
			expectedMessage: denial.Message,
		},
		{
			name:            "twice-wrapped permission error",
			err:             fmt.Errorf("create failed: %w", fmt.Errorf("invalid template for channel email: %w", denial)),
			expectedHandled: true,
			expectedStatus:  http.StatusForbidden,
			expectedMessage: denial.Message,
		},
		{
			name:            "unrelated error is left to the caller",
			err:             errors.New("database connection lost"),
			expectedHandled: false,
		},
		{
			name:            "nil error is left to the caller",
			err:             nil,
			expectedHandled: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()

			handled := writePermissionError(w, tc.err)

			assert.Equal(t, tc.expectedHandled, handled)
			if !tc.expectedHandled {
				// Nothing written, so the caller's own mapping still applies.
				assert.Equal(t, http.StatusOK, w.Code)
				assert.Empty(t, w.Body.String())
				return
			}

			assert.Equal(t, tc.expectedStatus, w.Code)

			var response map[string]string
			require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
			// The permission message itself, not the wrapping prose around it.
			assert.Equal(t, tc.expectedMessage, response["error"])
			// The missing grant, named rather than left to prose parsing.
			assert.Equal(t, string(domain.PermissionResourceAutomations), response["resource"])
			assert.Equal(t, string(domain.PermissionTypeWrite), response["permission"])
		})
	}
}

func TestWriteServiceError(t *testing.T) {
	denial := domain.NewPermissionError(
		domain.PermissionResourceWorkspace,
		domain.PermissionTypeRead,
		"Insufficient permissions: read access to workspace required",
	)

	testCases := []struct {
		name            string
		err             error
		expectedHandled bool
		expectedStatus  int
		expectedMessage string
	}{
		{
			name:            "permission error",
			err:             denial,
			expectedHandled: true,
			expectedStatus:  http.StatusForbidden,
			expectedMessage: denial.Message,
		},
		{
			name:            "wrapped permission error",
			err:             fmt.Errorf("failed to get workspace: %w", denial),
			expectedHandled: true,
			expectedStatus:  http.StatusForbidden,
			expectedMessage: denial.Message,
		},
		{
			name:            "workspace not found",
			err:             &domain.ErrWorkspaceNotFound{WorkspaceID: "workspace-123"},
			expectedHandled: true,
			expectedStatus:  http.StatusNotFound,
			expectedMessage: "Workspace not found",
		},
		{
			name:            "unauthorized",
			err:             &domain.ErrUnauthorized{Message: "only owners may do that"},
			expectedHandled: true,
			expectedStatus:  http.StatusForbidden,
			expectedMessage: "only owners may do that",
		},
		{
			// The authenticate step that precedes every check wraps on the way up.
			name:            "wrapped unauthorized",
			err:             fmt.Errorf("failed to authenticate user: %w", &domain.ErrUnauthorized{Message: "only owners may do that"}),
			expectedHandled: true,
			expectedStatus:  http.StatusForbidden,
			expectedMessage: "only owners may do that",
		},
		{
			name:            "unauthorized without a message of its own",
			err:             &domain.ErrUnauthorized{},
			expectedHandled: true,
			expectedStatus:  http.StatusForbidden,
			expectedMessage: "You are not allowed to do that",
		},
		{
			name:            "user not in workspace",
			err:             fmt.Errorf("failed to authenticate user: %w", domain.ErrUserNotInWorkspace),
			expectedHandled: true,
			expectedStatus:  http.StatusForbidden,
			expectedMessage: "You do not have access to this workspace",
		},
		{
			// Revoking an API key deletes its user row and nothing else: the
			// token stays signed and valid for ten years, so a deleted user is
			// the only shape a revoked key ever takes. Untyped, it collapsed to
			// 500 at every handler — which tells an API client its server is
			// broken rather than that its credential is dead, and specifically
			// stops Zapier raising the reconnect prompt only a 401 triggers.
			name:            "revoked api key",
			err:             domain.ErrAPIKeyRevoked,
			expectedHandled: true,
			expectedStatus:  http.StatusUnauthorized,
			expectedMessage: "API key has been revoked",
		},
		{
			name:            "wrapped revoked api key",
			err:             fmt.Errorf("failed to authenticate user: %w", domain.ErrAPIKeyRevoked),
			expectedHandled: true,
			expectedStatus:  http.StatusUnauthorized,
			expectedMessage: "API key has been revoked",
		},
		{
			// Deleting a row that is already gone has reached the state the
			// caller asked for. The Zapier app deletes its subscription on every
			// Zap turn-off and the console lets a user delete it by hand first,
			// so a 500 here made turning a Zap off fail permanently.
			name:            "webhook subscription already deleted",
			err:             fmt.Errorf("webhook subscription sub-1: %w", domain.ErrWebhookSubscriptionNotFound),
			expectedHandled: true,
			expectedStatus:  http.StatusNotFound,
			expectedMessage: "Webhook subscription not found",
		},
		{
			// A Zap outliving the list it points at is the ordinary case, not an
			// exotic one: the dropdown value is stored in the Zap and never
			// re-resolved.
			name:            "list not found names the list",
			err:             fmt.Errorf("subscribing: %w", &domain.ErrListNotFound{Message: "list list123 not found"}),
			expectedHandled: true,
			expectedStatus:  http.StatusNotFound,
			expectedMessage: "list list123 not found",
		},
		{
			name:            "unrelated error is left to the caller",
			err:             errors.New("database connection lost"),
			expectedHandled: false,
		},
		{
			name:            "nil error is left to the caller",
			err:             nil,
			expectedHandled: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()

			handled := writeServiceError(w, tc.err, "You are not allowed to do that")

			assert.Equal(t, tc.expectedHandled, handled)
			if !tc.expectedHandled {
				// Nothing written, so the caller's own mapping still applies.
				assert.Equal(t, http.StatusOK, w.Code)
				assert.Empty(t, w.Body.String())
				return
			}

			assert.Equal(t, tc.expectedStatus, w.Code)

			var response map[string]string
			require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
			assert.Equal(t, tc.expectedMessage, response["error"])
		})
	}
}

// TestWritePermissionError_RevokedAPIKey pins WHERE the revoked-key mapping
// lives, not merely that it exists.
//
// Most handlers call writePermissionError and never writeServiceError —
// transactional notifications, custom events, broadcasts, automations, the
// contact timeline, message history, blog themes and web analytics all do. While
// the mapping sat one level up in writeServiceError, every one of them still
// answered a dead credential with a 500, which is the case that matters: those
// are the endpoints an API key actually calls. Asserting through this helper is
// what keeps the mapping at the level all of them share.
func TestWritePermissionError_RevokedAPIKey(t *testing.T) {
	// The shape AuthenticateUserFromContext really produces: revoking a key deletes
	// its user row, so the lookup failure it wraps is a plain "user not found".
	authFailure := fmt.Errorf("%w: %w", domain.ErrAPIKeyRevoked, errors.New("user not found"))

	testCases := []struct {
		name string
		err  error
	}{
		{name: "bare sentinel", err: domain.ErrAPIKeyRevoked},
		{name: "as the auth service builds it", err: authFailure},
		{
			name: "wrapped again on the way up",
			err:  fmt.Errorf("failed to authenticate user: %w", authFailure),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()

			require.True(t, writePermissionError(w, tc.err))

			// 401 and nothing else: a client cannot tell a 403 from a permission it
			// might be granted, and Zapier raises its reconnect prompt on 401 alone.
			assert.Equal(t, http.StatusUnauthorized, w.Code)

			body := w.Body.String()
			var response map[string]string
			require.NoError(t, json.Unmarshal([]byte(body), &response))
			assert.Equal(t, "API key has been revoked", response["error"])

			// The wrapped internal wording stays inside the process — it names how
			// revocation is implemented, and it is what a substring-matching handler
			// misread as a client mistake.
			assert.NotContains(t, body, "user not found")
		})
	}
}

// TestTransactionalSendRevokedKeyIsAnAuthFailure exercises the worst-affected of
// the handlers that reach for writePermissionError and nothing else.
//
// handleSend classifies whatever that helper declines by substring, and a revoked
// key arrives as "api key has been revoked: user not found" — so the "not found"
// arm caught it and answered 400 with that internal string in the response body.
// 400 is the one answer a Zap can act on least: it raises no reconnect prompt,
// triggers no retry, and reports the account's own request as malformed.
//
// The logger mock carries no expectations on purpose: the revoked key must be
// answered before the error-level logging further down, so any call to it fails
// this test.
func TestTransactionalSendRevokedKeyIsAnAuthFailure(t *testing.T) {
	mockService, _, handler := setupTransactionalHandlerTest(t)

	mockService.EXPECT().
		SendNotificationWithResult(gomock.Any(), "ws1", gomock.Any()).
		Return(domain.TransactionalSendResult{}, fmt.Errorf("%w: %w", domain.ErrAPIKeyRevoked, errors.New("user not found")))

	// Raw JSON rather than a typed literal: this is what an integration puts on
	// the wire, and the request has to survive Validate to reach the service at all.
	body := `{"workspace_id":"ws1","notification":{"id":"welcome","contact":{"email":"user@example.com"},"channels":["email"]}}`
	req := httptest.NewRequest(http.MethodPost, "/api/transactional.send", strings.NewReader(body))
	w := httptest.NewRecorder()

	handler.handleSend(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)

	responseBody := w.Body.String()
	var response map[string]string
	require.NoError(t, json.Unmarshal([]byte(responseBody), &response))
	assert.Equal(t, "API key has been revoked", response["error"])
	assert.NotContains(t, responseBody, "user not found", "an internal error string reached the caller")
}

// TestRedactWorkspace pins what every workspace-serialising endpoint sends: no
// credential, the file storage secret included, whoever the caller is. The response
// says the secret is set, with a hint, and keeps what the console shows.
//
// Asserted against marshalled bytes, not fields: what leaks is what goes on the wire.
func TestRedactWorkspace(t *testing.T) {
	const fileManagerSecret = "SENTINEL-live-bucket-secret"
	const smtpPassword = "SENTINEL-smtp-password"

	ws := &domain.Workspace{
		ID:   "ws1",
		Name: "Acme",
		Integrations: domain.Integrations{{
			ID:   "int-1",
			Type: domain.IntegrationTypeEmail,
			EmailProvider: domain.EmailProvider{
				Kind: domain.EmailProviderKindSMTP,
				SMTP: &domain.SMTPSettings{Host: "smtp.example.com", Password: smtpPassword},
			},
		}},
	}
	ws.Settings.FileManager = domain.FileManagerSettings{
		Bucket:             "assets",
		AccessKey:          "AKIAEXAMPLE",
		SecretKey:          fileManagerSecret,
		EncryptedSecretKey: "SENTINEL-ciphertext",
	}

	redactWorkspace(ws)
	encoded, err := json.Marshal(ws)
	require.NoError(t, err)
	body := string(encoded)

	assert.NotContains(t, body, fileManagerSecret)
	assert.NotContains(t, body, "SENTINEL-ciphertext")
	assert.NotContains(t, body, smtpPassword)
	assert.Contains(t, body, `"has_secret_key":true`)
	assert.Contains(t, body, `"secret_key_hint":"cret"`)
	// What the settings form and the file URLs need survives.
	assert.Contains(t, body, "assets")
	assert.Contains(t, body, "AKIAEXAMPLE")

	assert.NotPanics(t, func() { redactWorkspace(nil) })
}

// TestLicenseRefusalIsPaymentRequired pins WHERE the 402 mapping lives, the way
// TestWritePermissionError_RevokedAPIKey pins the 401.
//
// The branch sits in writePermissionError rather than one level up, and every case
// here is run through both helpers because of it. Most handlers reach for
// writePermissionError and nothing else — transactional notifications, custom
// events, broadcasts, automations, the contact timeline, message history, blog
// themes and web analytics all do — so a mapping placed only in writeServiceError
// would leave every one of them answering a licence refusal with a 500, and the
// whole point of the seam is that a gate reaches every handler file without
// one of them being edited.
//
// The wrapped variants are not decoration: a gate lives in a service, and services
// wrap on the way up. errors.As is what keeps the refusal from arriving as an
// opaque 500 after two layers of "failed to X: %w".
func TestLicenseRefusalIsPaymentRequired(t *testing.T) {
	notLicensed := domain.NewFeatureNotLicensedError(domain.FeatureSESTenant)
	quotaReached := &domain.ErrWorkspaceQuotaReached{Limit: 3, Current: 3}

	testCases := []struct {
		name         string
		err          error
		feature      string
		requiredTier string
		message      string
		// tierAbsent is for a refusal no single plan fixes: the key must be missing
		// rather than empty, or a console prints "requires a  licence".
		tierAbsent bool
	}{
		{
			name:         "a feature the deployment has not bought",
			err:          notLicensed,
			feature:      string(domain.FeatureSESTenant),
			requiredTier: notLicensed.RequiredTier,
			message:      notLicensed.Message,
		},
		{
			name:         "the same refusal wrapped by the service that raised it",
			err:          fmt.Errorf("failed to enable SES tenant isolation: %w", notLicensed),
			feature:      string(domain.FeatureSESTenant),
			requiredTier: notLicensed.RequiredTier,
			message:      notLicensed.Message,
		},
		{
			name:         "wrapped twice, as it arrives after an authorize step",
			err:          fmt.Errorf("failed to create api key: %w", fmt.Errorf("permissions: %w", domain.NewFeatureNotLicensedError(domain.FeatureRBAC))),
			feature:      string(domain.FeatureRBAC),
			requiredTier: domain.NewFeatureNotLicensedError(domain.FeatureRBAC).RequiredTier,
			message:      domain.NewFeatureNotLicensedError(domain.FeatureRBAC).Message,
		},
		{
			name:       "the workspace ceiling",
			err:        quotaReached,
			feature:    "workspaces",
			message:    quotaReached.Error(),
			tierAbsent: true,
		},
		{
			name:       "the workspace ceiling, wrapped",
			err:        fmt.Errorf("failed to create workspace: %w", quotaReached),
			feature:    "workspaces",
			message:    quotaReached.Error(),
			tierAbsent: true,
		},
	}

	helpers := []struct {
		name  string
		write func(http.ResponseWriter, error) bool
	}{
		{name: "writePermissionError", write: writePermissionError},
		{
			name: "writeServiceError",
			write: func(w http.ResponseWriter, err error) bool {
				return writeServiceError(w, err, "You are not allowed to do that")
			},
		},
	}

	for _, helper := range helpers {
		for _, tc := range testCases {
			t.Run(helper.name+": "+tc.name, func(t *testing.T) {
				w := httptest.NewRecorder()

				require.True(t, helper.write(w, tc.err))

				// 402 and not 403: the caller's permissions are fine, the
				// deployment has not bought the capability, and the console
				// renders its purchase component off the status code alone
				// rather than by pattern-matching prose.
				assert.Equal(t, http.StatusPaymentRequired, w.Code)

				var body map[string]string
				require.NoError(t, json.NewDecoder(w.Body).Decode(&body))

				assert.Equal(t, "license_required", body["error"])
				assert.Equal(t, tc.feature, body["feature"])
				assert.Equal(t, tc.message, body["message"])
				assert.Equal(t, "https://notifuse.com/licence-features", body["docs"])

				if tc.tierAbsent {
					assert.NotContains(t, body, "required_tier",
						"no single plan lifts a ceiling that depends on how many workspaces already exist")
					return
				}
				assert.Equal(t, tc.requiredTier, body["required_tier"])
			})
		}
	}
}

// The two values in the body that are a contract rather than prose, written out as
// literals rather than as the constants that produce them — a test that asserts
// against its own constant pins nothing at all.
//
// The console renders one component for every licence refusal, and licenseDocsURL is
// the page the Additional Use Grant pins by URL and by version. Changing either
// string is changing a contract, in one case a legal one.
func TestLicenseRefusalBodyIsMachineReadable(t *testing.T) {
	w := httptest.NewRecorder()
	require.True(t, writePermissionError(w, domain.NewFeatureNotLicensedError(domain.FeatureSSO)))

	var body map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))

	assert.Equal(t, "license_required", body["error"])
	// Pinned by the Additional Use Grant, which names the licensed capabilities by
	// URL and by the version of the software being run. It is also why no endpoint
	// here serves the feature matrix: a second copy would drift from the text that
	// is legally binding.
	assert.Equal(t, "https://notifuse.com/licence-features", body["docs"])
	assert.Equal(t, string(domain.FeatureSSO), body["feature"])
}

// Ordering inside writePermissionError, which is not cosmetic.
//
// A dead credential is answered before anything that can be bought — telling the
// holder of a revoked key to go and buy a licence is the one answer they cannot act
// on — and a licence refusal is answered before a permission denial, because 403
// says the signed-in user lacks a grant, which no amount of money fixes.
func TestLicenseRefusalOrdering(t *testing.T) {
	notLicensed := domain.NewFeatureNotLicensedError(domain.FeatureRBAC)

	t.Run("a revoked key still answers 401", func(t *testing.T) {
		w := httptest.NewRecorder()

		require.True(t, writePermissionError(w, fmt.Errorf("%w: %w", domain.ErrAPIKeyRevoked, notLicensed)))

		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})

	t.Run("a licence refusal outranks a permission denial", func(t *testing.T) {
		denial := domain.NewPermissionError(
			domain.PermissionResourceWorkspace,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to workspace required",
		)
		w := httptest.NewRecorder()

		require.True(t, writePermissionError(w, fmt.Errorf("%w: %w", notLicensed, denial)))

		assert.Equal(t, http.StatusPaymentRequired, w.Code)
	})

	// The pre-existing mappings must be untouched: an unlicensed deployment may
	// never answer differently from a licensed one anywhere else.
	t.Run("an ordinary permission denial still answers 403", func(t *testing.T) {
		denial := domain.NewPermissionError(
			domain.PermissionResourceWorkspace,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to workspace required",
		)
		w := httptest.NewRecorder()

		require.True(t, writePermissionError(w, denial))

		assert.Equal(t, http.StatusForbidden, w.Code)
	})
}

// The console signs the user out on any 401, so only a genuine authentication
// failure may answer one. user.me and the root-only routes share this mapping.
func TestSessionCheckStatus(t *testing.T) {
	assert.Equal(t, http.StatusUnauthorized, sessionCheckStatus(domain.ErrSessionAuthFailed))
	assert.Equal(t, http.StatusUnauthorized, sessionCheckStatus(fmt.Errorf("verify: %w", domain.ErrSessionAuthFailed)))
	assert.Equal(t, http.StatusInternalServerError, sessionCheckStatus(errors.New("connection refused")))
}

func TestWriteValidationError(t *testing.T) {
	t.Run("a wrapped validation error answers 400 with its text", func(t *testing.T) {
		w := httptest.NewRecorder()
		handled := writeValidationError(w, fmt.Errorf("service: %w", domain.NewValidationError("cannot delete integration-managed template")))
		require.True(t, handled)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		var body map[string]interface{}
		require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
		assert.Equal(t, "validation error: cannot delete integration-managed template", body["error"])
	})

	t.Run("any other error is left to the caller", func(t *testing.T) {
		w := httptest.NewRecorder()
		handled := writeValidationError(w, errors.New("db error"))
		assert.False(t, handled)
		assert.Equal(t, 0, w.Body.Len())
	})
}

// A segment value error answers 422 with the sentence and the fields; through a wrap too. Other
// errors are left to the caller as before.
func TestWriteServiceError_SegmentValueError(t *testing.T) {
	valueErr := &domain.SegmentValueError{Column: "custom_json_2", Path: []string{"score"}, Type: domain.SegmentValueTypeNumber,
		Email: "joe@example.com", Value: "high", Cause: `invalid input syntax for type numeric: "high"`}

	rr := httptest.NewRecorder()
	require.True(t, writeServiceError(rr, fmt.Errorf("failed: %w", valueErr), "fallback"))
	assert.Equal(t, http.StatusUnprocessableEntity, rr.Code)
	assert.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	assert.JSONEq(t, `{
		"error": "custom_json_2.score: contact joe@example.com holds \"high\", which is not a valid number",
		"value_error": {"column": "custom_json_2", "path": ["score"], "type": "number", "email": "joe@example.com", "value": "high"}
	}`, rr.Body.String())

	other := httptest.NewRecorder()
	assert.False(t, writeServiceError(other, errors.New("failed to preview segment: boom"), "fallback"))
	assert.Equal(t, 0, other.Body.Len())
}

// A send whose template does not render is the caller's template or data: 422 with the error,
// from writeTemplateRenderError and from writeServiceError; any other error is left alone.
func TestWriteTemplateRenderError(t *testing.T) {
	renderErr := &domain.TemplateRenderError{Message: "template compilation failed: Liquid error: divided by 0"}

	for name, write := range map[string]func(http.ResponseWriter, error) bool{
		"writeTemplateRenderError": writeTemplateRenderError,
		"writeServiceError":        func(w http.ResponseWriter, err error) bool { return writeServiceError(w, err, "fallback") },
	} {
		t.Run(name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			require.True(t, write(rr, fmt.Errorf("failed to send notification through any channel: %w", renderErr)))
			assert.Equal(t, http.StatusUnprocessableEntity, rr.Code)
			assert.JSONEq(t, `{"error": "template compilation failed: Liquid error: divided by 0"}`, rr.Body.String())
		})
	}

	other := httptest.NewRecorder()
	assert.False(t, writeTemplateRenderError(other, errors.New("failed to send notification through any channel")))
	assert.Equal(t, 0, other.Body.Len())
}

// The caller's request meeting the object as it is: an object that is not there 404, a state
// that refuses the action 409 with invalid_state, an identifier already taken 409 with
// already_exists, bad input 400. Each is matched through a wrap, as services return them.
func TestWriteServiceError_TypedRequestErrors(t *testing.T) {
	testCases := []struct {
		name         string
		err          error
		expectedCode int
		expectedBody string
	}{
		{
			name:         "not found",
			err:          fmt.Errorf("failed to get notification: %w", &domain.ErrNotFound{Entity: "transactional_notification", ID: "welcome"}),
			expectedCode: http.StatusNotFound,
			expectedBody: `{"error": "transactional_notification not found with ID: welcome"}`,
		},
		{
			name:         "invalid state",
			err:          fmt.Errorf("schedule: %w", domain.NewInvalidStateError("broadcast", "b1", "schedule", "processing")),
			expectedCode: http.StatusConflict,
			expectedBody: `{
				"error": "cannot schedule broadcast b1: its status is processing",
				"invalid_state": {"entity": "broadcast", "id": "b1", "action": "schedule", "status": "processing"}
			}`,
		},
		{
			name:         "already exists",
			err:          fmt.Errorf("failed to create segment: %w", domain.NewAlreadyExistsError("segment", "vip", false)),
			expectedCode: http.StatusConflict,
			expectedBody: `{
				"error": "segment vip already exists",
				"already_exists": {"entity": "segment", "id": "vip", "deleted": false}
			}`,
		},
		{
			name:         "validation error",
			err:          fmt.Errorf("invalid request: %w", domain.NewValidationError("invalid segment tree: branch must have at least one leaf")),
			expectedCode: http.StatusBadRequest,
			expectedBody: `{"error": "validation error: invalid segment tree: branch must have at least one leaf"}`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			require.True(t, writeServiceError(rr, tc.err, "fallback"))
			assert.Equal(t, tc.expectedCode, rr.Code)
			assert.Equal(t, "application/json", rr.Header().Get("Content-Type"))
			assert.JSONEq(t, tc.expectedBody, rr.Body.String())
		})
	}
}

// Identifiers that designate different contacts are a conflict the caller can resolve: 409,
// with each identifier and the contact it designates, and the same through a wrap.
func TestWriteServiceError_ContactIdentityConflict(t *testing.T) {
	conflict := &domain.ErrContactIdentityConflict{Lookup: domain.ContactUpsertLookup{
		Email: "a@example.com", ByEmail: "0190a1b2-0000-7000-8000-00000000000a",
		ExternalID: "user-42", ByExternalID: "0190a1b2-0000-7000-8000-00000000000b",
	}}
	for _, err := range []error{conflict, fmt.Errorf("failed to upsert contact: %w", conflict)} {
		rr := httptest.NewRecorder()
		require.True(t, writeServiceError(rr, err, "fallback"))
		assert.Equal(t, http.StatusConflict, rr.Code)
		assert.Contains(t, rr.Body.String(), `external_id \"user-42\" is contact 0190a1b2-0000-7000-8000-00000000000b`)
		assert.Contains(t, rr.Body.String(), `email \"a@example.com\" is contact 0190a1b2-0000-7000-8000-00000000000a`)
	}
}

// The other refusals of a contact write each keep their own status, through a wrap too.
func TestWriteServiceError_ContactWriteRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
		body string
	}{
		{"concurrent writes", domain.ErrContactUpsertConflict, http.StatusConflict, "try again"},
		{"unknown id", domain.ErrContactNotFound, http.StatusNotFound, "Contact not found"},
		{"creation without email", domain.ErrContactEmailRequired, http.StatusBadRequest, "email is required to create a contact"},
		{"an id that is not a UUID", fmt.Errorf("wrapped: %w", domain.ErrContactIDNotUUID), http.StatusBadRequest, "id must be a UUID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, err := range []error{tc.err, fmt.Errorf("failed to upsert contact: %w", tc.err)} {
				rr := httptest.NewRecorder()
				require.True(t, writeServiceError(rr, err, "fallback"))
				assert.Equal(t, tc.code, rr.Code)
				assert.Contains(t, rr.Body.String(), tc.body)
			}
		})
	}
}

func TestWriteServiceError_CompanyConflictsNameTheCompany(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want map[string]interface{}
	}{
		{"domain of another company", &domain.ErrCompanyDomainTaken{Domain: "acme.com", CompanyID: "co"},
			map[string]interface{}{"error": "domain acme.com already belongs to company co", "company_id": "co", "domain": "acme.com"}},
		{"company already exists", &domain.ErrCompanyAlreadyExists{CompanyID: "co"},
			map[string]interface{}{"error": "company already exists", "company_id": "co"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			require.True(t, writeServiceError(rr, fmt.Errorf("failed to upsert company: %w", tc.err), "fallback"))
			assert.Equal(t, http.StatusConflict, rr.Code)
			var got map[string]interface{}
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestWriteServiceError_CompanyErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
		body string
	}{
		{"unknown company", domain.ErrCompanyNotFound, http.StatusNotFound, "Company not found"},
		{"contact not linked", domain.ErrContactNotLinked, http.StatusNotFound, domain.ErrContactNotLinked.Error()},
		{"name required", domain.ErrCompanyNameRequired, http.StatusBadRequest, domain.ErrCompanyNameRequired.Error()},
		{"webmail domain", domain.ErrFreeMailCompanyDomain, http.StatusBadRequest, domain.ErrFreeMailCompanyDomain.Error()},
		{"primary domain not owned", domain.ErrPrimaryDomainNotOwned, http.StatusBadRequest, domain.ErrPrimaryDomainNotOwned.Error()},
		{"invalid cursor", domain.ErrInvalidCompanyCursor, http.StatusBadRequest, domain.ErrInvalidCompanyCursor.Error()},
		{"duplicate company", domain.ErrDuplicateCompany, http.StatusBadRequest, domain.ErrDuplicateCompany.Error()},
		{"two primaries", domain.ErrMultiplePrimaryCompanies, http.StatusBadRequest, domain.ErrMultiplePrimaryCompanies.Error()},
		{"too many companies", domain.ErrTooManyCompanies, http.StatusBadRequest, domain.ErrTooManyCompanies.Error()},
		{"identifiers of two companies", domain.ErrCompanyIdentityConflict, http.StatusConflict, domain.ErrCompanyIdentityConflict.Error()},
		{"company changed", domain.ErrCompanyConflict, http.StatusConflict, domain.ErrCompanyConflict.Error()},
		{"alias changed owner", domain.ErrCompanyAliasConflict, http.StatusConflict, domain.ErrCompanyAliasConflict.Error()},
		{"concurrent link writes", domain.ErrContactLinkRetryable, http.StatusServiceUnavailable, domain.ErrContactLinkRetryable.Error()},
		{"domain of another company", &domain.ErrCompanyDomainTaken{Domain: "acme.com", CompanyID: "co"}, http.StatusConflict, "domain acme.com already belongs to company co"},
		{"company already exists", &domain.ErrCompanyAlreadyExists{CompanyID: "co"}, http.StatusConflict, "company already exists"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, err := range []error{tc.err, fmt.Errorf("failed to write companies: %w", tc.err)} {
				rr := httptest.NewRecorder()
				require.True(t, writeServiceError(rr, err, "fallback"))
				assert.Equal(t, tc.code, rr.Code)
				assert.Contains(t, rr.Body.String(), tc.body)
				assert.NotContains(t, rr.Body.String(), "failed to write companies")
			}
		})
	}
}
