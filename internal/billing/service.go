package billing

import (
	"context"
	"errors"
	"fmt"
	"log"
	"pdfnest-backend/config"
	"strconv"
	"strings"
	"time"

	"pdfnest-backend/internal/tasks"
	"pdfnest-backend/internal/uploads"

	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
	"github.com/pdfcpu/pdfcpu/pkg/api"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Service struct{}

var Default = NewService()

func NewService() *Service {
	return &Service{}
}

var (
	ErrBillingBlocked             = errors.New("billing quota exceeded")
	ErrBillingMissing             = errors.New("subscription data not found")
	ErrGuestQuotaStoreUnavailable = errors.New("guest quota store not configured")
	ErrReservationKindAmbiguous   = errors.New("asynchronous reservation exists in both billing stores")
)

// ReservationKind identifies the state store that owns an asynchronous
// reservation. Database reservations belong to BillingReservation rows;
// guest reservations belong to the Redis-backed GuestQuotaStore. Keeping the
// kind alongside the task prevents the completion path from guessing which
// finalizer to call from an opaque reservation ID.
type ReservationKind string

const (
	ReservationKindDatabase ReservationKind = "database"
	ReservationKindGuest    ReservationKind = "guest"
)

type AsyncReservation struct {
	ID   string
	Kind ReservationKind
}

type reservationTotals struct {
	Units       int
	PlanUnits   int
	CreditUnits int
}

func (s *Service) Reserve(userID string, tool Tool, pages, images int, requestPath string) (*config.BillingReservation, error) {
	return s.ReserveWithTaskID(userID, tool, pages, images, requestPath, "")
}

// ReserveGuest is the guest billing allocation boundary shared by middleware
// and direct async conversion callers. Free mode returns an empty-ID allocation
// before requiring the Redis-backed billing quota store.
func (s *Service) ReserveGuest(ctx context.Context, guestID string, tool Tool, pages, images int, requestPath string) (*GuestReservation, error) {
	return s.reserveGuest(ctx, guestID, tool, pages, images, requestPath, false)
}

// validateGuestQuotaDependency preserves the normal-mode middleware failure
// order while allowing free mode to proceed without the billing-only store.
func (s *Service) validateGuestQuotaDependency() error {
	mode, err := config.CurrentBillingMode()
	if err != nil {
		return err
	}
	if mode != config.BillingModeFree && GuestQuota == nil {
		return ErrGuestQuotaStoreUnavailable
	}
	return nil
}

func (s *Service) reserveGuest(ctx context.Context, guestID string, tool Tool, pages, images int, requestPath string, async bool) (*GuestReservation, error) {
	if strings.TrimSpace(guestID) == "" {
		return nil, NewBillingError(
			ErrUnknownBilling,
			"Billing error",
			"Unable to process request.",
			"",
			"",
			0,
		)
	}

	mode, err := config.CurrentBillingMode()
	if err != nil {
		return nil, err
	}
	if mode == config.BillingModeFree {
		return &GuestReservation{GuestID: guestID, ToolName: tool.Name}, nil
	}
	if GuestQuota == nil {
		return nil, ErrGuestQuotaStoreUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if async {
		return GuestQuota.ReserveAsync(ctx, guestID, tool, pages, images, requestPath)
	}
	return GuestQuota.Reserve(ctx, guestID, tool, pages, images, requestPath)
}

// ReserveAsync reserves usage in the store appropriate for the identity. A
// non-empty guestQuotaID is supplied only for guest requests; authenticated
// requests continue through the existing PostgreSQL subscription/reservation
// contract. The returned kind must be persisted with the task and passed to
// CommitAsync/ReleaseAsync.
func (s *Service) ReserveAsync(ctx context.Context, userID, guestQuotaID string, tool Tool, pages, images int, requestPath, taskID string) (*AsyncReservation, error) {
	if strings.TrimSpace(guestQuotaID) != "" {
		reservation, err := s.reserveGuest(ctx, guestQuotaID, tool, pages, images, requestPath, true)
		if err != nil {
			return nil, err
		}
		return &AsyncReservation{ID: reservation.ID, Kind: ReservationKindGuest}, nil
	}

	reservation, err := s.ReserveWithTaskID(userID, tool, pages, images, requestPath, taskID)
	if err != nil {
		return nil, err
	}
	return &AsyncReservation{ID: reservation.ID, Kind: ReservationKindDatabase}, nil
}

func (s *Service) CommitAsync(ctx context.Context, reservationID string, kind ReservationKind) error {
	reservationID = strings.TrimSpace(reservationID)
	if reservationID == "" {
		return nil
	}
	if kind == "" {
		resolvedKind, exists, err := s.resolveReservationKind(ctx, reservationID)
		if err != nil {
			return err
		}
		if !exists {
			// Guest finalization treats an absent or expired reservation key as
			// already settled. Database reservations remain persisted after
			// settlement, so an absent match cannot be a normally settled DB row.
			return nil
		}
		kind = resolvedKind
	}

	switch kind {
	case ReservationKindGuest:
		if GuestQuota == nil {
			return errors.New("guest quota store not configured")
		}
		if ctx == nil {
			ctx = context.Background()
		}
		return GuestQuota.Commit(ctx, reservationID)
	case ReservationKindDatabase, "":
		return s.Commit(reservationID)
	default:
		return fmt.Errorf("unknown asynchronous reservation kind %q", kind)
	}
}

func (s *Service) ReleaseAsync(ctx context.Context, reservationID string, kind ReservationKind) error {
	reservationID = strings.TrimSpace(reservationID)
	if reservationID == "" {
		return nil
	}
	if kind == "" {
		resolvedKind, exists, err := s.resolveReservationKind(ctx, reservationID)
		if err != nil {
			return err
		}
		if !exists {
			// Guest finalization treats an absent or expired reservation key as
			// already settled. Database reservations remain persisted after
			// settlement, so an absent match cannot be a normally settled DB row.
			return nil
		}
		kind = resolvedKind
	}

	switch kind {
	case ReservationKindGuest:
		if GuestQuota == nil {
			return errors.New("guest quota store not configured")
		}
		if ctx == nil {
			ctx = context.Background()
		}
		return tasks.WithReservationRelease(ctx, reservationID, func(_ *gorm.DB) error { return GuestQuota.Release(ctx, reservationID) })
	case ReservationKindDatabase, "":
		return s.Release(reservationID)
	default:
		return fmt.Errorf("unknown asynchronous reservation kind %q", kind)
	}
}

// resolveReservationKind handles task metadata written before reservationKind
// was persisted. Both stores must be checked successfully: selecting a store
// while the other is unavailable could settle an ambiguous ID incorrectly.
// The current operating mode and task identity are intentionally irrelevant.
func (s *Service) resolveReservationKind(ctx context.Context, reservationID string) (ReservationKind, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if config.DB == nil {
		return "", false, errors.New("billing database not configured")
	}
	if GuestQuota == nil {
		return "", false, ErrGuestQuotaStoreUnavailable
	}

	var databaseMatches int64
	if err := config.DB.WithContext(ctx).
		Model(&config.BillingReservation{}).
		Where("id = ?", reservationID).
		Count(&databaseMatches).Error; err != nil {
		return "", false, fmt.Errorf("check database reservation ownership: %w", err)
	}
	guestMatches, err := GuestQuota.hasReservation(ctx, reservationID)
	if err != nil {
		return "", false, fmt.Errorf("check guest reservation ownership: %w", err)
	}

	if databaseMatches > 0 && guestMatches {
		return "", false, fmt.Errorf("%w: %s", ErrReservationKindAmbiguous, reservationID)
	}
	if databaseMatches > 0 {
		return ReservationKindDatabase, true, nil
	}
	if guestMatches {
		return ReservationKindGuest, true, nil
	}
	return "", false, nil
}

func (s *Service) ReserveWithTaskID(userID string, tool Tool, pages, images int, requestPath string, taskID string) (*config.BillingReservation, error) {
	mode, err := config.CurrentBillingMode()
	if err != nil {
		return nil, err
	}
	if mode == config.BillingModeFree {
		return &config.BillingReservation{
			UserID:      userID,
			TaskID:      taskID,
			ToolName:    tool.Name,
			PagesCount:  pages,
			ImagesCount: images,
			RequestPath: requestPath,
		}, nil
	}

	now := time.Now()
	units := tool.Units(pages, images)

	var reservation *config.BillingReservation

	err = config.DB.Transaction(func(tx *gorm.DB) error {
		var userRecord config.User
		isRegisteredUser := (tx.Where("id = ?", userID).First(&userRecord).Error == nil)

		var sub config.Subscription
		if isRegisteredUser {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("user_id = ?", userID).
				First(&sub).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					sub = config.Subscription{
						ID:                   uuid.New().String(),
						UserID:               userID,
						PaddleCustomerID:     "free_cust_" + userID,
						PaddleSubscriptionID: "free_sub_" + userID,
						Status:               "active",
						Tier:                 "free",
						CurrentPeriodEnd:     now.AddDate(10, 0, 0),
						CreatedAt:            now,
						UpdatedAt:            now,
					}
					if createErr := tx.Create(&sub).Error; createErr != nil {
						return createErr
					}
				} else {
					return ErrBillingMissing
				}
			}

			syncWindows(&sub, now)
			if err := tx.Save(&sub).Error; err != nil {
				return err
			}
		} else {
			// Guest / Anonymous User (not in users table)
			sub = config.Subscription{
				ID:               uuid.New().String(),
				UserID:           userID,
				Status:           "active",
				Tier:             "free",
				CurrentPeriodEnd: now.AddDate(10, 0, 0),
			}
		}

		var totals reservationTotals
		if isRegisteredUser {
			var err error
			totals, err = activeReservationTotals(tx, userID, now)
			if err != nil {
				return err
			}
		} else {
			totals = reservationTotals{PlanUnits: 0, CreditUnits: 0}
		}

		limits := GetTierLimits(sub.Tier)

		available3H := limits.Units3H - (sub.UsedUnits3h + totals.PlanUnits)
		if available3H < 0 {
			available3H = 0
		}

		availableDaily := limits.UnitsDay - (sub.UsedUnitsDaily + totals.PlanUnits)
		if availableDaily < 0 {
			availableDaily = 0
		}

		availableMonthly := limits.UnitsMonth - (sub.UsedUnitsMonthly + totals.PlanUnits)
		if availableMonthly < 0 {
			availableMonthly = 0
		}

		planUnits := units
		if planUnits > available3H {
			planUnits = available3H
		}
		if planUnits > availableDaily {
			planUnits = availableDaily
		}
		if planUnits > availableMonthly {
			planUnits = availableMonthly
		}

		creditUnits := units - planUnits

		availableCredits := sub.CustomCredits - totals.CreditUnits
		if availableCredits < 0 {
			availableCredits = 0
		}

		log.Print(available3H)

		if creditUnits > availableCredits {
			if availableCredits > 0 {
				return CreditsExhaustedError(units)
			}

			if available3H < units && planUnits == available3H {
				log.Print(available3H)
				return HourlyLimitError(units)
			}
			if availableDaily < units && planUnits == availableDaily {
				return DailyLimitError(units)
			}
			if availableMonthly < units && planUnits == availableMonthly {
				return MonthlyLimitError(units)
			}
			return CreditsExhaustedError(units)
		}

		expiresAt := now.Add(6 * time.Hour)
		if taskID != "" {
			expiresAt = now.Add(30 * time.Minute)
		}

		reservation = &config.BillingReservation{
			ID:          uuid.New().String(),
			UserID:      userID,
			TaskID:      taskID,
			ToolName:    tool.Name,
			PagesCount:  pages,
			ImagesCount: images,
			Units:       units,
			PlanUnits:   planUnits,
			CreditUnits: creditUnits,
			Status:      "reserved",
			RequestPath: requestPath,
			ExpiresAt:   expiresAt,
			CreatedAt:   now,
			UpdatedAt:   now,
		}

		if isRegisteredUser {
			return tx.Create(reservation).Error
		}
		return nil
	})

	return reservation, err
}

