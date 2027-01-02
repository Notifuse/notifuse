package testutil

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/stretchr/testify/require"
)

// IntegrationTestSuite provides a complete testing environment
type IntegrationTestSuite struct {
	DBManager     *DatabaseManager
	ServerManager *ServerManager
	APIClient     *APIClient
	DataFactory   *TestDataFactory
	Config        *config.Config
	T             *testing.T
}

// NewIntegrationTestSuite creates a new integration test suite
func NewIntegrationTestSuite(t *testing.T, appFactory func(*config.Config) AppInterface) *IntegrationTestSuite {
	// Skip if not running integration tests
	if os.Getenv("INTEGRATION_TESTS") != "true" {
		t.Skip("Skipping integration test. Set INTEGRATION_TESTS=true to run.")
	}

	suite := &IntegrationTestSuite{T: t}

	// Setup database
	suite.DBManager = NewDatabaseManager()
	err := suite.DBManager.Setup()
	require.NoError(t, err, "Failed to setup test database")

	// Wait for database to be ready
	err = suite.DBManager.WaitForDatabase(30)
	require.NoError(t, err, "Database not ready")

	// Setup server
	suite.ServerManager = NewServerManager(appFactory, suite.DBManager)
	err = suite.ServerManager.Start()
	require.NoError(t, err, "Failed to start test server")

	// Setup API client
	suite.APIClient = NewAPIClient(suite.ServerManager.GetURL())

	// Setup data factory with repositories from the app
	app := suite.ServerManager.GetApp()
	suite.DataFactory = NewTestDataFactory(
		suite.DBManager.GetDB(),
		app.GetUserRepository(),
		app.GetWorkspaceRepository(),
		app.GetContactRepository(),
		app.GetListRepository(),
		app.GetTemplateRepository(),
		app.GetBroadcastRepository(),
		app.GetMessageHistoryRepository(),
		app.GetContactListRepository(),
		app.GetTransactionalNotificationRepository(),
	)

	// Seed initial test data
	err = suite.DBManager.SeedTestData()
	require.NoError(t, err, "Failed to seed test data")

	// Set workspace ID for API client
	suite.APIClient.SetWorkspaceID("test-workspace-id")

	suite.Config = suite.ServerManager.GetApp().GetConfig()

	return suite
}

// NewIntegrationTestSuiteWithLiveScheduler creates an integration test suite
// that drives the real TaskScheduler ticker + HTTP dispatch, instead of the
// direct-execution branch NewIntegrationTestSuite uses.
//
// Use this for tests that need to exercise the scheduler → /api/tasks.execute
// HTTP round-trip (e.g. reproducing scheduler-dispatch bugs like #317). All
// other helpers (factory, APIClient) work identically.
func NewIntegrationTestSuiteWithLiveScheduler(t *testing.T, appFactory func(*config.Config) AppInterface) *IntegrationTestSuite {
	if os.Getenv("INTEGRATION_TESTS") != "true" {
		t.Skip("Skipping integration test. Set INTEGRATION_TESTS=true to run.")
	}

	suite := &IntegrationTestSuite{T: t}

	suite.DBManager = NewDatabaseManager()
	require.NoError(t, suite.DBManager.Setup(), "Failed to setup test database")
	require.NoError(t, suite.DBManager.WaitForDatabase(30), "Database not ready")

	suite.ServerManager = NewServerManagerWithLiveScheduler(appFactory, suite.DBManager)
	// Live scheduler needs a long-lived context; tie to the app's shutdown context
	// so the scheduler stops cleanly when app.Shutdown() fires during suite.Cleanup().
	require.NoError(t, suite.ServerManager.StartLive(context.Background()),
		"Failed to start live-scheduler test server")

	suite.APIClient = NewAPIClient(suite.ServerManager.GetURL())

	app := suite.ServerManager.GetApp()
	suite.DataFactory = NewTestDataFactory(
		suite.DBManager.GetDB(),
		app.GetUserRepository(),
		app.GetWorkspaceRepository(),
		app.GetContactRepository(),
		app.GetListRepository(),
		app.GetTemplateRepository(),
		app.GetBroadcastRepository(),
		app.GetMessageHistoryRepository(),
		app.GetContactListRepository(),
		app.GetTransactionalNotificationRepository(),
	)

	require.NoError(t, suite.DBManager.SeedTestData(), "Failed to seed test data")
	suite.APIClient.SetWorkspaceID("test-workspace-id")
	suite.Config = suite.ServerManager.GetApp().GetConfig()

	return suite
}

// NewIntegrationTestSuiteWithDirectScheduler creates an integration test suite that
// drives the real TaskScheduler ticker with the internal scheduler ENABLED (so
// directExecution=true) and an unreachable APIEndpoint. Use this to verify the
// production Cloud path: tasks must execute in-process, never via HTTP self-dispatch.
// All other helpers (factory, APIClient) work identically to the live-scheduler suite.
func NewIntegrationTestSuiteWithDirectScheduler(t *testing.T, appFactory func(*config.Config) AppInterface) *IntegrationTestSuite {
	return NewIntegrationTestSuiteWithDirectSchedulerCtx(t, context.Background(), appFactory)
}

