package billing

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"

	"pdfnest-backend/config"
	"pdfnest-backend/internal/idempotency"
	"pdfnest-backend/internal/identity"

	"github.com/gofiber/fiber/v2"
	"github.com/redis/go-redis/v9"
)

// billedChains is every way a request reaches a shared reservation path.
var billedChains = map[string]struct {
	middleware func(Tool) fiber.Handler
	caller     identity.Type
}{
	"Use signed-in":               {Use, identity.TypeUser},
	"Use guest":                   {Use, identity.TypeGuest},
	"UseGuestOnly guest":          {UseGuestOnly, identity.TypeGuest},
	"UseJobReservation guest":     {UseJobReservation, identity.TypeGuest},
	"UseJobReservation signed-in": {UseJobReservation, identity.TypeUser},
}

const failureTestPassword = "hunter2-not-real"

// internalFailures look like what a database or Redis driver could return.
// logged is a harmless part of the message that must survive masking.
var internalFailures = map[string]struct {
	message, logged string
	leaked          []string
}{
	"connection URL": {
		"failed to connect to postgres://svc:" + failureTestPassword + "@db.internal:5432/billing",
		"db.internal",
		[]string{"postgres", "svc", "db.internal", failureTestPassword},
	},
	"URL without user": {
		"dial redis://:" + failureTestPassword + "@cache.internal:6379",
		"cache.internal",
		[]string{"redis", "cache.internal", failureTestPassword},
	},
	"key value DSN": {
		"cannot parse `host=db.internal user=svc password=" + failureTestPassword + " dbname=billing`",
		"dbname=billing",
		[]string{"host=", "db.internal", failureTestPassword},
	},
	"SQL fragment": {
		`ERROR: INSERT INTO "billing_reservations" violates constraint "billing_pkey" (SQLSTATE 23505)`,
		"SQLSTATE 23505",
		[]string{"INSERT", "billing_reservations", "billing_pkey", "SQLSTATE"},
	},
}

type failingRedis struct{ message string }

func (failingRedis) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) { return next(ctx, network, addr) }
}

func (f failingRedis) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		err := errors.New(f.message)
		cmd.SetErr(err)
		return err
	}
}

func (f failingRedis) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(context.Context, []redis.Cmder) error { return errors.New(f.message) }
}

// billedFixture prepares billing for one caller and returns its identity ID and
// a function that breaks that caller's reservation store.
func billedFixture(t *testing.T, caller identity.Type) (string, func(message string)) {
	t.Helper()
	if caller == identity.TypeUser {
		db, userID := signedInOCRV2(t, "normal", true)
		return userID, func(message string) { failOn(t, db, "create", "billing_reservations", message) }
	}
	t.Setenv("BILLING_MODE", "normal")
	t.Setenv(OCRV2AccountBillingEnv, "")
	mr := ocrV2ReservationRedis(t)
	// Only the guest quota client fails; idempotency keeps a working one.
	return "guest-failure-test", func(message string) {
		client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		client.AddHook(failingRedis{message})
		t.Cleanup(func() { _ = client.Close() })
		GuestQuota = NewGuestQuotaStore(client, GuestQuota.ttl)
	}
}

func billedApp(middleware fiber.Handler, caller identity.Type, identityID string, ran *bool) *fiber.App {
	app := fiber.New()
	app.Post(ocrV2ReservationPath, func(c *fiber.Ctx) error {
		c.Locals(identity.LocalIdentityType, string(caller))
		c.Locals(identity.LocalIdentityIDKey, identityID)
		return c.Next()
	}, idempotency.UseWithReplay(nil, nil), middleware, func(c *fiber.Ctx) error {
		*ran = true
		return accepted(c)
	})
	return app
}