func (s *Service) Commit(reservationID string) error {
	if strings.TrimSpace(reservationID) == "" {
		return nil
	}
	return config.DB.Transaction(func(tx *gorm.DB) error { return s.commitTransaction(tx, reservationID, false) })
}

func (s *Service) commitTransaction(tx *gorm.DB, reservationID string, strict bool) error {
	now := time.Now()
	var res config.BillingReservation
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ?", reservationID).
		First(&res).Error; err != nil {
		return err
	}

	if res.Status == "committed" {
		return nil
	}
	if res.Status != "reserved" {
		if strict {
			return errors.New("reservation has no committed outcome")
		}
		return nil
	}

	// Conditional SQL update: only update if status is still 'reserved'
	result := tx.Model(&config.BillingReservation{}).
		Where("id = ? AND status = ?", reservationID, "reserved").
		Updates(map[string]interface{}{
			"status":     "committed",
			"updated_at": now,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return nil
	}

	var sub config.Subscription
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("user_id = ?", res.UserID).
		First(&sub).Error; err != nil {
		return err
	}

	syncWindows(&sub, now)

	sub.UsedUnits3h += res.PlanUnits
	sub.UsedUnitsDaily += res.PlanUnits
	sub.UsedUnitsMonthly += res.PlanUnits

	sub.CustomCredits -= res.CreditUnits
	if sub.CustomCredits < 0 {
		sub.CustomCredits = 0
	}
	sub.UpdatedAt = now

	if err := tx.Save(&sub).Error; err != nil {
		return err
	}

	workCount := res.PagesCount
	if workCount == 0 {
		workCount = res.ImagesCount
	}

	usage := config.UsageLog{
		ID:         uuid.New().String(),
		UserID:     res.UserID,
		ToolName:   res.ToolName,
		IsCredit:   res.CreditUnits > 0,
		PagesCount: workCount,
		CreatedAt:  now,
	}
	return tx.Create(&usage).Error
}

func (s *Service) Release(reservationID string) error {
	if strings.TrimSpace(reservationID) == "" {
		return nil
	}
	return tasks.WithReservationRelease(context.Background(), reservationID, func(tx *gorm.DB) error {
		if tx == nil {
			return errors.New("billing database not configured")
		}
		return releaseTransaction(tx, reservationID)
	})
}

// releaseTransaction releases a reservation that is still reserved. Committed
// or already released reservations are left unchanged.
func releaseTransaction(tx *gorm.DB, reservationID string) error {
	return tx.Model(&config.BillingReservation{}).Where("id = ? AND status = ?", reservationID, "reserved").Updates(map[string]interface{}{"status": "released", "updated_at": time.Now()}).Error
}

func activeReservationTotals(tx *gorm.DB, userID string, now time.Time) (reservationTotals, error) {
	var totals reservationTotals
	err := tx.Model(&config.BillingReservation{}).
		Select(
			"COALESCE(SUM(units), 0) AS units, "+
				"COALESCE(SUM(plan_units), 0) AS plan_units, "+
				"COALESCE(SUM(credit_units), 0) AS credit_units",
		).
		Where("user_id = ? AND status = ? AND (expires_at > ? OR EXISTS (SELECT 1 FROM task_completions tc WHERE tc.reservation_id = CAST(billing_reservations.id AS TEXT) AND tc.state IN ('active', 'publishing')))", userID, "reserved", now).
		Scan(&totals).Error
	return totals, err
}

func syncWindows(sub *config.Subscription, now time.Time) {
	if sub.Tier == "" {
		sub.Tier = "free"
	}

	if (sub.Tier == "pro" || sub.Tier == "plus") && !sub.CurrentPeriodEnd.IsZero() && now.After(sub.CurrentPeriodEnd) {
		sub.Tier = "free"
		sub.Status = "expired"
		sub.UpdateURL = ""
		sub.CancelURL = ""
	}

	if sub.Window3HResetAt.IsZero() || !now.Before(sub.Window3HResetAt) {
		sub.UsedUnits3h = 0
		sub.Window3HResetAt = now.Truncate(3 * time.Hour).Add(3 * time.Hour)
	}

	if sub.WindowDailyResetAt.IsZero() || !now.Before(sub.WindowDailyResetAt) {
		sub.UsedUnitsDaily = 0
		y, m, d := now.Date()
		sub.WindowDailyResetAt = time.Date(y, m, d, 23, 59, 59, 0, now.Location()).Add(time.Second)
	}

	if sub.WindowMonthlyResetAt.IsZero() || !now.Before(sub.WindowMonthlyResetAt) {
		sub.UsedUnitsMonthly = 0
		sub.WindowMonthlyResetAt = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, 1, 0)
	}
}