// NewIntegrationTestSuiteWithDirectSchedulerCtx is NewIntegrationTestSuiteWithDirectScheduler
// with the scheduler's context supplied by the caller.
//
// Cancelling that context interrupts whatever slice is executing: in
// direct-execution mode it is the ancestor of the context ExecuteTask hands the
// processor (scheduler.Start → run → executeTasks → ExecutePendingTasks →
// executeTasksDirectly → ExecuteTask). This is how a test reaches the
// interruption path — the release-without-spending-a-retry branch and the
// pause-with-a-reason outcome — which nothing else can trigger now that the
// HTTP handlers detach from their request.
//
// Prefer this over driving app.Shutdown(): shutdown also tears down the
// connection pool, which races the very writes the assertions look for. Note
// that the background workers share this context too, so cancelling also stops
// the sending engine.
func NewIntegrationTestSuiteWithDirectSchedulerCtx(t *testing.T, ctx context.Context, appFactory func(*config.Config) AppInterface) *IntegrationTestSuite {
	if os.Getenv("INTEGRATION_TESTS") != "true" {
		t.Skip("Skipping integration test. Set INTEGRATION_TESTS=true to run.")
	}

	suite := &IntegrationTestSuite{T: t}

	suite.DBManager = NewDatabaseManager()
	require.NoError(t, suite.DBManager.Setup(), "Failed to setup test database")
	require.NoError(t, suite.DBManager.WaitForDatabase(30), "Database not ready")

	suite.ServerManager = NewServerManagerWithLiveScheduler(appFactory, suite.DBManager)
	require.NoError(t, suite.ServerManager.StartLiveDirect(ctx),
		"Failed to start direct-scheduler test server")

	suite.APIClient = NewAPIClient(suite.ServerManager.GetURL())

	app := suite.ServerManager.GetApp()
	suite.DataFactory = NewTestDataFactory(
		suite.DBManager.GetDB(),
		app.GetUserRepository(),
		app.GetWorkspaceRepository(),
		app.GetContactRepository(),
		app.GetListRepository(),
		app.GetTemplateRepository(),
		app.GetBroadcastRepository(),
		app.GetMessageHistoryRepository(),
		app.GetContactListRepository(),
		app.GetTransactionalNotificationRepository(),
	)

	require.NoError(t, suite.DBManager.SeedTestData(), "Failed to seed test data")
	suite.APIClient.SetWorkspaceID("test-workspace-id")
	suite.Config = suite.ServerManager.GetApp().GetConfig()

	return suite
}

// FindAvailablePort finds an available TCP port for testing
func FindAvailablePort(t *testing.T) int {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Failed to find available port: %v", err)
	}
	defer listener.Close()

	addr := listener.Addr().(*net.TCPAddr)
	return addr.Port
}

// Cleanup cleans up all test resources
func (s *IntegrationTestSuite) Cleanup() {
	if s.ServerManager != nil {
		s.ServerManager.Stop()
	}
	if s.DBManager != nil {
		s.DBManager.Cleanup()
	}
}

// ResetData cleans and reseeds test data
func (s *IntegrationTestSuite) ResetData() {
	err := s.DBManager.CleanupTestData()
	require.NoError(s.T, err, "Failed to cleanup test data")

	err = s.DBManager.SeedTestData()
	require.NoError(s.T, err, "Failed to seed test data")
}

// ============================================================================
// Token Cache - Reduces redundant authentication calls in integration tests
// ============================================================================

// TokenCache provides a thread-safe cache for authentication tokens within a test suite.
// This significantly reduces test execution time by avoiding repeated sign-in flows
// for the same user across multiple subtests.
type TokenCache struct {
	mu     sync.RWMutex
	tokens map[string]string // email -> token
	client *APIClient
}

// NewTokenCache creates a token cache bound to an API client
func NewTokenCache(client *APIClient) *TokenCache {
	return &TokenCache{
		tokens: make(map[string]string),
		client: client,
	}
}

// GetOrCreate returns a cached token or performs the authentication flow.
// This method is thread-safe and handles concurrent access properly.
func (tc *TokenCache) GetOrCreate(t *testing.T, email string) string {
	// Try read lock first for fast path
	tc.mu.RLock()
	if token, exists := tc.tokens[email]; exists {
		tc.mu.RUnlock()
		return token
	}
	tc.mu.RUnlock()

	// Acquire write lock for authentication
	tc.mu.Lock()
	defer tc.mu.Unlock()

	// Double-check after acquiring write lock (another goroutine may have added it)
	if token, exists := tc.tokens[email]; exists {
		return token
	}

	// Perform the authentication flow
	token := tc.performSignIn(t, email)
	tc.tokens[email] = token
	return token
}

// performSignIn executes the complete sign-in flow for an email address.
// This performs the magic code sign-in and verification.
func (tc *TokenCache) performSignIn(t *testing.T, email string) string {
	// Save and restore current token
	currentToken := tc.client.GetToken()
	defer tc.client.SetToken(currentToken)

	tc.client.SetToken("")

	// Step 1: Sign in (generates magic code)
	signInReq := map[string]string{"email": email}
	resp, err := tc.client.Post("/api/user.signin", signInReq)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode, "Sign-in failed for %s", email)

	var signInResponse map[string]interface{}
	err = json.NewDecoder(resp.Body).Decode(&signInResponse)
	require.NoError(t, err)

	// Get magic code from response (only available in test/development mode)
	// Note: the API returns the code as "code", not "magic_code"
	code, ok := signInResponse["code"].(string)
	require.True(t, ok, "Magic code not found in response for %s", email)

	// Step 2: Verify magic code
	verifyReq := map[string]string{
		"email": email,
		"code":  code,
	}
	verifyResp, err := tc.client.Post("/api/user.verify", verifyReq)
	require.NoError(t, err)
	defer verifyResp.Body.Close()

	require.Equal(t, http.StatusOK, verifyResp.StatusCode, "Verification failed for %s", email)

	var authResponse map[string]interface{}
	err = json.NewDecoder(verifyResp.Body).Decode(&authResponse)
	require.NoError(t, err)

	token, ok := authResponse["token"].(string)
	require.True(t, ok, "Token not found in auth response for %s", email)

	return token
}

// Clear removes all cached tokens (useful for test isolation if needed)
func (tc *TokenCache) Clear() {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	tc.tokens = make(map[string]string)
}

