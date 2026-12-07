package billing

import (
	"errors"
	"log"
	"strings"

	"pdfnest-backend/internal/analyzer/engine/ai"
	"pdfnest-backend/internal/analyzer/engine/parsers"
	"pdfnest-backend/internal/idempotency"
	"pdfnest-backend/internal/identity"

	"github.com/gofiber/fiber/v2"
)

// A reservation failure that is not a BillingError may carry database, Redis or
// driver detail, so the client gets only this. The code is deliberately not
// BILLING_ERROR, which the frontend treats as a usage limit.
const (
	billingUnavailableCode    = "BILLING_UNAVAILABLE"
	billingUnavailableMessage = "Unable to process request."
)

// reservationFailed answers a request whose usage could not be reserved. A
// BillingError is written for the user and is returned as it is. Any other
// failure is logged with secrets masked and answered with a generic 503; its
// idempotency key is released, because clients retry a 503 with the same key.
// subject says who asked, for the log only.
func reservationFailed(c *fiber.Ctx, tool Tool, subject string, err error) error {
	safeErr := ai.ScrubSecrets(parsers.MaskSensitiveText(err.Error()))
	log.Printf("[BILLING] reserve failed %s tool=%s path=%s err=%s", subject, tool.Name, c.Path(), safeErr)

	var berr *BillingError
	if errors.As(err, &berr) {
		berr.Tool = tool.Name
		return c.Status(fiber.StatusTooManyRequests).JSON(berr)
	}

	idempotency.Release(c, nil)
	return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{
		"code":    billingUnavailableCode,
		"message": billingUnavailableMessage,
	})
}

// The answer to an estimate that failed because a stored source object could
// not be fetched. It stays 400, as every estimate failure was before, because
// storage reports a missing or expired object exactly as it reports an
// unreachable store, and a 503 would invite retries that cannot succeed.
const (
	estimateSourceUnavailableCode    = "ESTIMATE_SOURCE_UNAVAILABLE"
	estimateSourceUnavailableMessage = "The source file could not be read."
)

// estimateFailed answers a request whose usage could not be estimated. An
// estimateInputError is about the request itself and keeps its message and
// 400, as before. Every other failure is logged with secrets masked and never
// echoed: a source-fetch failure gets a generic 400 and any unclassified error
// the generic 503 of reservationFailed. Both release the idempotency key so a
// corrected or later retry with the same key is not refused as a duplicate.
func estimateFailed(c *fiber.Ctx, tool Tool, subject string, err error) error {
	var inputErr *estimateInputError
	if errors.As(err, &inputErr) {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": err.Error()})
	}

	safeErr := ai.ScrubSecrets(parsers.MaskSensitiveText(err.Error()))
	log.Printf("[BILLING] estimate failed %s tool=%s path=%s err=%s", subject, tool.Name, c.Path(), safeErr)
	idempotency.Release(c, nil)

	var sourceErr *estimateSourceError
	if errors.As(err, &sourceErr) {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"code":    estimateSourceUnavailableCode,
			"message": estimateSourceUnavailableMessage,
			"error":   estimateSourceUnavailableMessage,
		})
	}
	return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{
		"code":    billingUnavailableCode,
		"message": billingUnavailableMessage,
	})
}

func Use(tool Tool) fiber.Handler {
	return func(c *fiber.Ctx) error {
		identityType, _ := c.Locals(identity.LocalIdentityType).(string)
		identityID, _ := c.Locals(identity.LocalIdentityIDKey).(string)
		if strings.TrimSpace(identityID) == "" {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"error": "missing identity",
			})
		}

		if identityType == string(identity.TypeGuest) {
			return runGuestQuota(c, tool, identityID)
		}

		pages, images, err := EstimateFromRequest(c, tool)
		if err != nil {
			return estimateFailed(c, tool, "user="+identityID, err)
		}

		reservation, err := Default.Reserve(identityID, tool, pages, images, c.Path())
		if err != nil {
			return reservationFailed(c, tool, "user="+identityID, err)
		}

		c.Locals("billing_reservation_id", reservation.ID)
		c.Locals("billing_tool", tool.Name)
		c.Locals("consumed_via_credit", reservation.CreditUnits > 0)

		err = c.Next()
		if err != nil {
			_ = Default.Release(reservation.ID)
			return err
		}

		if c.Response().StatusCode() >= 400 {
			_ = Default.Release(reservation.ID)
			return nil
		}

		if err := Default.Commit(reservation.ID); err != nil {
			_ = Default.Release(reservation.ID)
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
				"error": "failed to finalize billing",
			})
		}

		return nil
	}
}

// UseGuestOnly applies the existing anonymous quota boundary without changing
// billing behavior for authenticated users. It is intended for products whose
// job ownership and resource limits already support guest identities.
func UseGuestOnly(tool Tool) fiber.Handler {
	return func(c *fiber.Ctx) error {
		identityType, _ := c.Locals(identity.LocalIdentityType).(string)
		identityID, _ := c.Locals(identity.LocalIdentityIDKey).(string)
		if strings.TrimSpace(identityID) == "" {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{"error": "missing identity"})
		}
		if identityType != string(identity.TypeGuest) {
			return c.Next()
		}
		return runGuestQuota(c, tool, identityID)
	}
}

func runGuestQuota(c *fiber.Ctx, tool Tool, identityID string) error {
	if err := Default.validateGuestQuotaDependency(); err != nil {
		return reservationFailed(c, tool, "guest", err)
	}

	pages, images, err := EstimateFromRequest(c, tool)
	if err != nil {
		return estimateFailed(c, tool, "guest", err)
	}

	ctx := identity.RequestContext(c)
	reservation, err := Default.ReserveGuest(ctx, identity.GuestQuotaKey(c, identityID), tool, pages, images, c.Path())
	if err != nil {
		return reservationFailed(c, tool, "guest", err)
	}

	c.Locals("billing_reservation_id", reservation.ID)
	c.Locals("billing_tool", tool.Name)
	c.Locals("billing_kind", "guest")
	if reservation.ID == "" {
		c.Locals("consumed_via_credit", false)
	}

	if err := c.Next(); err != nil {
		_ = GuestQuota.Release(ctx, reservation.ID)
		return err
	}
	if c.Response().StatusCode() >= 400 {
		_ = GuestQuota.Release(ctx, reservation.ID)
		return nil
	}
	if err := GuestQuota.Commit(ctx, reservation.ID); err != nil {
		log.Printf("[BILLING] guest commit failed: %v", err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to finalize guest usage"})
	}
	return nil
}
