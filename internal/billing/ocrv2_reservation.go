package billing

import (
	"errors"
	"log"
	"os"
	"strings"

	"pdfnest-backend/internal/analyzer/engine/ai"
	"pdfnest-backend/internal/analyzer/engine/parsers"
	"pdfnest-backend/internal/idempotency"
	"pdfnest-backend/internal/identity"

	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
)

// OCRV2AccountBillingEnv names the switch that turns on signed-in billing for
// PDF to Markdown V2 jobs. Only the exact value "true" enables it; it is read
// on every request so it can be turned on or off without a rebuild.
const OCRV2AccountBillingEnv = "PDF_TO_MARKDOWN_V2_ACCOUNT_BILLING_ENABLED"

// LocalOCRV2DispatchID is the request local holding the dispatch ID a signed-in
// V2 job's reservation is tied to. The job must be submitted under this ID so
// the job ledger can settle the reservation.
const LocalOCRV2DispatchID = "billing_ocrv2_dispatch_id"

// A reservation failure that is not a BillingError may carry database or driver
// detail, so the client gets only this. The code is deliberately not
// BILLING_ERROR, which the frontend treats as a usage limit.
const (
	ocrV2BillingUnavailableCode    = "BILLING_UNAVAILABLE"
	ocrV2BillingUnavailableMessage = "Unable to process request."
)

// OCRV2AccountBillingEnabled reports whether signed-in V2 job billing is on.
func OCRV2AccountBillingEnabled() bool {
	return strings.TrimSpace(os.Getenv(OCRV2AccountBillingEnv)) == "true"
}

// OCRV2DispatchID returns the dispatch ID reserved for this request, if any.
func OCRV2DispatchID(c *fiber.Ctx) string {
	id, _ := c.Locals(LocalOCRV2DispatchID).(string)
	return strings.TrimSpace(id)
}

// UseJobReservation bills an asynchronous V2 job when it is created and
// settles it when the job finishes. Guests keep the guest quota, which is
// charged when the job is accepted. Signed-in users are unbilled unless
// OCRV2AccountBillingEnv is on; then the job's usage is reserved under a new
// dispatch ID and stays reserved after a 202. The job ledger later charges it
// on success or releases it on failure or cancellation (SettleOCRV2Job). A
// create that answers 400 or above releases it at once. In free billing mode
// ReserveWithTaskID allocates nothing, so the request runs exactly as it does
// with the switch off.
func UseJobReservation(tool Tool) fiber.Handler {
	return func(c *fiber.Ctx) error {
		identityType, _ := c.Locals(identity.LocalIdentityType).(string)
		identityID, _ := c.Locals(identity.LocalIdentityIDKey).(string)
		if strings.TrimSpace(identityID) == "" {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{"error": "missing identity"})
		}
		if identityType == string(identity.TypeGuest) {
			return runGuestQuota(c, tool, identityID)
		}
		if !OCRV2AccountBillingEnabled() {
			return c.Next()
		}

		pages, images, err := EstimateFromRequest(c, tool)
		if err != nil {
			idempotency.Release(c, nil)
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": err.Error()})
		}

		dispatchID := uuid.NewString()
		reservation, err := Default.ReserveWithTaskID(identityID, tool, pages, images, c.Path(), OCRV2ReservationTaskID(dispatchID))
		if err != nil {
			safeErr := ai.ScrubSecrets(parsers.MaskSensitiveText(err.Error()))
			log.Printf("[BILLING] V2 job reserve failed user=%s tool=%s path=%s err=%s", identityID, tool.Name, c.Path(), safeErr)
			idempotency.Release(c, nil)
			var berr *BillingError
			if errors.As(err, &berr) {
				berr.Tool = tool.Name
				return c.Status(fiber.StatusTooManyRequests).JSON(berr)
			}
			return c.Status(fiber.StatusPaymentRequired).JSON(fiber.Map{
				"code":    ocrV2BillingUnavailableCode,
				"message": ocrV2BillingUnavailableMessage,
			})
		}
		if strings.TrimSpace(reservation.ID) == "" {
			// Free billing mode: nothing was reserved and nothing will settle.
			return c.Next()
		}

		c.Locals(LocalOCRV2DispatchID, dispatchID)
		c.Locals("billing_reservation_id", reservation.ID)
		c.Locals("billing_tool", tool.Name)
		c.Locals("consumed_via_credit", reservation.CreditUnits > 0)

		if err := c.Next(); err != nil {
			releaseOCRV2Reservation(reservation.ID)
			return err
		}
		if c.Response().StatusCode() >= 400 {
			// No job ID reached the client, so the job's result is unreachable
			// even if the worker admitted it; usage is not charged.
			releaseOCRV2Reservation(reservation.ID)
		}
		return nil
	}
}

func releaseOCRV2Reservation(reservationID string) {
	if err := Default.Release(reservationID); err != nil {
		log.Printf("[BILLING] V2 job reservation release failed reservation=%s err=%v", reservationID, err)
	}
}