// WaitForBroadcastCompletion waits for a broadcast to reach a terminal state
// Returns the final broadcast status or error if timeout/failure occurs
func WaitForBroadcastCompletion(t *testing.T, client *APIClient, broadcastID string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	checkInterval := 500 * time.Millisecond

	for time.Now().Before(deadline) {
		resp, err := client.GetBroadcast(broadcastID)
		if err != nil {
			return "", fmt.Errorf("failed to get broadcast: %w", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != 200 {
			return "", fmt.Errorf("unexpected status code %d when getting broadcast", resp.StatusCode)
		}

		var result map[string]interface{}
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			return "", fmt.Errorf("failed to decode broadcast response: %w", err)
		}

		broadcastData, ok := result["broadcast"].(map[string]interface{})
		if !ok {
			return "", fmt.Errorf("invalid broadcast response format")
		}

		status, ok := broadcastData["status"].(string)
		if !ok {
			return "", fmt.Errorf("broadcast status not found or invalid type")
		}

		// Check for terminal states
		switch status {
		case "sent", "completed":
			return status, nil // Success!
		case "failed", "cancelled":
			return status, fmt.Errorf("broadcast reached terminal state: %s", status)
		case "draft", "scheduled", "sending", "testing", "test_completed", "paused", "winner_selected":
			// Still in progress, keep waiting
		default:
			t.Logf("Unknown broadcast status: %s, continuing to wait", status)
		}

		time.Sleep(checkInterval)
	}

	return "", fmt.Errorf("timeout waiting for broadcast completion after %v", timeout)
}

// WaitForCondition waits for a condition to be true within a timeout
func WaitForCondition(t *testing.T, condition func() bool, timeout time.Duration, message string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			t.Fatalf("Timeout waiting for condition: %s", message)
		case <-ticker.C:
			if condition() {
				return
			}
		}
	}
}

// GenerateRandomString generates a random string of specified length
func GenerateRandomString(length int) string {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, length)
	_, err := rand.Read(b)
	if err != nil {
		// Fallback to a deterministic approach if random fails
		for i := range b {
			b[i] = charset[i%len(charset)]
		}
	} else {
		for i := range b {
			b[i] = charset[b[i]%byte(len(charset))]
		}
	}
	return string(b)
}

// GenerateTestEmail generates a test email address
func GenerateTestEmail() string {
	// Lower case, as a contact's email is stored: test SQL finds the contact by this value.
	return fmt.Sprintf("test-%s@example.com", strings.ToLower(GenerateRandomString(8)))
}

// CreateTestLogger creates a logger for testing
func CreateTestLogger() logger.Logger {
	return logger.NewLogger()
}

// AssertEventuallyTrue asserts that a condition becomes true within a timeout
func AssertEventuallyTrue(t *testing.T, condition func() bool, timeout time.Duration, message string) {
	require.Eventually(t, condition, timeout, 100*time.Millisecond, message)
}

// AssertNeverTrue asserts that a condition never becomes true within a duration
func AssertNeverTrue(t *testing.T, condition func() bool, duration time.Duration, message string) {
	require.Never(t, condition, duration, 100*time.Millisecond, message)
}

// SkipIfShort skips the test if running in short mode
func SkipIfShort(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
}

// RequireEnvironmentVar requires an environment variable to be set
func RequireEnvironmentVar(t *testing.T, envVar string) string {
	value := os.Getenv(envVar)
	if value == "" {
		t.Fatalf("Required environment variable %s is not set", envVar)
	}
	return value
}

// SetupTestEnvironment sets up environment variables for testing
func SetupTestEnvironment() {
	// Don't set TEST_DB_HOST here - let it use the default or be set externally
	// This allows for flexibility between local and containerized environments
	// os.Setenv("TEST_DB_HOST", "localhost") // Default handled in connection_pool.go
	// os.Setenv("TEST_DB_PORT", "5433")      // Default handled in connection_pool.go
	os.Setenv("TEST_DB_USER", "notifuse_test")
	os.Setenv("TEST_DB_PASSWORD", "test_password")
	os.Setenv("ENVIRONMENT", "test")

	// Use faster SMTP dial timeout for tests (2s instead of 30s)
	// This dramatically speeds up ESP failure tests that connect to non-existent ports
	os.Setenv("SMTP_DIAL_TIMEOUT", "2s")
}

// CleanupTestEnvironment cleans up test environment variables and connections
func CleanupTestEnvironment() {
	// Clean up the global connection pool to prevent connection leaks between tests
	CleanupAllTestConnections()

	// Don't unset TEST_DB_HOST and TEST_DB_PORT - they may have been set externally
	// and are needed by subsequent tests that recreate the connection pool
	os.Unsetenv("TEST_DB_USER")
	os.Unsetenv("TEST_DB_PASSWORD")
	os.Unsetenv("ENVIRONMENT")
	os.Unsetenv("SMTP_DIAL_TIMEOUT")
}

// CleanupAllTestConnections cleans up the global connection pool
// This should be called at the end of test runs to ensure no connections leak
func CleanupAllTestConnections() error {
	return CleanupGlobalTestPool()
}

// GetTestConnectionCount returns the current number of active test connections
func GetTestConnectionCount() int {
	pool := GetGlobalTestPool()
	return pool.GetConnectionCount()
}

