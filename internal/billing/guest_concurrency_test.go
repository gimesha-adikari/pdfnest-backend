package billing

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"pdfnest-backend/config"
	"pdfnest-backend/internal/identity"

	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// guestConcurrencyRedis connects to the real Redis named by REDIS_TEST_ADDR
// (and REDIS_TEST_PASSWORD). WATCH/MULTI contention is what these tests
// exercise, so an in-memory stand-in is not used. Every store gets its own key
// prefix and its keys are deleted afterwards.
func guestConcurrencyRedis(t *testing.T) *redis.Client {
	t.Helper()
	addr := strings.TrimSpace(os.Getenv("REDIS_TEST_ADDR"))
	if addr == "" {
		t.Skip("REDIS_TEST_ADDR is unset; real Redis is required for guest concurrency tests")
	}
	rdb := redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: os.Getenv("REDIS_TEST_PASSWORD"),
		PoolSize: 64,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		_ = rdb.Close()
		t.Fatalf("REDIS_TEST_ADDR is set but Redis is unreachable: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

func guestConcurrencyStore(t *testing.T, rdb *redis.Client, limits TierLimits) *GuestQuotaStore {
	t.Helper()
	store := NewGuestQuotaStore(rdb, time.Hour)
	store.prefix = "platen:test:guestconc:" + uuid.NewString() + ":"
	store.limits = limits
	t.Cleanup(func() {
		ctx := context.Background()
		iter := rdb.Scan(ctx, 0, store.prefix+"*", 200).Iterator()
		for iter.Next(ctx) {
			_ = rdb.Del(ctx, iter.Val()).Err()
		}
	})
	return store
}

func setNormalBillingMode(t *testing.T) {
	t.Helper()
	t.Setenv("BILLING_MODE", string(config.BillingModeNormal))
}

var guestConcurrencyTool = Tool{Name: "guest_concurrency_probe", Billable: true, BaseUnits: 1}

type reserveOutcome struct {
	reservation *GuestReservation
	err         error
}

// reserveConcurrently starts n reservations for guestID at the same moment.
func reserveConcurrently(store *GuestQuotaStore, guestID string, n int) []reserveOutcome {
	out := make([]reserveOutcome, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			res, err := store.Reserve(context.Background(), guestID, guestConcurrencyTool, 0, 0, "/probe")
			out[i] = reserveOutcome{reservation: res, err: err}
		}(i)
	}
	close(start)
	wg.Wait()
	return out
}

type outcomeCounts struct {
	ok, limit, txFailed, other int
	otherErrs                  []string
}

func countOutcomes(outcomes []reserveOutcome) outcomeCounts {
	var c outcomeCounts
	for _, o := range outcomes {
		var berr *BillingError
		switch {
		case o.err == nil:
			c.ok++
		case errors.As(o.err, &berr):
			c.limit++
		case errors.Is(o.err, redis.TxFailedErr):
			c.txFailed++
		default:
			c.other++
			c.otherErrs = append(c.otherErrs, o.err.Error())
		}
	}
	return c
}

func pendingFor(t *testing.T, store *GuestQuotaStore, guestID string) guestState {
	t.Helper()
	state, err := store.loadState(context.Background(), store.rdb, guestID)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	return state
}

func TestGuestReserveConcurrentReservationsDoNotFailWithTransactionErrors(t *testing.T) {
	setNormalBillingMode(t)
	rdb := guestConcurrencyRedis(t)
	// The limit admits every request, so all 20 contend to write the same key.
	store := guestConcurrencyStore(t, rdb, TierLimits{Units3H: 20, UnitsDay: 20, UnitsMonth: 20})

	const n = 20
	counts := countOutcomes(reserveConcurrently(store, "guest-a", n))
	t.Logf("N=%d limit=20: ok=%d limit=%d txFailed=%d other=%d", n, counts.ok, counts.limit, counts.txFailed, counts.other)
	if counts.txFailed != 0 || counts.other != 0 {
		t.Fatalf("concurrent reservations failed: txFailed=%d other=%d %v", counts.txFailed, counts.other, counts.otherErrs)
	}
	if counts.ok != n {
		t.Fatalf("ok=%d, want %d", counts.ok, n)
	}
	if got := pendingFor(t, store, "guest-a").Pending3H; got != n {
		t.Fatalf("pending_3h=%d, want %d", got, n)
	}
}

func TestGuestReserveConcurrentReservationsNeverExceedTheLimit(t *testing.T) {
	setNormalBillingMode(t)
	rdb := guestConcurrencyRedis(t)
	store := guestConcurrencyStore(t, rdb, NewGuestQuotaStore(nil, 0).limits)
	limit := store.limits.Units3H

	for round := 0; round < 5; round++ {
		guestID := "guest-limit-" + uuid.NewString()
		counts := countOutcomes(reserveConcurrently(store, guestID, 20))
		if round == 0 {
			t.Logf("N=20 limit=%d: ok=%d limit=%d txFailed=%d other=%d", limit, counts.ok, counts.limit, counts.txFailed, counts.other)
		}
		if counts.ok != limit || counts.limit != 20-limit || counts.txFailed != 0 || counts.other != 0 {
			t.Fatalf("round %d: ok=%d limit=%d txFailed=%d other=%d %v; want exactly %d admitted and %d refused",
				round, counts.ok, counts.limit, counts.txFailed, counts.other, counts.otherErrs, limit, 20-limit)
		}
		if got := pendingFor(t, store, guestID).Pending3H; got != limit {
			t.Fatalf("round %d: pending_3h=%d, want %d", round, got, limit)
		}
	}
}

func TestGuestReserveConcurrentReserveAndReleaseKeepsCountsExact(t *testing.T) {
	setNormalBillingMode(t)
	rdb := guestConcurrencyRedis(t)
	store := guestConcurrencyStore(t, rdb, TierLimits{Units3H: 30, UnitsDay: 30, UnitsMonth: 30})
	const guestID = "guest-mixed"

	initial := countOutcomes(reserveConcurrently(store, guestID, 10))
	if initial.ok != 10 {
		t.Fatalf("setup: ok=%d other=%v", initial.ok, initial.otherErrs)
	}
	var held []string
	{
		// Recreate the held list from the stored reservations.
		iter := rdb.Scan(context.Background(), 0, store.prefix+"res:*", 100).Iterator()
		for iter.Next(context.Background()) {
			held = append(held, strings.TrimPrefix(iter.Val(), store.prefix+"res:"))
		}
		if len(held) != 10 {
			t.Fatalf("setup: %d reservations stored, want 10", len(held))
		}
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	releaseErrs := make([]error, len(held))
	for i, id := range held {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			<-start
			releaseErrs[i] = store.Release(context.Background(), id)
		}(i, id)
		// A duplicate release of the same reservation must stay a no-op.
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			<-start
			_ = store.Release(context.Background(), id)
		}(id)
	}
	reserves := make([]reserveOutcome, 25)
	for i := range reserves {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			res, err := store.Reserve(context.Background(), guestID, guestConcurrencyTool, 0, 0, "/probe")
			reserves[i] = reserveOutcome{reservation: res, err: err}
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range releaseErrs {
		if err != nil {
			t.Fatalf("release %d failed: %v", i, err)
		}
	}
	counts := countOutcomes(reserves)
	t.Logf("10 releases (+10 duplicates) racing 25 reserves, limit 30: ok=%d limit=%d txFailed=%d other=%d", counts.ok, counts.limit, counts.txFailed, counts.other)
	if counts.txFailed != 0 || counts.other != 0 {
		t.Fatalf("reserve failures: txFailed=%d other=%v", counts.txFailed, counts.otherErrs)
	}
	// At most 30 units can ever be pending; 10 held at the start, so at least
	// 20 of the 25 are admitted, and every admitted one is still pending.
	if counts.ok < 20 || counts.ok+counts.limit != 25 {
		t.Fatalf("ok=%d limit=%d", counts.ok, counts.limit)
	}
	state := pendingFor(t, store, guestID)
	if state.Pending3H != counts.ok || state.PendingDay != counts.ok || state.PendingMonth != counts.ok {
		t.Fatalf("pending=%d/%d/%d, want %d", state.Pending3H, state.PendingDay, state.PendingMonth, counts.ok)
	}
	if state.Used3H != 0 {
		t.Fatalf("used_3h=%d, want 0 (nothing committed)", state.Used3H)
	}
	for _, id := range held {
		outcome, err := rdb.Get(context.Background(), store.outcomeKey(id)).Result()
		if err != nil || outcome != "released" {
			t.Fatalf("reservation %s outcome=%q err=%v, want released", id, outcome, err)
		}
	}
}

func TestGuestReserveConcurrentGuestsDoNotInterfere(t *testing.T) {
	setNormalBillingMode(t)
	rdb := guestConcurrencyRedis(t)
	store := guestConcurrencyStore(t, rdb, NewGuestQuotaStore(nil, 0).limits)
	limit := store.limits.Units3H

	const guests, perGuest = 10, 8
	results := make([][]reserveOutcome, guests)
	var wg sync.WaitGroup
	for g := 0; g < guests; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			results[g] = reserveConcurrently(store, "guest-multi-"+string(rune('a'+g)), perGuest)
		}(g)
	}
	wg.Wait()
	for g, outcomes := range results {
		counts := countOutcomes(outcomes)
		if counts.ok != limit || counts.limit != perGuest-limit || counts.txFailed != 0 || counts.other != 0 {
			t.Fatalf("guest %d: ok=%d limit=%d txFailed=%d other=%v", g, counts.ok, counts.limit, counts.txFailed, counts.otherErrs)
		}
		if got := pendingFor(t, store, "guest-multi-"+string(rune('a'+g))).Pending3H; got != limit {
			t.Fatalf("guest %d pending_3h=%d, want %d", g, got, limit)
		}
	}
}

