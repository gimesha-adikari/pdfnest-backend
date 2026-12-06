package billing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"pdfnest-backend/config"
	"pdfnest-backend/internal/models"
	"pdfnest-backend/internal/tasks"
	"pdfnest-backend/internal/worker"

	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// ocrV2SettlementDB opens an isolated schema in the DATABASE_URL test
// database with the billing and worker ledger tables.
func ocrV2SettlementDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		t.Skip("isolated PostgreSQL via DATABASE_URL is required")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		t.Skip("DATABASE_URL must be a postgres:// URL for schema isolation")
	}
	root, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Skip("PostgreSQL unavailable")
	}
	schema := "ocrv2_settlement_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if err := root.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	db, err := gorm.Open(postgres.Open(parsed.String()), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.TaskCompletion{}, &config.User{}, &config.Subscription{}, &config.BillingReservation{}, &config.UsageLog{}, &models.WorkerResultOwnership{}); err != nil {
		t.Fatal(err)
	}
	previousDB := config.DB
	config.DB = db
	t.Cleanup(func() {
		config.DB = previousDB
		worker.SetDurabilityStore(nil)
		sqlDB, _ := db.DB()
		_ = sqlDB.Close()
		_ = root.Exec("DROP SCHEMA " + schema + " CASCADE").Error
		rootDB, _ := root.DB()
		_ = rootDB.Close()
	})
	return db
}

type ocrV2Fixture struct {
	db          *gorm.DB
	userID      string
	requestID   string
	reservation *config.BillingReservation
}

func newOCRV2Fixture(t *testing.T) ocrV2Fixture {
	t.Helper()
	t.Setenv("BILLING_MODE", "normal")
	db := ocrV2SettlementDB(t)
	userID, _ := createTestUserAndSub(db)
	requestID := uuid.NewString()
	reservation, err := Default.ReserveWithTaskID(userID, ConvertPDFToMarkdown, 4, 0, "/api/v2/ocr/pdf-to-markdown-v2/jobs", OCRV2ReservationTaskID(requestID))
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if reservation.ID == "" || reservation.Units == 0 {
		t.Fatalf("expected a persisted billable reservation: %+v", reservation)
	}
	return ocrV2Fixture{db: db, userID: userID, requestID: requestID, reservation: reservation}
}

func (f ocrV2Fixture) settle(t *testing.T, status string) {
	t.Helper()
	if err := f.db.Transaction(func(tx *gorm.DB) error {
		return SettleOCRV2Job(context.Background(), tx, f.requestID, status)
	}); err != nil {
		t.Fatalf("settle %s: %v", status, err)
	}
}

type ocrV2Usage struct {
	status    string
	usageLogs int64
	usedUnits int
	credits   int
}

func (f ocrV2Fixture) usage(t *testing.T) ocrV2Usage {
	t.Helper()
	var stored config.BillingReservation
	if err := f.db.First(&stored, "id = ?", f.reservation.ID).Error; err != nil {
		t.Fatal(err)
	}
	var logs int64
	if err := f.db.Model(&config.UsageLog{}).Where("user_id = ?", f.userID).Count(&logs).Error; err != nil {
		t.Fatal(err)
	}
	var sub config.Subscription
	if err := f.db.First(&sub, "user_id = ?", f.userID).Error; err != nil {
		t.Fatal(err)
	}
	return ocrV2Usage{status: stored.Status, usageLogs: logs, usedUnits: sub.UsedUnitsMonthly, credits: sub.CustomCredits}
}

func (f ocrV2Fixture) requireCharged(t *testing.T, got ocrV2Usage) {
	t.Helper()
	if got.status != "committed" || got.usageLogs != 1 || got.usedUnits != f.reservation.PlanUnits {
		t.Fatalf("expected exactly one charge of %d plan units, got %+v", f.reservation.PlanUnits, got)
	}
}

func (f ocrV2Fixture) requireReleased(t *testing.T, got ocrV2Usage) {
	t.Helper()
	if got.status != "released" || got.usageLogs != 0 || got.usedUnits != 0 {
		t.Fatalf("expected a released reservation with no usage, got %+v", got)
	}
}

func TestSettleOCRV2JobSuccessCharges(t *testing.T) {
	f := newOCRV2Fixture(t)
	f.settle(t, "succeeded")
	f.requireCharged(t, f.usage(t))
}

func TestSettleOCRV2JobFailedAndCancelledRelease(t *testing.T) {
	for _, status := range []string{"failed", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			f := newOCRV2Fixture(t)
			f.settle(t, status)
			f.requireReleased(t, f.usage(t))
		})
	}
}

func TestSettleOCRV2JobChargeTwiceIsNoOp(t *testing.T) {
	f := newOCRV2Fixture(t)
	f.settle(t, "succeeded")
	first := f.usage(t)
	f.settle(t, "succeeded")
	if got := f.usage(t); got != first {
		t.Fatalf("second charge changed usage: %+v -> %+v", first, got)
	}
	f.requireCharged(t, first)
}

