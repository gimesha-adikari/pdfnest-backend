package billing

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"pdfnest-backend/config"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

type GuestQuotaStore struct {
	rdb    *redis.Client
	ttl    time.Duration
	prefix string
	limits TierLimits
}

type GuestReservation struct {
	ID        string    `json:"id"`
	GuestID   string    `json:"guest_id"`
	ToolName  string    `json:"tool_name"`
	Units     int       `json:"units"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type guestState struct {
	Used3H       int
	UsedDay      int
	UsedMonth    int
	Pending3H    int
	PendingDay   int
	PendingMonth int

	Window3HResetAt      time.Time
	WindowDailyResetAt   time.Time
	WindowMonthlyResetAt time.Time
}

func NewGuestQuotaStore(rdb *redis.Client, ttl time.Duration) *GuestQuotaStore {
	return &GuestQuotaStore{
		rdb:    rdb,
		ttl:    ttl,
		prefix: "platen:guestquota:",
		limits: TierLimits{
			Units3H:    4,
			UnitsDay:   10,
			UnitsMonth: 30,
		},
	}
}

func (s *GuestQuotaStore) stateKey(guestID string) string {
	return s.prefix + "state:" + guestID
}

func (s *GuestQuotaStore) outcomeKey(id string) string { return s.prefix + "outcome:" + id }

func (s *GuestQuotaStore) resKey(reservationID string) string {
	return s.prefix + "res:" + reservationID
}

func (s *GuestQuotaStore) Reserve(ctx context.Context, guestID string, tool Tool, pages, images int, requestPath string) (*GuestReservation, error) {
	return s.reserveWithLimits(ctx, guestID, tool, pages, images, requestPath, s.limits)
}

// ReserveAsync preserves the legacy async guest contract that existed before
// Redis-backed guest middleware: the route used the free-tier 3-hour/day/month
// allowances, but its reservation was only kept in memory. The reservation is
// now durable in Redis without changing those effective limits.
func (s *GuestQuotaStore) ReserveAsync(ctx context.Context, guestID string, tool Tool, pages, images int, requestPath string) (*GuestReservation, error) {
	return s.reserveWithLimits(ctx, guestID, tool, pages, images, requestPath, GetTierLimits("free"))
}

func (s *GuestQuotaStore) reserveWithLimits(ctx context.Context, guestID string, tool Tool, pages, images int, requestPath string, limits TierLimits) (*GuestReservation, error) {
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

	units := tool.Units(pages, images)
	now := time.Now()
	stateKey := s.stateKey(guestID)
	reservationID := uuid.NewString()
	reservation := &GuestReservation{
		ID:        reservationID,
		GuestID:   guestID,
		ToolName:  tool.Name,
		Units:     units,
		CreatedAt: now,
		ExpiresAt: now.Add(6 * time.Hour),
	}

	var limitErr error

	// The check and the write run under WATCH on the guest's state key, so a
	// reservation that raced another write is retried from a fresh read rather
	// than admitted on stale counts. A refused reservation writes nothing.
	err = watchReservation(ctx, s.rdb, []string{stateKey}, func(tx *redis.Tx) error {
		limitErr = nil
		state, err := s.loadState(ctx, tx, guestID)
		if err != nil {
			return err
		}
		s.syncWindows(&state, now)

		available3H := limits.Units3H - (state.Used3H + state.Pending3H)
		availableDay := limits.UnitsDay - (state.UsedDay + state.PendingDay)
		availableMonth := limits.UnitsMonth - (state.UsedMonth + state.PendingMonth)

		if available3H < 0 {
			available3H = 0
		}
		if availableDay < 0 {
			availableDay = 0
		}
		if availableMonth < 0 {
			availableMonth = 0
		}

		state.Pending3H += units
		state.PendingDay += units
		state.PendingMonth += units

		if units > available3H {
			limitErr = HourlyLimitError(units)
			return limitErr
		}
		if units > availableDay {
			limitErr = DailyLimitError(units)
			return limitErr
		}
		if units > availableMonth {
			limitErr = MonthlyLimitError(units)
			return limitErr
		}

		rawRes, _ := json.Marshal(reservation)
		_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			pipe.HSet(ctx, stateKey, state.toMap()...)
			pipe.Expire(ctx, stateKey, s.ttl)
			pipe.Set(ctx, s.resKey(reservationID), rawRes, 6*time.Hour)
			return nil
		})
		return err
	})

	if limitErr != nil {
		return nil, limitErr
	}
	if err != nil {
		return nil, err
	}
	return reservation, nil
}

func (s *GuestQuotaStore) Commit(ctx context.Context, reservationID string) error {
	return s.commit(ctx, reservationID, false)
}

// CommitConfirmed distinguishes an ACK-lost success from a released or expired
// reservation. Receipts have no TTL: an unresolved SQL outbox may retry after
// any process outage, so absence must never be accepted as charge evidence.
func (s *GuestQuotaStore) CommitConfirmed(ctx context.Context, id string) error {
	return s.commit(ctx, id, true)
}

func (s *GuestQuotaStore) commit(ctx context.Context, reservationID string, strict bool) error {
	if strings.TrimSpace(reservationID) == "" {
		return nil
	}
	if s == nil || s.rdb == nil {
		return ErrGuestQuotaStoreUnavailable
	}

	res, err := s.loadReservation(ctx, reservationID)
	if err != nil {
		if errors.Is(err, redis.Nil) {
			if !strict {
				return nil
			}
			outcome, receiptErr := s.rdb.Get(ctx, s.outcomeKey(reservationID)).Result()
			if receiptErr == nil && outcome == "committed" {
				return nil
			}
			return errors.New("guest reservation lacks committed outcome")
		}
		return err
	}

	now := time.Now()
	stateKey := s.stateKey(res.GuestID)
	reservationKey := s.resKey(reservationID)

	return watchReservation(ctx, s.rdb, []string{stateKey, reservationKey, s.outcomeKey(reservationID)}, func(tx *redis.Tx) error {
		// Re-read the reservation inside the watched transaction. A duplicate
		// commit must observe the reservation deletion and become a no-op even
		// when the first commit changed the state key and caused a WATCH retry.
		current, err := s.loadReservationFrom(ctx, tx, reservationID)
		if err != nil {
			if errors.Is(err, redis.Nil) {
				if !strict {
					return nil
				}
				outcome, receiptErr := tx.Get(ctx, s.outcomeKey(reservationID)).Result()
				if receiptErr == nil && outcome == "committed" {
					return nil
				}
				return errors.New("guest reservation lacks committed outcome")
			}
			return err
		}

		state, err := s.loadState(ctx, tx, current.GuestID)
		if err != nil {
			return err
		}
		s.syncWindows(&state, now)

		state.Pending3H -= current.Units
		state.PendingDay -= current.Units
		state.PendingMonth -= current.Units

		if state.Pending3H < 0 {
			state.Pending3H = 0
		}
		if state.PendingDay < 0 {
			state.PendingDay = 0
		}
		if state.PendingMonth < 0 {
			state.PendingMonth = 0
		}

		state.Used3H += current.Units
		state.UsedDay += current.Units
		state.UsedMonth += current.Units

		_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			pipe.HSet(ctx, s.stateKey(current.GuestID), state.toMap()...)
			pipe.Expire(ctx, stateKey, s.ttl)
			pipe.Set(ctx, s.outcomeKey(reservationID), "committed", 0)
			pipe.Del(ctx, reservationKey)
			return nil
		})
		return err
	})
}

func (s *GuestQuotaStore) Release(ctx context.Context, reservationID string) error {
	if strings.TrimSpace(reservationID) == "" {
		return nil
	}
	if s == nil || s.rdb == nil {
		return ErrGuestQuotaStoreUnavailable
	}

	res, err := s.loadReservation(ctx, reservationID)
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil
		}
		return err
	}

	now := time.Now()
	stateKey := s.stateKey(res.GuestID)
	reservationKey := s.resKey(reservationID)

	return watchReservation(ctx, s.rdb, []string{stateKey, reservationKey}, func(tx *redis.Tx) error {
		// As with commit, the reservation existence check is part of the
		// watched transaction so concurrent release/commit calls are exact-once.
		current, err := s.loadReservationFrom(ctx, tx, reservationID)
		if err != nil {
			if errors.Is(err, redis.Nil) {
				return nil
			}
			return err
		}

		state, err := s.loadState(ctx, tx, current.GuestID)
		if err != nil {
			return err
		}
		s.syncWindows(&state, now)

		state.Pending3H -= current.Units
		state.PendingDay -= current.Units
		state.PendingMonth -= current.Units

		if state.Pending3H < 0 {
			state.Pending3H = 0
		}
		if state.PendingDay < 0 {
			state.PendingDay = 0
		}
		if state.PendingMonth < 0 {
			state.PendingMonth = 0
		}

		_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			pipe.HSet(ctx, s.stateKey(current.GuestID), state.toMap()...)
			pipe.Expire(ctx, stateKey, s.ttl)
			pipe.Set(ctx, s.outcomeKey(reservationID), "released", 0)
			pipe.Del(ctx, reservationKey)
			return nil
		})
		return err
	})
}

func (s *GuestQuotaStore) hasReservation(ctx context.Context, reservationID string) (bool, error) {
	if s == nil || s.rdb == nil {
		return false, ErrGuestQuotaStoreUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	exists, err := s.rdb.Exists(ctx, s.resKey(reservationID)).Result()
	if err != nil {
		return false, err
	}
	return exists > 0, nil
}

// Bounds for retrying a guest quota transaction that lost a WATCH race. Every
// lost race means another write to the same guest's keys committed, so the
// attempts only run out under sustained contention on one guest.
const (
	watchMaxAttempts  = 32
	watchBackoffBase  = time.Millisecond
	watchBackoffLimit = 32 * time.Millisecond
)

// watchReservation runs fn as a WATCH/MULTI transaction on keys, retrying when
// a concurrent write invalidated the watch. Between attempts it waits a random
// delay below a doubling cap so that contenders for one guest do not retry in
// lockstep. fn must re-read everything it decides on, as each attempt starts
// from the current stored state.
func watchReservation(ctx context.Context, client *redis.Client, keys []string, fn func(*redis.Tx) error) error {
	var err error
	backoff := watchBackoffBase
	for attempt := 0; attempt < watchMaxAttempts; attempt++ {
		err = client.Watch(ctx, fn, keys...)
		if !errors.Is(err, redis.TxFailedErr) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt == watchMaxAttempts-1 {
			break
		}
		timer := time.NewTimer(rand.N(backoff) + 1)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if backoff < watchBackoffLimit {
			backoff *= 2
		}
	}
	return err
}

func (s *GuestQuotaStore) loadReservation(ctx context.Context, reservationID string) (*GuestReservation, error) {
	return s.loadReservationFrom(ctx, s.rdb, reservationID)
}

func (s *GuestQuotaStore) loadReservationFrom(ctx context.Context, client redis.Cmdable, reservationID string) (*GuestReservation, error) {
	raw, err := client.Get(ctx, s.resKey(reservationID)).Bytes()
	if err != nil {
		return nil, err
	}
	var res GuestReservation
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (s *GuestQuotaStore) loadState(ctx context.Context, tx redis.Cmdable, guestID string) (guestState, error) {
	key := s.stateKey(guestID)
	raw, err := tx.HGetAll(ctx, key).Result()
	if err != nil {
		return guestState{}, err
	}

	state := guestState{
		Window3HResetAt:      time.Now().Truncate(3 * time.Hour).Add(3 * time.Hour),
		WindowDailyResetAt:   nextMidnight(time.Now()),
		WindowMonthlyResetAt: nextMonthStart(time.Now()),
	}

	if len(raw) == 0 {
		return state, nil
	}

	state.Used3H = atoiOrZero(raw["used_3h"])
	state.UsedDay = atoiOrZero(raw["used_day"])
	state.UsedMonth = atoiOrZero(raw["used_month"])
	state.Pending3H = atoiOrZero(raw["pending_3h"])
	state.PendingDay = atoiOrZero(raw["pending_day"])
	state.PendingMonth = atoiOrZero(raw["pending_month"])

	if v := strings.TrimSpace(raw["window_3h_reset_at"]); v != "" {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			state.Window3HResetAt = t
		}
	}
	if v := strings.TrimSpace(raw["window_daily_reset_at"]); v != "" {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			state.WindowDailyResetAt = t
		}
	}
	if v := strings.TrimSpace(raw["window_monthly_reset_at"]); v != "" {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			state.WindowMonthlyResetAt = t
		}
	}

	return state, nil
}

func (s *GuestQuotaStore) syncWindows(state *guestState, now time.Time) {
	if state.Window3HResetAt.IsZero() || !now.Before(state.Window3HResetAt) {
		state.Used3H = 0
		state.Pending3H = 0
		state.Window3HResetAt = now.Truncate(3 * time.Hour).Add(3 * time.Hour)
	}
	if state.WindowDailyResetAt.IsZero() || !now.Before(state.WindowDailyResetAt) {
		state.UsedDay = 0
		state.PendingDay = 0
		state.WindowDailyResetAt = nextMidnight(now)
	}
	if state.WindowMonthlyResetAt.IsZero() || !now.Before(state.WindowMonthlyResetAt) {
		state.UsedMonth = 0
		state.PendingMonth = 0
		state.WindowMonthlyResetAt = nextMonthStart(now)
	}
}

func (s guestState) toMap() []interface{} {
	return []interface{}{
		"used_3h", s.Used3H,
		"used_day", s.UsedDay,
		"used_month", s.UsedMonth,
		"pending_3h", s.Pending3H,
		"pending_day", s.PendingDay,
		"pending_month", s.PendingMonth,
		"window_3h_reset_at", s.Window3HResetAt.Format(time.RFC3339Nano),
		"window_daily_reset_at", s.WindowDailyResetAt.Format(time.RFC3339Nano),
		"window_monthly_reset_at", s.WindowMonthlyResetAt.Format(time.RFC3339Nano),
	}
}

func atoiOrZero(s string) int {
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return v
}

func nextMidnight(now time.Time) time.Time {
	y, m, d := now.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, now.Location()).AddDate(0, 0, 1)
}

func nextMonthStart(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, 1, 0)
}