// WaitForBroadcastStatus polls a broadcast until it reaches one of the expected statuses, and returns it. The
// worker moves the broadcasts, so a test calls StartBackgroundWorkers first.
func WaitForBroadcastStatus(t *testing.T, client *APIClient, broadcastID string, acceptableStatuses []string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	pollInterval := 100 * time.Millisecond
	lastStatus := ""

	for time.Now().Before(deadline) {
		resp, err := client.GetBroadcast(broadcastID)
		if err != nil {
			return "", fmt.Errorf("failed to get broadcast: %w", err)
		}

		var result map[string]interface{}
		err = json.NewDecoder(resp.Body).Decode(&result)
		resp.Body.Close()

		if err != nil {
			return "", fmt.Errorf("failed to decode broadcast response: %w", err)
		}

		if broadcastData, ok := result["broadcast"].(map[string]interface{}); ok {
			if status, ok := broadcastData["status"].(string); ok {
				if status != lastStatus {
					t.Logf("Broadcast %s current status: %s", broadcastID, status)
					lastStatus = status
				}

				// Check if we've reached an acceptable status
				for _, acceptable := range acceptableStatuses {
					if status == acceptable {
						return status, nil
					}
				}

				// Check for failure states
				if status == "failed" || status == "cancelled" {
					return status, fmt.Errorf("broadcast reached terminal failure state: %s", status)
				}
			}
		}

		time.Sleep(pollInterval)
	}

	return "", fmt.Errorf("timeout waiting for broadcast to reach status %v after %v (it is %s)", acceptableStatuses, timeout, lastStatus)
}

// VerifyBroadcastWinnerTemplate checks that a broadcast has the expected winning template
func VerifyBroadcastWinnerTemplate(client *APIClient, broadcastID, expectedTemplateID string) error {
	resp, err := client.GetBroadcast(broadcastID)
	if err != nil {
		return fmt.Errorf("failed to get broadcast: %w", err)
	}
	defer resp.Body.Close()

	var result map[string]interface{}
	err = json.NewDecoder(resp.Body).Decode(&result)
	if err != nil {
		return fmt.Errorf("failed to decode broadcast response: %w", err)
	}

	broadcastData, ok := result["broadcast"].(map[string]interface{})
	if !ok {
		return fmt.Errorf("broadcast data not found in response")
	}

	winningTemplate, ok := broadcastData["winning_template"]
	if !ok || winningTemplate == nil {
		return fmt.Errorf("winning_template not set")
	}

	if winningTemplate.(string) != expectedTemplateID {
		return fmt.Errorf("expected winning template %s, got %s", expectedTemplateID, winningTemplate.(string))
	}

	return nil
}

// WaitForTaskCompletion waits for a task to reach a terminal state (completed, failed, or cancelled)
// Returns the final task status and any error that occurred
func WaitForTaskCompletion(t *testing.T, client *APIClient, workspaceID, taskID string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	pollInterval := 500 * time.Millisecond

	for time.Now().Before(deadline) {
		resp, err := client.GetTask(workspaceID, taskID)
		if err != nil {
			return "", fmt.Errorf("failed to get task: %w", err)
		}

		var result map[string]interface{}
		err = json.NewDecoder(resp.Body).Decode(&result)
		resp.Body.Close()

		if err != nil {
			return "", fmt.Errorf("failed to decode task response: %w", err)
		}

		if taskData, ok := result["task"].(map[string]interface{}); ok {
			if status, ok := taskData["status"].(string); ok {
				t.Logf("Task %s current status: %s", taskID, status)

				// Check for terminal states
				switch status {
				case "completed":
					return status, nil // Success!
				case "failed":
					errorMsg := ""
					if errMsg, ok := taskData["error_message"].(string); ok {
						errorMsg = errMsg
					}
					return status, fmt.Errorf("task failed: %s", errorMsg)
				case "cancelled":
					return status, fmt.Errorf("task was cancelled")
				case "pending", "running", "paused":
					// Still in progress, keep waiting
				default:
					t.Logf("Unknown task status: %s, continuing to wait", status)
				}
			}
		}

		time.Sleep(pollInterval)
	}

	return "", fmt.Errorf("timeout waiting for task completion after %v", timeout)
}

// VerifyTasksProcessed checks that tasks in the given list were attempted to be processed
// Returns a map of task IDs to their final status
func VerifyTasksProcessed(t *testing.T, client *APIClient, workspaceID string, taskIDs []string, timeout time.Duration) map[string]string {
	results := make(map[string]string)
	deadline := time.Now().Add(timeout)
	pollInterval := 500 * time.Millisecond

	remainingTasks := make(map[string]bool)
	for _, id := range taskIDs {
		remainingTasks[id] = true
	}

	for time.Now().Before(deadline) && len(remainingTasks) > 0 {
		for taskID := range remainingTasks {
			resp, err := client.GetTask(workspaceID, taskID)
			if err != nil {
				t.Logf("Failed to get task %s: %v", taskID, err)
				continue
			}

			var result map[string]interface{}
			err = json.NewDecoder(resp.Body).Decode(&result)
			resp.Body.Close()

			if err != nil {
				t.Logf("Failed to decode task %s response: %v", taskID, err)
				continue
			}

			if taskData, ok := result["task"].(map[string]interface{}); ok {
				if status, ok := taskData["status"].(string); ok {
					// Task has been processed if it's no longer "pending"
					if status != "pending" {
						results[taskID] = status
						delete(remainingTasks, taskID)
						t.Logf("Task %s processed with status: %s", taskID, status)
					}
				}
			}
		}

		if len(remainingTasks) > 0 {
			time.Sleep(pollInterval)
		}
	}

	// Add any remaining tasks as "pending" (not processed)
	for taskID := range remainingTasks {
		results[taskID] = "pending"
		t.Logf("Task %s remained in pending state", taskID)
	}

	return results
}

