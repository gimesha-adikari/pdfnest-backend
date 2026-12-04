package config

import (
	"context"
	"errors"
	"log"
	"time"

	"gorm.io/gorm"
)

// AccountCleanupLedgerMigration is the file that creates public.account_storage_cleanups.
const AccountCleanupLedgerMigration = "config/migrations/20261105_account_cleanup.up.sql"

// LedgerProbe reports whether the account cleanup ledger table exists.
type LedgerProbe func(ctx context.Context) (present bool, err error)

// ProbeAccountCleanupLedger is a read-only existence check (to_regclass); it never creates or alters anything.
func ProbeAccountCleanupLedger(db *gorm.DB) LedgerProbe {
	return func(ctx context.Context) (bool, error) {
		if db == nil {
			return false, errors.New("database unavailable")
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var present bool
		if err := db.WithContext(ctx).Raw("SELECT to_regclass('public.account_storage_cleanups') IS NOT NULL").Scan(&present).Error; err != nil {
			return false, err
		}
		return present, nil
	}
}

// ReportAccountCleanupLedger logs at most one ERROR line and never fails: the ledger is checked lazily by task
// authorization (which denies when it is missing, deliberately), so a missing table is made visible at startup instead of
// being silent. The driver error text is not logged (it can carry connection details).
func ReportAccountCleanupLedger(probe LedgerProbe, logf func(string, ...any)) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	present, err := probe(ctx)
	switch {
	case err != nil:
		logf("[SCHEMA ERROR] account cleanup ledger check could not run (database query failed); until it can, signed-in users may be unable to read their own tasks and account deletion may be disabled")
		return false
	case !present:
		logf("[SCHEMA ERROR] account cleanup ledger table public.account_storage_cleanups is missing: signed-in users cannot read their own tasks (task status and download return 403) and account deletion is disabled. Apply %s after the durability migration (see docs/durability-migration-release-runbook.md)", AccountCleanupLedgerMigration)
		return false
	}
	return true
}

func checkAccountCleanupLedgerAtStartup(db *gorm.DB, logf func(string, ...any)) {
	if !IsManagedEnvironment() {
		return
	}
	ReportAccountCleanupLedger(ProbeAccountCleanupLedger(db), logf)
}

// CheckAccountCleanupLedgerAtStartup runs after ValidateBackendDurabilitySchema in managed environments (canary, staging,
// production). It only logs; it never changes a validation result and never stops startup.
func CheckAccountCleanupLedgerAtStartup(db *gorm.DB) {
	checkAccountCleanupLedgerAtStartup(db, log.Printf)
}
