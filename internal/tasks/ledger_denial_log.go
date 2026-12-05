package tasks

import (
	"errors"
	"log"
	"sync"
	"time"
)

// Reasons an account-owned task read is denied by the deletion-ledger check. Logged as a code only: never a user id,
// task id, token or email.
const (
	reasonLedgerTableMissing        = "ledger_table_missing"
	reasonLedgerDatabaseUnavailable = "ledger_database_unavailable"
	reasonLedgerQueryError          = "ledger_query_error"
	reasonOwnerNotUUID              = "owner_not_uuid"
	reasonOwnerDeleted              = "owner_deleted"
)

var (
	errLedgerTableMissing        = errors.New("account deletion ledger unavailable")
	errLedgerDatabaseUnavailable = errors.New("account deletion database unavailable")
	errLedgerOwnerNotUUID        = errors.New("account task owner is not a UUID")
)

// classifyLedgerDenial maps the ledger check outcome to a reason code. It only describes a denial; it never decides one.
func classifyLedgerDenial(allowed bool, err error) string {
	switch {
	case errors.Is(err, errLedgerTableMissing):
		return reasonLedgerTableMissing
	case errors.Is(err, errLedgerDatabaseUnavailable):
		return reasonLedgerDatabaseUnavailable
	case errors.Is(err, errLedgerOwnerNotUUID):
		return reasonOwnerNotUUID
	case err != nil:
		return reasonLedgerQueryError
	default:
		return reasonOwnerDeleted
	}
}

// reasonLogLimiter writes at most one line per reason per window, process wide, so a polling client cannot flood the log.
type reasonLogLimiter struct {
	mu    sync.Mutex
	every time.Duration
	last  map[string]time.Time
	now   func() time.Time
	logf  func(string, ...any)
}

func newReasonLogLimiter(every time.Duration, now func() time.Time, logf func(string, ...any)) *reasonLogLimiter {
	return &reasonLogLimiter{every: every, last: map[string]time.Time{}, now: now, logf: logf}
}

func (l *reasonLogLimiter) log(reason string) {
	l.mu.Lock()
	t := l.now()
	if previous, ok := l.last[reason]; ok && t.Sub(previous) < l.every {
		l.mu.Unlock()
		return
	}
	l.last[reason] = t
	l.mu.Unlock()
	hint := ""
	if reason == reasonLedgerTableMissing {
		hint = "; apply config/migrations/20261105_account_cleanup.up.sql (see docs/durability-migration-release-runbook.md)"
	}
	l.logf("[TASK AUTH] account task read denied: reason=%s (rate limited, at most one line per reason per %s)%s", reason, l.every, hint)
}

var ledgerDenialLog = newReasonLogLimiter(5*time.Minute, time.Now, log.Printf)