func TestGuestReserveConcurrentFreeModeAllocatesNothing(t *testing.T) {
	t.Setenv("BILLING_MODE", string(config.BillingModeFree))
	rdb := guestConcurrencyRedis(t)
	store := guestConcurrencyStore(t, rdb, NewGuestQuotaStore(nil, 0).limits)

	outcomes := reserveConcurrently(store, "guest-free", 20)
	for i, o := range outcomes {
		if o.err != nil || o.reservation == nil || o.reservation.ID != "" {
			t.Fatalf("free-mode reservation %d = %+v, %v; want an empty reservation", i, o.reservation, o.err)
		}
	}
	keys, err := rdb.Keys(context.Background(), store.prefix+"*").Result()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Fatalf("free mode wrote %d keys", len(keys))
	}
}

// TestGuestQuotaMiddlewareConcurrentRequestsGetLimitResponsesNot503 drives the
// shared guest middleware path: with limit L, exactly L requests are admitted
// and committed, and every other one gets the normal 429 limit response.
func TestGuestQuotaMiddlewareConcurrentRequestsGetLimitResponsesNot503(t *testing.T) {
	setNormalBillingMode(t)
	rdb := guestConcurrencyRedis(t)
	store := guestConcurrencyStore(t, rdb, NewGuestQuotaStore(nil, 0).limits)
	limit := store.limits.Units3H
	previous := GuestQuota
	GuestQuota = store
	t.Cleanup(func() { GuestQuota = previous })

	guestID := "guest-http-" + uuid.NewString()
	app := fiber.New()
	app.Post("/probe", func(c *fiber.Ctx) error {
		c.Locals(identity.LocalIdentityType, string(identity.TypeGuest))
		c.Locals(identity.LocalIdentityIDKey, guestID)
		return c.Next()
	}, UseGuestOnly(guestConcurrencyTool), func(c *fiber.Ctx) error {
		return c.Status(fiber.StatusAccepted).JSON(fiber.Map{"ok": true})
	})

	const n = 20
	statuses := make([]int, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			resp, err := app.Test(httptest.NewRequest(http.MethodPost, "/probe", nil), -1)
			if err != nil {
				statuses[i] = -1
				return
			}
			_ = resp.Body.Close()
			statuses[i] = resp.StatusCode
		}(i)
	}
	close(start)
	wg.Wait()

	byStatus := map[int]int{}
	for _, s := range statuses {
		byStatus[s]++
	}
	t.Logf("N=%d limit=%d statuses=%v", n, limit, byStatus)
	if byStatus[fiber.StatusAccepted] != limit || byStatus[fiber.StatusTooManyRequests] != n-limit {
		t.Fatalf("statuses=%v, want %d×202 and %d×429", byStatus, limit, n-limit)
	}
	// Admitted requests are committed through the identity quota key.
	state := pendingFor(t, store, guestID)
	if state.Used3H != limit || state.Pending3H != 0 {
		t.Fatalf("used_3h=%d pending_3h=%d, want %d and 0", state.Used3H, state.Pending3H, limit)
	}
}
