package config

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type ledgerLog struct{ lines []string }

func (l *ledgerLog) logf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func TestAccountCleanupLedgerPresentLogsNothing(t *testing.T) {
	logged := &ledgerLog{}
	present := ReportAccountCleanupLedger(func(context.Context) (bool, error) { return true, nil }, logged.logf)
	require.True(t, present)
	require.Empty(t, logged.lines)
}

func TestAccountCleanupLedgerMissingLogsOneErrorAndContinues(t *testing.T) {
	logged := &ledgerLog{}
	present := ReportAccountCleanupLedger(func(context.Context) (bool, error) { return false, nil }, logged.logf)
	require.False(t, present, "reports absence to the caller; startup must continue")
	require.Len(t, logged.lines, 1, "exactly one line")
	line := logged.lines[0]
	require.Contains(t, line, "ERROR")
	require.Contains(t, line, "account_storage_cleanups")
	require.Contains(t, line, "signed-in users cannot read their own tasks")
	require.Contains(t, line, "account deletion is disabled")
	require.Contains(t, line, "20261105_account_cleanup.up.sql")
	require.NotContains(t, line, "\n")
}

func TestAccountCleanupLedgerQueryErrorIsLoggedDistinctly(t *testing.T) {
	logged := &ledgerLog{}
	secret := "postgres://user:secret-password@host/db"
	present := ReportAccountCleanupLedger(func(context.Context) (bool, error) { return false, errors.New("dial " + secret) }, logged.logf)
	require.False(t, present)
	require.Len(t, logged.lines, 1)
	line := logged.lines[0]
	require.Contains(t, line, "ERROR")
	require.Contains(t, line, "could not run")
	require.NotContains(t, line, "is missing", "distinct from the missing-table message")
	require.False(t, strings.Contains(line, secret) || strings.Contains(line, "secret-password"), "driver error text is never logged")
}

func TestProbeAccountCleanupLedgerReportsConnectionFailure(t *testing.T) {
	missingSocket := filepath.Join(t.TempDir(), "no-postgres.sock")
	db, err := gorm.Open(postgres.Open("host="+missingSocket+" port=55447 user=platen_test dbname=platen_ledger_test sslmode=disable connect_timeout=1"), &gorm.Config{DisableAutomaticPing: true})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	_, err = ProbeAccountCleanupLedger(db)(context.Background())
	require.Error(t, err)
	_, err = ProbeAccountCleanupLedger(nil)(context.Background())
	require.Error(t, err)
}

func TestStartupLedgerCheckOnlyRunsInManagedEnvironments(t *testing.T) {
	for _, env := range []string{"", "development", "test"} {
		t.Run("unmanaged:"+env, func(t *testing.T) {
			t.Setenv("APP_ENV", env)
			logged := &ledgerLog{}
			checkAccountCleanupLedgerAtStartup(nil, logged.logf)
			require.Empty(t, logged.lines, "no log and no probe outside canary, staging and production")
		})
	}
	for _, env := range []string{"canary", "staging", "production"} {
		t.Run("managed:"+env, func(t *testing.T) {
			t.Setenv("APP_ENV", env)
			logged := &ledgerLog{}
			require.NotPanics(t, func() { checkAccountCleanupLedgerAtStartup(nil, logged.logf) }, "startup must continue")
			require.Len(t, logged.lines, 1)
			require.Contains(t, logged.lines[0], "could not run")
		})
	}
}