func CountUploadedPDFPages(c *fiber.Ctx, formField string) int {
	ctx := uploads.FromCtx(c)
	if ctx == nil {
		return 0
	}

	file, ok := ctx.First(formField)
	if !ok || file == nil || file.Path == "" {
		return 0
	}

	pages, err := api.PageCountFile(file.Path)
	if err != nil || pages <= 0 {
		return 0
	}
	return pages
}

func CountUploadedImages(c *fiber.Ctx, formField string) int {
	ctx := uploads.FromCtx(c)
	if ctx == nil {
		return 0
	}
	return len(ctx.All(formField))
}

func CountSelectedPages(selection string) int {
	selection = strings.TrimSpace(selection)
	if selection == "" {
		return 0
	}

	total := 0
	parts := strings.Split(selection, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "-") {
			r := strings.Split(part, "-")
			if len(r) != 2 {
				continue
			}
			start, err1 := strconv.Atoi(strings.TrimSpace(r[0]))
			end, err2 := strconv.Atoi(strings.TrimSpace(r[1]))
			if err1 != nil || err2 != nil || end < start {
				continue
			}
			total += end - start + 1
			continue
		}
		if _, err := strconv.Atoi(part); err == nil {
			total++
		}
	}
	return total
}

func ReserveFromRequest(c *fiber.Ctx, userID string, tool Tool) (*config.BillingReservation, error) {
	pages, images, err := EstimateFromRequest(c, tool)
	if err != nil {
		return nil, err
	}
	return Default.Reserve(userID, tool, pages, images, c.Path())
}

func EstimateFromRequest(c *fiber.Ctx, tool Tool) (pages, images int, err error) {
	if tool.Estimate == nil {
		return 0, 0, nil
	}
	return tool.Estimate(c)
}

func Finalize(reservationID string, success bool) error {
	if success {
		return Default.Commit(reservationID)
	}
	return Default.Release(reservationID)
}