// WaitForSegmentBuilt waits for a segment to reach "built" status
// Returns the final status or error if timeout/failure occurs
func WaitForSegmentBuilt(t *testing.T, client *APIClient, workspaceID, segmentID string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	pollInterval := 500 * time.Millisecond

	for time.Now().Before(deadline) {
		// Execute pending tasks on each poll to ensure build tasks are processed
		// Uses GET /api/cron which triggers ExecutePendingTasks
		execResp, err := client.Get("/api/cron?limit=10")
		if err == nil {
			execResp.Body.Close()
		}

		resp, err := client.Get(fmt.Sprintf("/api/segments.get?workspace_id=%s&id=%s", workspaceID, segmentID))
		if err != nil {
			return "", fmt.Errorf("failed to get segment: %w", err)
		}

		var result map[string]interface{}
		err = json.NewDecoder(resp.Body).Decode(&result)
		resp.Body.Close()

		if err != nil {
			return "", fmt.Errorf("failed to decode segment response: %w", err)
		}

		if segmentData, ok := result["segment"].(map[string]interface{}); ok {
			if status, ok := segmentData["status"].(string); ok {
				t.Logf("Segment %s current status: %s", segmentID, status)

				switch status {
				case "built", "active":
					return status, nil // Success! Segments become "active" after building
				case "failed":
					return status, fmt.Errorf("segment build failed")
				case "building", "pending":
					// Still in progress, keep waiting
				default:
					t.Logf("Unknown segment status: %s, continuing to wait", status)
				}
			}
		}

		time.Sleep(pollInterval)
	}

	return "", fmt.Errorf("timeout waiting for segment to build after %v", timeout)
}

// CleanupAllTasks deletes all tasks for a workspace
// This is useful for cleaning up evergreen tasks between tests
func CleanupAllTasks(t *testing.T, client *APIClient, workspaceID string) error {
	// List all tasks
	params := map[string]string{
		"workspace_id": workspaceID,
		"limit":        "1000", // High limit to get all tasks
	}

	resp, err := client.ListTasks(params)
	if err != nil {
		return fmt.Errorf("failed to list tasks: %w", err)
	}
	defer resp.Body.Close()

	var result map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return fmt.Errorf("failed to decode task list: %w", err)
	}

	tasks, ok := result["tasks"].([]interface{})
	if !ok {
		return nil // No tasks to clean up
	}

	// Delete each task
	deletedCount := 0
	for _, taskInterface := range tasks {
		taskData := taskInterface.(map[string]interface{})
		taskID, ok := taskData["id"].(string)
		if !ok {
			continue
		}

		deleteResp, err := client.DeleteTask(workspaceID, taskID)
		if err != nil {
			t.Logf("Failed to delete task %s: %v", taskID, err)
			continue
		}
		deleteResp.Body.Close()
		deletedCount++
	}

	if deletedCount > 0 {
		t.Logf("Cleaned up %d tasks for workspace %s", deletedCount, workspaceID)
	}

	return nil
}

// WaitForBuildTaskCreated waits for a build_segment task to be created for a specific segment
// Returns the task ID or error if timeout occurs
func WaitForBuildTaskCreated(t *testing.T, client *APIClient, workspaceID, segmentID string, afterTime time.Time, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	pollInterval := 500 * time.Millisecond

	for time.Now().Before(deadline) {
		resp, err := client.ListTasks(map[string]string{
			"workspace_id": workspaceID,
			"type":         "build_segment",
		})
		if err != nil {
			return "", fmt.Errorf("failed to list tasks: %w", err)
		}

		var result map[string]interface{}
		err = json.NewDecoder(resp.Body).Decode(&result)
		resp.Body.Close()

		if err != nil {
			return "", fmt.Errorf("failed to decode tasks response: %w", err)
		}

		// Safe nil check for tasks array
		tasks, ok := result["tasks"].([]interface{})
		if !ok || tasks == nil {
			time.Sleep(pollInterval)
			continue
		}

		for _, taskInterface := range tasks {
			task := taskInterface.(map[string]interface{})

			// Check if this task is for our segment
			if state, ok := task["state"].(map[string]interface{}); ok {
				if buildSegment, ok := state["build_segment"].(map[string]interface{}); ok {
					if taskSegmentID, ok := buildSegment["segment_id"].(string); ok && taskSegmentID == segmentID {
						// Check if created after the specified time
						if createdAtStr, ok := task["created_at"].(string); ok {
							createdAt, err := time.Parse(time.RFC3339, createdAtStr)
							if err == nil && createdAt.After(afterTime) {
								taskID := task["id"].(string)
								t.Logf("Found build task %s for segment %s", taskID, segmentID)
								return taskID, nil
							}
						}
					}
				}
			}
		}

		time.Sleep(pollInterval)
	}

	return "", fmt.Errorf("timeout waiting for build task to be created for segment %s after %v", segmentID, timeout)
}

// MailpitMessageSummary represents a message summary from Mailpit API list endpoint
type MailpitMessageSummary struct {
	ID        string `json:"ID"`
	MessageID string `json:"MessageID"`
	From      struct {
		Name    string `json:"Name"`
		Address string `json:"Address"`
	} `json:"From"`
	To []struct {
		Name    string `json:"Name"`
		Address string `json:"Address"`
	} `json:"To"`
	Cc []struct {
		Name    string `json:"Name"`
		Address string `json:"Address"`
	} `json:"Cc"`
	Bcc []struct {
		Name    string `json:"Name"`
		Address string `json:"Address"`
	} `json:"Bcc"`
	Subject     string    `json:"Subject"`
	Created     time.Time `json:"Created"`
	Size        int       `json:"Size"`
	Attachments int       `json:"Attachments"`
}

// MailpitMessage represents a full message from Mailpit API (with headers and content)
type MailpitMessage struct {
	ID        string `json:"ID"`
	MessageID string `json:"MessageID"`
	From      struct {
		Name    string `json:"Name"`
		Address string `json:"Address"`
	} `json:"From"`
	To []struct {
		Name    string `json:"Name"`
		Address string `json:"Address"`
	} `json:"To"`
	Cc []struct {
		Name    string `json:"Name"`
		Address string `json:"Address"`
	} `json:"Cc"`
	Subject     string              `json:"Subject"`
	Date        time.Time           `json:"Date"`
	Text        string              `json:"Text"`
	HTML        string              `json:"HTML"`
	Size        int                 `json:"Size"`
	Headers     map[string][]string `json:"Headers,omitempty"`
	Inline      []MailpitPart       `json:"Inline"`
	Attachments []MailpitPart       `json:"Attachments"`
}