func TestSettleOCRV2JobReleaseTwiceIsNoOp(t *testing.T) {
	f := newOCRV2Fixture(t)
	f.settle(t, "failed")
	f.settle(t, "cancelled")
	f.requireReleased(t, f.usage(t))
}

func TestSettleOCRV2JobReleaseAfterChargeStaysCharged(t *testing.T) {
	f := newOCRV2Fixture(t)
	f.settle(t, "succeeded")
	f.settle(t, "failed")
	f.settle(t, "cancelled")
	f.requireCharged(t, f.usage(t))
}

func TestSettleOCRV2JobLateSuccessAfterReleaseIsNoOp(t *testing.T) {
	f := newOCRV2Fixture(t)
	f.settle(t, "cancelled")
	f.settle(t, "succeeded")
	f.requireReleased(t, f.usage(t))
}

func TestSettleOCRV2JobWithoutReservationIsNoOp(t *testing.T) {
	f := newOCRV2Fixture(t)
	other := f
	other.requestID = uuid.NewString()
	for _, status := range []string{"succeeded", "failed", "cancelled", "running", ""} {
		other.settle(t, status)
	}
	if err := SettleOCRV2Job(context.Background(), f.db, "", "succeeded"); err != nil {
		t.Fatalf("blank request ID must be a no-op: %v", err)
	}
	if got := f.usage(t); got.status != "reserved" || got.usageLogs != 0 {
		t.Fatalf("an unrelated job settled this reservation: %+v", got)
	}
}

func TestSettleOCRV2JobIgnoresNonTerminalStatus(t *testing.T) {
	f := newOCRV2Fixture(t)
	f.settle(t, "running")
	f.settle(t, "cancel_requested")
	if got := f.usage(t); got.status != "reserved" {
		t.Fatalf("non-terminal status settled the reservation: %+v", got)
	}
}

func TestInitializeWiresOCRV2SettlementIntoWorkerLedger(t *testing.T) {
	previous := worker.SettleOCRV2Job
	previousGuestQuota := GuestQuota
	previousSettle := tasks.SettleTaskBilling
	previousStale, previousCommit, previousCancel := tasks.StaleTaskBillingHandlerWithKind, tasks.CommitTaskBillingHandlerWithKind, tasks.CancelTaskBillingHandlerWithKind
	previousLegacyStale, previousLegacyCommit, previousLegacyCancel := tasks.StaleTaskBillingHandler, tasks.CommitTaskBillingHandler, tasks.CancelTaskBillingHandler
	t.Cleanup(func() {
		worker.SettleOCRV2Job = previous
		GuestQuota = previousGuestQuota
		tasks.SettleTaskBilling = previousSettle
		tasks.StaleTaskBillingHandlerWithKind, tasks.CommitTaskBillingHandlerWithKind, tasks.CancelTaskBillingHandlerWithKind = previousStale, previousCommit, previousCancel
		tasks.StaleTaskBillingHandler, tasks.CommitTaskBillingHandler, tasks.CancelTaskBillingHandler = previousLegacyStale, previousLegacyCommit, previousLegacyCancel
	})
	worker.SettleOCRV2Job = nil
	Initialize(GuestQuota)
	if worker.SettleOCRV2Job == nil {
		t.Fatal("Initialize must install the OCR V2 ledger settlement hook")
	}
}

