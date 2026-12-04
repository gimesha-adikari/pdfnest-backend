package tasks

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"pdfnest-backend/internal/identity"
)

type capturedLog struct {
	mu    sync.Mutex
	lines []string
}

func (c *capturedLog) logf(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = append(c.lines, fmt.Sprintf(format, args...))
}

func (c *capturedLog) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.lines...)
}

func useCapturedDenialLog(t *testing.T, now func() time.Time) *capturedLog {
	t.Helper()
	captured := &capturedLog{}
	previous := ledgerDenialLog
	ledgerDenialLog = newReasonLogLimiter(5*time.Minute, now, captured.logf)
	t.Cleanup(func() { ledgerDenialLog = previous })
	return captured
}

func TestClassifyLedgerDenialReasons(t *testing.T) {
	require.Equal(t, "ledger_table_missing", classifyLedgerDenial(false, errLedgerTableMissing))
	require.Equal(t, "ledger_table_missing", classifyLedgerDenial(false, fmt.Errorf("wrapped: %w", errLedgerTableMissing)))
	require.Equal(t, "ledger_database_unavailable", classifyLedgerDenial(false, errLedgerDatabaseUnavailable))
	require.Equal(t, "owner_not_uuid", classifyLedgerDenial(false, errLedgerOwnerNotUUID))
	require.Equal(t, "ledger_query_error", classifyLedgerDenial(false, errors.New("connection refused")))
	require.Equal(t, "owner_deleted", classifyLedgerDenial(false, nil))
}

func TestReasonLogLimiterIsRateLimitedPerReason(t *testing.T) {
	clock := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	captured := useCapturedDenialLog(t, func() time.Time { return clock })

	ledgerDenialLog.log("ledger_table_missing")
	ledgerDenialLog.log("ledger_table_missing")
	ledgerDenialLog.log("ledger_table_missing")
	require.Len(t, captured.snapshot(), 1, "one line per reason inside the window")

	ledgerDenialLog.log("ledger_query_error")
	require.Len(t, captured.snapshot(), 2, "a different reason has its own window")

	clock = clock.Add(4 * time.Minute)
	ledgerDenialLog.log("ledger_table_missing")
	require.Len(t, captured.snapshot(), 2, "still inside the window")

	clock = clock.Add(2 * time.Minute)
	ledgerDenialLog.log("ledger_table_missing")
	require.Len(t, captured.snapshot(), 3, "logs again once the window has passed")
	for _, line := range captured.snapshot() {
		require.Contains(t, line, "reason=")
	}
	require.Contains(t, captured.snapshot()[0], "reason=ledger_table_missing")
	require.Contains(t, captured.snapshot()[0], "20261105_account_cleanup", "points at the migration")
}

func TestAccountTaskDenialIsLoggedOnceWithoutIdentifiers(t *testing.T) {
	_, registry, cleanup := setupDownloadTestRedis(t)
	defer cleanup()
	setAuthorizationTestDB(t, nil)
	captured := useCapturedDenialLog(t, time.Now)

	ownerID := uuid.NewString()
	const taskID = "denial-log-task"
	const capability = "denial-log-capability"
	_, err := registry.SetWithDownloadToken(taskID, "COMPLETED", 100, "", "", ownerID, capability)
	require.NoError(t, err)
	app := authorizationTestApp(t, registry)

	for i := 0; i < 3; i++ {
		request := httptest.NewRequest(http.MethodGet, "/v1/tasks/"+taskID+"?token="+capability, nil)
		request.Header.Set("X-Test-Identity", ownerID)
		request.Header.Set("X-Test-Identity-Type", string(identity.TypeUser))
		response, err := app.Test(request)
		require.NoError(t, err)
		response.Body.Close()
		require.Equal(t, fiber.StatusForbidden, response.StatusCode, "the authorization decision is unchanged")
	}

	lines := captured.snapshot()
	require.Len(t, lines, 1, "three denials inside the window produce one log line")
	require.Contains(t, lines[0], "reason=ledger_database_unavailable")
	for _, secret := range []string{ownerID, taskID, capability} {
		require.False(t, strings.Contains(lines[0], secret), "the log line must not carry identifiers or capabilities")
	}
}