// MailpitPart represents an inline or attachment MIME part as reported by the
// Mailpit message API.
type MailpitPart struct {
	PartID      string `json:"PartID"`
	FileName    string `json:"FileName"`
	ContentType string `json:"ContentType"`
	ContentID   string `json:"ContentID"`
	Size        int    `json:"Size"`
}

// MailpitMessagesResponse represents the response from Mailpit's messages API
type MailpitMessagesResponse struct {
	Total         int                     `json:"total"`
	Count         int                     `json:"count"`
	MessagesCount int                     `json:"messages_count"`
	Start         int                     `json:"start"`
	Messages      []MailpitMessageSummary `json:"messages"`
}

// CheckMailpitForRecipients checks if an email was sent to all expected recipients via Mailpit
// Returns a map of recipient email addresses to whether they received the email
func CheckMailpitForRecipients(t *testing.T, subject string, expectedRecipients []string, timeout time.Duration) (map[string]bool, error) {
	deadline := time.Now().Add(timeout)
	pollInterval := 500 * time.Millisecond
	mailpitURL := "http://localhost:8025/api/v1/messages"

	results := make(map[string]bool)
	for _, recipient := range expectedRecipients {
		results[recipient] = false
	}

	httpClient := &http.Client{Timeout: 5 * time.Second}

	for time.Now().Before(deadline) {
		resp, err := httpClient.Get(mailpitURL)
		if err != nil {
			t.Logf("Failed to connect to Mailpit API: %v", err)
			time.Sleep(pollInterval)
			continue
		}

		var apiResp MailpitMessagesResponse
		err = json.NewDecoder(resp.Body).Decode(&apiResp)
		resp.Body.Close()

		if err != nil {
			t.Logf("Failed to decode Mailpit response: %v", err)
			time.Sleep(pollInterval)
			continue
		}

		// Check each message for matching subject and recipients
		for _, msg := range apiResp.Messages {
			// Check if this message matches our subject
			if !strings.Contains(msg.Subject, subject) {
				continue
			}

			// Check To recipients
			for _, to := range msg.To {
				email := strings.ToLower(to.Address)
				for _, expected := range expectedRecipients {
					if strings.ToLower(expected) == email {
						results[expected] = true
						t.Logf("Found email for recipient: %s", expected)
					}
				}
			}

			// Check CC recipients
			for _, cc := range msg.Cc {
				email := strings.ToLower(cc.Address)
				for _, expected := range expectedRecipients {
					if strings.ToLower(expected) == email {
						results[expected] = true
						t.Logf("Found email for CC recipient: %s", expected)
					}
				}
			}

			// Note: BCC recipients won't appear in headers (that's the point of BCC)
			// but they should still receive the email, so we need to check individual messages
		}

		// Check if all recipients have been found
		allFound := true
		for _, found := range results {
			if !found {
				allFound = false
				break
			}
		}

		if allFound {
			return results, nil
		}

		time.Sleep(pollInterval)
	}

	// Return what we found even if not all recipients received the email
	return results, nil
}

// extractEmailFromHeader extracts email address from a header value like "Name <email@example.com>"
func extractEmailFromHeader(header string) string {
	// Check if email is in angle brackets
	start := strings.Index(header, "<")
	end := strings.Index(header, ">")

	if start != -1 && end != -1 && end > start {
		return strings.TrimSpace(header[start+1 : end])
	}

	// Otherwise return the whole header trimmed
	return strings.TrimSpace(header)
}

// ClearMailpitMessages deletes all messages from Mailpit
func ClearMailpitMessages(t *testing.T) error {
	httpClient := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest("DELETE", "http://localhost:8025/api/v1/messages", nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("failed to clear Mailpit messages: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status code from Mailpit: %d", resp.StatusCode)
	}

	t.Log("Cleared all Mailpit messages")
	return nil
}

// GetMailpitMessage fetches a single message with full headers from Mailpit
func GetMailpitMessage(t *testing.T, messageID string) (*MailpitMessage, error) {
	httpClient := &http.Client{Timeout: 5 * time.Second}

	// Fetch message details
	resp, err := httpClient.Get(fmt.Sprintf("http://localhost:8025/api/v1/message/%s", messageID))
	if err != nil {
		return nil, fmt.Errorf("failed to get message from Mailpit: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code from Mailpit: %d", resp.StatusCode)
	}

	var msg MailpitMessage
	if err := json.NewDecoder(resp.Body).Decode(&msg); err != nil {
		return nil, fmt.Errorf("failed to decode Mailpit message: %w", err)
	}

	// Fetch headers from separate endpoint (Mailpit requires this)
	headersResp, err := httpClient.Get(fmt.Sprintf("http://localhost:8025/api/v1/message/%s/headers", messageID))
	if err != nil {
		return nil, fmt.Errorf("failed to get headers from Mailpit: %w", err)
	}
	defer headersResp.Body.Close()

	// A message returned without its headers would let an assertion that a header is
	// absent pass on nothing, so headers that could not be read are an error. Every email
	// has headers, so an empty set (a null body included) means they were not read.
	if headersResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code from Mailpit headers of message %s: %d", messageID, headersResp.StatusCode)
	}
	if err := json.NewDecoder(headersResp.Body).Decode(&msg.Headers); err != nil {
		return nil, fmt.Errorf("failed to decode Mailpit headers of message %s: %w", messageID, err)
	}
	if len(msg.Headers) == 0 {
		return nil, fmt.Errorf("no headers returned by Mailpit for message %s", messageID)
	}

	return &msg, nil
}

