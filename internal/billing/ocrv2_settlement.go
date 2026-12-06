package billing

import (
	"context"
	"errors"
	"strings"

	"pdfnest-backend/config"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// OCRV2ReservationTaskPrefix marks billing reservations tied to an OCR V2 job
// by the dispatch request ID the job is admitted under.
const OCRV2ReservationTaskPrefix = "ocrv2:"

// OCRV2ReservationTaskID is the BillingReservation.TaskID for an OCR V2 job
// admitted under requestID. Reserving with it lets the job ledger find the
// reservation before the worker has assigned a job ID.
func OCRV2ReservationTaskID(requestID string) string {
	return OCRV2ReservationTaskPrefix + strings.TrimSpace(requestID)
}

// SettleOCRV2Job settles the database reservations tied to an OCR V2 job
// inside the job ledger's transaction: a succeeded job commits them, a failed
// or cancelled job releases them. It is idempotent. A job with no tied
// reservation (guests, unbilled routes, jobs created before reservations
// existed) is a no-op, as is any non-terminal status.
func SettleOCRV2Job(ctx context.Context, tx *gorm.DB, requestID, status string) error {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return nil
	}
	succeeded := status == "succeeded"
	if !succeeded && status != "failed" && status != "cancelled" {
		return nil
	}
	if tx == nil {
		return errors.New("billing database not configured")
	}
	if ctx != nil {
		tx = tx.WithContext(ctx)
	}
	var reservations []config.BillingReservation
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("task_id = ? AND status = ?", OCRV2ReservationTaskID(requestID), "reserved").
		Order("created_at ASC, id ASC").
		Find(&reservations).Error; err != nil {
		return err
	}
	for _, reservation := range reservations {
		var err error
		if succeeded {
			err = Default.commitTransaction(tx, reservation.ID, false)
		} else {
			err = releaseTransaction(tx, reservation.ID)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