// The ledger reconciler records the worker's terminal status and settles the
// reservation in the same transaction, for each terminal outcome.
func TestOCRV2LedgerReconciliationSettlesReservations(t *testing.T) {
	cases := []struct {
		status string
		code   string
		want   string
	}{
		{"succeeded", "", "committed"},
		{"failed", "PASSWORD_REQUIRED", "released"},
		{"failed", "STRUCTURED_ENGINE_UNAVAILABLE", "released"},
		{"cancelled", "CANCELLED", "released"},
	}
	for _, tc := range cases {
		t.Run(tc.status+"_"+tc.code, func(t *testing.T) {
			f := newOCRV2Fixture(t)
			previous := worker.SettleOCRV2Job
			worker.SettleOCRV2Job = SettleOCRV2Job
			t.Cleanup(func() { worker.SettleOCRV2Job = previous })

			jobID := uuid.NewString()
			row := models.WorkerResultOwnership{ID: uuid.NewString(), RequestID: f.requestID, RequestHash: "hash", WorkerJobID: jobID, OwnerIdentity: f.userID, SubmitPath: "/internal/ocr/v2/jobs", Profile: "PDF_MARKDOWN_V2", SourceKeys: `["jobs/ocr_v2/structured/input/source.pdf"]`, State: "active", NextAttemptAt: time.Now().Add(-time.Second)}
			if err := f.db.Create(&row).Error; err != nil {
				t.Fatal(err)
			}
			body := `{"job_id":"` + jobID + `","status":"` + tc.status + `","owner_identity":"` + f.userID + `","profile":"PDF_MARKDOWN_V2"`
			if tc.status == "succeeded" {
				body += `,"result_key":"jobs/ocr_v2/structured/pdf_markdown_v2/` + jobID + `.json"`
			}
			if tc.code != "" {
				body += `,"error_code":"` + tc.code + `"`
			}
			body += `}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/internal/ocr/v2/jobs/"+jobID {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write([]byte(body))
			}))
			t.Cleanup(server.Close)
			worker.SetDurabilityStore(&worker.DurabilityStore{DB: f.db, HTTP: server.Client(), BaseURL: server.URL})
			for i := 0; i < 2; i++ {
				if err := worker.RunDurabilityOnce(context.Background(), time.Now()); err != nil {
					t.Fatalf("reconcile: %v", err)
				}
			}
			got := f.usage(t)
			if got.status != tc.want {
				t.Fatalf("expected %s reservation, got %+v", tc.want, got)
			}
			if tc.want == "committed" {
				f.requireCharged(t, got)
			} else {
				f.requireReleased(t, got)
			}
		})
	}
}

func (f ocrV2Fixture) ledgerRow(t *testing.T, owner string) string {
	t.Helper()
	jobID := uuid.NewString()
	row := models.WorkerResultOwnership{ID: uuid.NewString(), RequestID: f.requestID, RequestHash: "hash", WorkerJobID: jobID, OwnerIdentity: owner, SubmitPath: "/internal/ocr/v2/jobs", Profile: "PDF_MARKDOWN_V2", SourceKeys: `["jobs/ocr_v2/structured/input/source.pdf"]`, State: "active", NextAttemptAt: time.Now()}
	if err := f.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	return jobID
}

func TestReleaseOCRV2JobForOwnerReleasesOnceForTheOwner(t *testing.T) {
	f := newOCRV2Fixture(t)
	jobID := f.ledgerRow(t, f.userID)
	for i := 0; i < 2; i++ {
		if err := ReleaseOCRV2JobForOwner(context.Background(), jobID, f.userID); err != nil {
			t.Fatalf("release %d: %v", i, err)
		}
	}
	f.requireReleased(t, f.usage(t))
	// A late success after the cancel release does not charge.
	f.settle(t, "succeeded")
	f.requireReleased(t, f.usage(t))
}

func TestReleaseOCRV2JobForOwnerChecksOwnership(t *testing.T) {
	f := newOCRV2Fixture(t)
	other, _ := createTestUserAndSub(f.db)
	jobID := f.ledgerRow(t, f.userID)
	if err := ReleaseOCRV2JobForOwner(context.Background(), jobID, other); err != nil {
		t.Fatal(err)
	}
	if got := f.usage(t); got.status != "reserved" {
		t.Fatalf("another identity released the reservation: %+v", got)
	}
	// A ledger row owned by someone else never releases the owner's credit.
	foreignJob := f.ledgerRowWithRequest(t, other)
	if err := ReleaseOCRV2JobForOwner(context.Background(), foreignJob, f.userID); err != nil {
		t.Fatal(err)
	}
	if got := f.usage(t); got.status != "reserved" {
		t.Fatalf("a foreign ledger row released the reservation: %+v", got)
	}
}

func (f ocrV2Fixture) ledgerRowWithRequest(t *testing.T, owner string) string {
	t.Helper()
	jobID := uuid.NewString()
	row := models.WorkerResultOwnership{ID: uuid.NewString(), RequestID: f.requestID + "-foreign", RequestHash: "hash", WorkerJobID: jobID, OwnerIdentity: owner, SubmitPath: "/internal/ocr/v2/jobs", Profile: "PDF_MARKDOWN_V2", SourceKeys: `["jobs/ocr_v2/structured/input/other.pdf"]`, State: "active", NextAttemptAt: time.Now()}
	if err := f.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	// Point a reservation of the owner at the foreign request too, so only the
	// ownership check stops the release.
	if err := f.db.Model(&config.BillingReservation{}).Where("id = ?", f.reservation.ID).Update("task_id", OCRV2ReservationTaskID(row.RequestID)).Error; err != nil {
		t.Fatal(err)
	}
	return jobID
}

func TestReleaseOCRV2JobForOwnerKeepsCharges(t *testing.T) {
	f := newOCRV2Fixture(t)
	jobID := f.ledgerRow(t, f.userID)
	f.settle(t, "succeeded")
	if err := ReleaseOCRV2JobForOwner(context.Background(), jobID, f.userID); err != nil {
		t.Fatal(err)
	}
	f.requireCharged(t, f.usage(t))
}

func TestReleaseOCRV2JobForOwnerWithoutReservationIsNoOp(t *testing.T) {
	f := newOCRV2Fixture(t)
	for _, args := range [][2]string{{uuid.NewString(), f.userID}, {"", f.userID}, {uuid.NewString(), ""}} {
		if err := ReleaseOCRV2JobForOwner(context.Background(), args[0], args[1]); err != nil {
			t.Fatalf("release %v: %v", args, err)
		}
	}
	if got := f.usage(t); got.status != "reserved" {
		t.Fatalf("an unrelated release changed the reservation: %+v", got)
	}
}