// GetMailpitMessageRaw fetches the raw RFC 5322 source of a message from Mailpit.
// This is used to assert on the on-the-wire MIME structure (e.g. multipart/related).
func GetMailpitMessageRaw(t *testing.T, messageID string) (string, error) {
	httpClient := &http.Client{Timeout: 5 * time.Second}
	resp, err := httpClient.Get(fmt.Sprintf("http://localhost:8025/api/v1/message/%s/raw", messageID))
	if err != nil {
		return "", fmt.Errorf("failed to get raw message from Mailpit: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected status code from Mailpit raw endpoint: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read raw message body: %w", err)
	}
	return string(body), nil
}

// GetMailpitMessageEventually reads a message, polling again after a failed read until the
// timeout. A scan that skipped a message it could not read would miss the email it looks for,
// or pass an assertion that no such email exists.
func GetMailpitMessageEventually(t *testing.T, messageID string, timeout time.Duration) (*MailpitMessage, error) {
	deadline := time.Now().Add(timeout)
	for {
		msg, err := GetMailpitMessage(t, messageID)
		if err == nil || !time.Now().Before(deadline) {
			return msg, err
		}
		t.Logf("Failed to read Mailpit message %s, polling again: %v", messageID, err)
		time.Sleep(200 * time.Millisecond)
	}
}

// WaitForMailpitMessageByRecipient polls Mailpit until an email for the given recipient is found,
// then returns the full MailpitMessage (with Subject, HTML, Text fields).
func WaitForMailpitMessageByRecipient(t *testing.T, recipientEmail string, timeout time.Duration) (*MailpitMessage, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error
	httpClient := &http.Client{Timeout: 5 * time.Second}
	pollInterval := 500 * time.Millisecond

	for time.Now().Before(deadline) {
		resp, err := httpClient.Get("http://localhost:8025/api/v1/search?query=" + url.QueryEscape("to:"+recipientEmail))
		if err != nil {
			t.Logf("Failed to connect to Mailpit: %v", err)
			time.Sleep(pollInterval)
			continue
		}

		var apiResp MailpitMessagesResponse
		err = json.NewDecoder(resp.Body).Decode(&apiResp)
		resp.Body.Close()

		if err != nil {
			t.Logf("Failed to decode Mailpit response: %v", err)
			time.Sleep(pollInterval)
			continue
		}

	scan:
		for _, msg := range apiResp.Messages {
			for _, to := range msg.To {
				if strings.EqualFold(recipientEmail, to.Address) {
					t.Logf("Found email for recipient: %s (message ID: %s)", recipientEmail, msg.ID)
					found, err := GetMailpitMessage(t, msg.ID)
					if err == nil {
						return found, nil
					}
					// A passing Mailpit failure: poll again until the deadline. The scan stops
					// at this newest match, so a failed read never falls back to an older
					// email to the same recipient.
					lastErr = err
					t.Logf("Failed to read Mailpit message %s: %v", msg.ID, err)
					break scan
				}
			}
		}
		time.Sleep(pollInterval)
	}
	if lastErr != nil {
		return nil, fmt.Errorf("timeout waiting for email to %s after %v: %w", recipientEmail, timeout, lastErr)
	}
	return nil, fmt.Errorf("timeout waiting for email to %s after %v", recipientEmail, timeout)
}

// GetMailpitMessageCount returns the total count of messages matching a subject substring
// This is useful for verifying broadcast delivery to large recipient lists
func GetMailpitMessageCount(t *testing.T, subject string) (int, error) {
	httpClient := &http.Client{Timeout: 10 * time.Second}

	// The search API answers for a subject without a space. The subject goes into the URL
	// unescaped and unquoted, so Mailpit refuses one with a space (400) and the count comes
	// from listing the messages: the path most callers take.
	searchURL := fmt.Sprintf("http://localhost:8025/api/v1/search?query=subject:%s", subject)
	resp, err := httpClient.Get(searchURL)
	if err != nil {
		return 0, fmt.Errorf("failed to search Mailpit: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// A refused query (a subject with a space): count by listing
		return getMailpitMessageCountByListing(t, subject)
	}

	var apiResp MailpitMessagesResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return 0, fmt.Errorf("failed to decode Mailpit search response: %w", err)
	}

	// messages_count is the search's count; total is the whole mailbox.
	return apiResp.MessagesCount, nil
}

// CountMailpitMessagesBySubject counts the listed messages whose subject contains subject. It
// reads the list alone, no message's headers, and compares the subjects itself rather than
// going through Mailpit's search.
func CountMailpitMessagesBySubject(t *testing.T, subject string) (int, error) {
	return getMailpitMessageCountByListing(t, subject)
}

// getMailpitMessageCountByListing counts messages by listing all and filtering by subject
func getMailpitMessageCountByListing(t *testing.T, subject string) (int, error) {
	httpClient := &http.Client{Timeout: 30 * time.Second}

	// Get all messages with high limit
	mailpitURL := "http://localhost:8025/api/v1/messages?limit=10000"
	resp, err := httpClient.Get(mailpitURL)
	if err != nil {
		return 0, fmt.Errorf("failed to list Mailpit messages: %w", err)
	}
	defer resp.Body.Close()

	var apiResp MailpitMessagesResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return 0, fmt.Errorf("failed to decode Mailpit response: %w", err)
	}

	count := 0
	for _, msg := range apiResp.Messages {
		if strings.Contains(msg.Subject, subject) {
			count++
		}
	}

	return count, nil
}

