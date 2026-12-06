package worker

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"pdfnest-backend/internal/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type settlementCall struct {
	requestID string
	status    string
	inTx      bool
}

func recordSettlementCalls(t *testing.T, fail func() error) *[]settlementCall {
	t.Helper()
	calls := &[]settlementCall{}
	previous := SettleOCRV2Job
	SettleOCRV2Job = func(ctx context.Context, tx *gorm.DB, requestID, status string) error {
		*calls = append(*calls, settlementCall{requestID: requestID, status: status, inTx: tx != nil})
		if fail != nil {
			return fail()
		}
		return nil
	}
	t.Cleanup(func() { SettleOCRV2Job = previous })
	return calls
}

func seedActiveDispatch(t *testing.T, db *gorm.DB, submitPath, profile string) models.WorkerResultOwnership {
	t.Helper()
	row := models.WorkerResultOwnership{ID: uuid.NewString(), RequestID: uuid.NewString(), RequestHash: "hash", WorkerJobID: uuid.NewString(), OwnerIdentity: "user:owned", SubmitPath: submitPath, Profile: profile, SourceKeys: `["owned/source.pdf"]`, State: "active", NextAttemptAt: time.Now()}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func ocrV2Status(row models.WorkerResultOwnership, status, resultKey string) []byte {
	body := `{"job_id":"` + row.WorkerJobID + `","status":"` + status + `","owner_identity":"user:owned","profile":"PDF_MARKDOWN_V2"`
	if resultKey != "" {
		body += `,"result_key":"` + resultKey + `"`
	}
	return []byte(body + `}`)
}

func ledgerState(t *testing.T, db *gorm.DB, id string) string {
	t.Helper()
	var row models.WorkerResultOwnership
	if err := db.First(&row, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	return row.State
}

func TestOCRV2SettlementHookRunsOnceOnRecordedSuccess(t *testing.T) {
	db := durabilityDB(t)
	s := &DurabilityStore{DB: db}
	calls := recordSettlementCalls(t, nil)
	row := seedActiveDispatch(t, db, ocrV2SubmitPath, "PDF_MARKDOWN_V2")
	key := "jobs/ocr_v2/structured/pdf_markdown_v2/" + row.WorkerJobID + ".json"

	if err := s.recordStatus(context.Background(), row.WorkerJobID, ocrV2Status(row, "running", ""), time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 0 {
		t.Fatalf("non-terminal status must not settle: %+v", *calls)
	}
	for i := 0; i < 3; i++ {
		if err := s.recordStatus(context.Background(), row.WorkerJobID, ocrV2Status(row, "succeeded", key), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if len(*calls) != 1 || (*calls)[0] != (settlementCall{requestID: row.RequestID, status: "succeeded", inTx: true}) {
		t.Fatalf("success must settle exactly once with the dispatch request ID: %+v", *calls)
	}
	if state := ledgerState(t, db, row.ID); state != "terminal" {
		t.Fatalf("expected terminal ledger row, got %q", state)
	}
}

func TestOCRV2SettlementHookPassesFailedAndCancelledStatuses(t *testing.T) {
	for _, status := range []string{"failed", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			db := durabilityDB(t)
			s := &DurabilityStore{DB: db}
			calls := recordSettlementCalls(t, nil)
			row := seedActiveDispatch(t, db, ocrV2SubmitPath, "PDF_MARKDOWN_V2")
			if err := s.recordStatus(context.Background(), row.WorkerJobID, ocrV2Status(row, status, ""), time.Now()); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 1 || (*calls)[0].status != status || (*calls)[0].requestID != row.RequestID {
				t.Fatalf("unexpected settlement calls: %+v", *calls)
			}
			if state := ledgerState(t, db, row.ID); state != "uncertain_result" {
				t.Fatalf("expected uncertain_result ledger row, got %q", state)
			}
		})
	}
}

func TestOCRV2SettlementFailureRollsBackLedgerUpdateAndRetries(t *testing.T) {
	db := durabilityDB(t)
	s := &DurabilityStore{DB: db}
	failing := true
	calls := recordSettlementCalls(t, func() error {
		if failing {
			return errors.New("billing unavailable")
		}
		return nil
	})
	row := seedActiveDispatch(t, db, ocrV2SubmitPath, "PDF_MARKDOWN_V2")
	key := "jobs/ocr_v2/structured/pdf_markdown_v2/" + row.WorkerJobID + ".json"
	if err := s.recordStatus(context.Background(), row.WorkerJobID, ocrV2Status(row, "succeeded", key), time.Now()); err == nil {
		t.Fatal("a failed settlement must fail the status record")
	}
	var stored models.WorkerResultOwnership
	if err := db.First(&stored, "id = ?", row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.State != "active" || stored.ResultKey != "" || stored.ExpiresAt != nil {
		t.Fatalf("ledger update was not rolled back: %+v", stored)
	}
	failing = false
	if err := s.recordStatus(context.Background(), row.WorkerJobID, ocrV2Status(row, "succeeded", key), time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || ledgerState(t, db, row.ID) != "terminal" {
		t.Fatalf("the next status read must retry settlement: calls=%d", len(*calls))
	}
}

func TestOCRV2SettlementHookIgnoresOtherSubmitPathsAndAlreadyTerminalRows(t *testing.T) {
	db := durabilityDB(t)
	s := &DurabilityStore{DB: db}
	calls := recordSettlementCalls(t, nil)

	legacy := seedActiveDispatch(t, db, "/api/v1/jobs/submit", "")
	legacyBody := []byte(`{"job_id":"` + legacy.WorkerJobID + `","status":"succeeded","result_key":"jobs/markdown/output/` + legacy.WorkerJobID + `.md"}`)
	if err := s.recordStatus(context.Background(), legacy.WorkerJobID, legacyBody, time.Now()); err != nil {
		t.Fatal(err)
	}

	terminal := seedTerminal(t, db, "", time.Now().Add(time.Hour))
	terminalBody := []byte(`{"job_id":"` + terminal.WorkerJobID + `","status":"succeeded","owner_identity":"user:owned","result_key":"` + terminal.ResultKey + `"}`)
	if err := s.recordStatus(context.Background(), terminal.WorkerJobID, terminalBody, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 0 {
		t.Fatalf("hook must only run for new OCR V2 terminal snapshots: %+v", *calls)
	}
}

func TestOCRV2SettlementHookRunsFromBackgroundReconciliation(t *testing.T) {
	db := durabilityDB(t)
	calls := recordSettlementCalls(t, nil)
	s := &DurabilityStore{DB: db}
	row := seedActiveDispatch(t, db, ocrV2SubmitPath, "PDF_MARKDOWN_V2")
	key := "jobs/ocr_v2/structured/pdf_markdown_v2/" + row.WorkerJobID + ".json"
	c := testDurableClient(t, s, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(ocrV2Status(row, "succeeded", key))
	})
	s.HTTP = c
	if err := s.runOnce(context.Background(), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].status != "succeeded" {
		t.Fatalf("reconciler did not settle the job: %+v", *calls)
	}
}