func assertBillingUnavailable(t *testing.T, app *fiber.App, identityID string, ran *bool, leaked []string, logged string) {
	t.Helper()
	log := captureLog(t)
	// The second request proves the key was released: a retained record
	// would answer 409.
	for range 2 {
		status, body := postOCRV2(t, app, "internal-key")
		if status != fiber.StatusServiceUnavailable || body != unavailableBody || *ran {
			t.Fatalf("status=%d ran=%v body=%s", status, *ran, body)
		}
		for _, fragment := range leaked {
			if strings.Contains(body, fragment) {
				t.Fatalf("response leaks %q: %s", fragment, body)
			}
		}
		assertIdempotencyReleased(t, identityID, "internal-key")
	}
	line := log.String()
	if !strings.Contains(line, "[BILLING] reserve failed") || !strings.Contains(line, logged) {
		t.Fatalf("the real error must be logged, got %q", line)
	}
	if strings.Contains(line, failureTestPassword) {
		t.Fatalf("the log contains the password: %q", line)
	}
}

func TestReservationStoreFailuresAreHidden(t *testing.T) {
	for chain, billed := range billedChains {
		for name, failure := range internalFailures {
			t.Run(chain+"/"+name, func(t *testing.T) {
				identityID, breakStore := billedFixture(t, billed.caller)
				breakStore(failure.message)
				ran := false
				app := billedApp(billed.middleware(ConvertPDFToMarkdown), billed.caller, identityID, &ran)
				assertBillingUnavailable(t, app, identityID, &ran, failure.leaked, failure.logged)
			})
		}
	}
}

// An unusable BILLING_MODE fails before any store is touched, and its error
// quotes the configured value.
func TestBillingConfigurationFailuresAreHidden(t *testing.T) {
	for chain, billed := range billedChains {
		t.Run(chain, func(t *testing.T) {
			identityID, _ := billedFixture(t, billed.caller)
			t.Setenv("BILLING_MODE", "postgres://svc:"+failureTestPassword+"@db.internal/billing")
			ran := false
			app := billedApp(billed.middleware(ConvertPDFToMarkdown), billed.caller, identityID, &ran)
			assertBillingUnavailable(t, app, identityID, &ran, []string{"BILLING_MODE", "db.internal", failureTestPassword}, "invalid BILLING_MODE")
		})
	}
}

func TestMissingGuestQuotaStoreIsHidden(t *testing.T) {
	for chain, billed := range billedChains {
		if billed.caller != identity.TypeGuest {
			continue
		}
		t.Run(chain, func(t *testing.T) {
			identityID, _ := billedFixture(t, billed.caller)
			GuestQuota = nil // ocrV2ReservationRedis restores it
			ran := false
			app := billedApp(billed.middleware(ConvertPDFToMarkdown), billed.caller, identityID, &ran)
			assertBillingUnavailable(t, app, identityID, &ran, []string{"guest", "store"}, "guest quota store not configured")
		})
	}
}

func TestReservationLimitResponsesAreUnchanged(t *testing.T) {
	const pages = 1_000_000
	tool := ConvertPDFToMarkdown
	tool.Estimate = func(*fiber.Ctx) (int, int, error) { return pages, 0, nil }
	for chain, billed := range billedChains {
		t.Run(chain, func(t *testing.T) {
			identityID, _ := billedFixture(t, billed.caller)
			ran := false
			status, body := postOCRV2(t, billedApp(billed.middleware(tool), billed.caller, identityID, &ran), "")
			limit := HourlyLimitError(tool.Units(pages, 0))
			limit.Tool = tool.Name
			want, err := json.Marshal(limit)
			if err != nil {
				t.Fatal(err)
			}
			if status != fiber.StatusTooManyRequests || body != string(want) || ran {
				t.Fatalf("status=%d ran=%v\nbody=%s\nwant=%s", status, ran, body, want)
			}
		})
	}
}

func TestFreeModeIgnoresABrokenReservationStore(t *testing.T) {
	for chain, billed := range billedChains {
		t.Run(chain, func(t *testing.T) {
			identityID, breakStore := billedFixture(t, billed.caller)
			breakStore("must not be reached")
			t.Setenv("BILLING_MODE", string(config.BillingModeFree))
			ran := false
			status, body := postOCRV2(t, billedApp(billed.middleware(ConvertPDFToMarkdown), billed.caller, identityID, &ran), "")
			if status != fiber.StatusAccepted || !ran {
				t.Fatalf("status=%d ran=%v body=%s", status, ran, body)
			}
		})
	}
}