// GetAllMailpitRecipients returns all unique recipient email addresses for messages matching a subject
// This is the primary verification function for Issue #157 - ensures no recipients are skipped
func GetAllMailpitRecipients(t *testing.T, subject string) (map[string]bool, error) {
	httpClient := &http.Client{Timeout: 30 * time.Second}

	// Get all messages with high limit to capture all broadcast emails
	mailpitURL := "http://localhost:8025/api/v1/messages?limit=10000"
	resp, err := httpClient.Get(mailpitURL)
	if err != nil {
		return nil, fmt.Errorf("failed to list Mailpit messages: %w", err)
	}
	defer resp.Body.Close()

	var apiResp MailpitMessagesResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, fmt.Errorf("failed to decode Mailpit response: %w", err)
	}

	recipients := make(map[string]bool)
	for _, msg := range apiResp.Messages {
		// Only count messages matching our subject
		if !strings.Contains(msg.Subject, subject) {
			continue
		}

		// Collect all To recipients
		for _, to := range msg.To {
			email := strings.ToLower(strings.TrimSpace(to.Address))
			if email != "" {
				recipients[email] = true
			}
		}
	}

	t.Logf("Found %d unique recipients for subject containing '%s'", len(recipients), subject)
	return recipients, nil
}

// GetMailpitMessagesByRecipient returns, for each recipient of a message whose subject
// contains subject, every such message they received, with its headers.
func GetMailpitMessagesByRecipient(t *testing.T, subject string) (map[string][]*MailpitMessage, error) {
	httpClient := &http.Client{Timeout: 30 * time.Second}

	resp, err := httpClient.Get("http://localhost:8025/api/v1/messages?limit=10000")
	if err != nil {
		return nil, fmt.Errorf("failed to list Mailpit messages: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code listing Mailpit messages: %d", resp.StatusCode)
	}

	var apiResp MailpitMessagesResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, fmt.Errorf("failed to decode Mailpit response: %w", err)
	}

	messages := make(map[string][]*MailpitMessage)
	for _, summary := range apiResp.Messages {
		if !strings.Contains(summary.Subject, subject) {
			continue
		}
		msg, err := GetMailpitMessageEventually(t, summary.ID, 5*time.Second)
		if err != nil {
			return nil, err
		}
		for _, to := range summary.To {
			if email := strings.ToLower(strings.TrimSpace(to.Address)); email != "" {
				messages[email] = append(messages[email], msg)
			}
		}
	}
	return messages, nil
}

// WaitForMailpitMessages waits until the expected count of messages arrive in Mailpit
// This is useful when testing async broadcast delivery to many recipients
func WaitForMailpitMessages(t *testing.T, subject string, expectedCount int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	pollInterval := 2 * time.Second
	lastCount := 0

	t.Logf("Waiting for %d emails with subject '%s' (timeout: %v)", expectedCount, subject, timeout)

	for time.Now().Before(deadline) {
		count, err := GetMailpitMessageCount(t, subject)
		if err != nil {
			t.Logf("Warning: failed to get Mailpit message count: %v", err)
			time.Sleep(pollInterval)
			continue
		}

		// Log progress if count changed
		if count != lastCount {
			t.Logf("Mailpit message count: %d / %d (%.1f%%)", count, expectedCount, float64(count)/float64(expectedCount)*100)
			lastCount = count
		}

		if count >= expectedCount {
			t.Logf("All %d emails received in Mailpit", expectedCount)
			return nil
		}

		time.Sleep(pollInterval)
	}

	// Timeout - get final count for error message
	finalCount, _ := GetMailpitMessageCount(t, subject)
	return fmt.Errorf("timeout waiting for %d emails (got %d after %v)", expectedCount, finalCount, timeout)
}

// WaitForMailpitMessagesFast waits for messages with fast polling (200ms interval).
// Returns the MailpitMessagesResponse when at least one message matching subject is found.
// If subject is empty, returns when any message is found.
func WaitForMailpitMessagesFast(t *testing.T, subject string, timeout time.Duration) (*MailpitMessagesResponse, error) {
	deadline := time.Now().Add(timeout)
	pollInterval := 200 * time.Millisecond
	httpClient := &http.Client{Timeout: 5 * time.Second}
	mailpitURL := "http://localhost:8025/api/v1/messages"

	for time.Now().Before(deadline) {
		resp, err := httpClient.Get(mailpitURL)
		if err != nil {
			time.Sleep(pollInterval)
			continue
		}

		var data MailpitMessagesResponse
		if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
			resp.Body.Close()
			time.Sleep(pollInterval)
			continue
		}
		resp.Body.Close()

		// If no subject filter, return any messages
		if subject == "" && len(data.Messages) > 0 {
			return &data, nil
		}

		// Filter by subject
		for _, msg := range data.Messages {
			if strings.Contains(msg.Subject, subject) {
				return &data, nil
			}
		}

		time.Sleep(pollInterval)
	}

	return nil, fmt.Errorf("timeout waiting for messages with subject '%s'", subject)
}

// CountWaitingEmails gives how many emails of a workspace the sending engine still has to conclude, by status.
func CountWaitingEmails(app AppInterface, workspaceID string) (map[string]int, error) {
	db, err := app.GetWorkspaceRepository().GetConnection(context.Background(), workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to open the workspace database: %w", err)
	}
	rows, err := db.QueryContext(context.Background(), `SELECT status, COUNT(*) FROM send_requests GROUP BY status`)
	if err != nil {
		return nil, fmt.Errorf("failed to count the waiting emails: %w", err)
	}
	defer func() { _ = rows.Close() }()
	counts := map[string]int{}
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return nil, fmt.Errorf("failed to read the waiting emails: %w", err)
		}
		counts[status] = count
	}
	return counts, rows.Err()
}

// WaitForEmailsToLeave waits until the sending engine has concluded every email of a workspace, sent or not.
// Those of a paused broadcast wait for someone, so they do not count.
func WaitForEmailsToLeave(t *testing.T, app AppInterface, workspaceID string, timeout time.Duration) error {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		counts, err := CountWaitingEmails(app, workspaceID)
		if err != nil {
			return err
		}
		if counts["queued"]+counts["claimed"]+counts["retry"] == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("emails still wait after %v: %v", timeout, counts)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
