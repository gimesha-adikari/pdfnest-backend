package billing

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"pdfnest-backend/config"
	"pdfnest-backend/internal/idempotency"
	"pdfnest-backend/internal/identity"

	"github.com/alicebob/miniredis/v2"
	"github.com/gofiber/fiber/v2"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

const ocrV2ReservationPath = "/api/v2/ocr/pdf-to-markdown-v2/jobs"

// ocrV2ReservationRedis installs an in-memory Redis for idempotency records and
// the guest quota store.
func ocrV2ReservationRedis(t *testing.T) *miniredis.Miniredis {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	previousRedis, previousGuestQuota := config.Redis, GuestQuota
	config.Redis = rdb
	GuestQuota = NewGuestQuotaStore(rdb, time.Hour)
	t.Cleanup(func() {
		config.Redis, GuestQuota = previousRedis, previousGuestQuota
		_ = rdb.Close()
	})
	return mr
}

type ocrV2ReservationCall struct {
	dispatchID string
	ran        bool
}

// ocrV2ReservationApp mirrors the PDF-to-Markdown V2 create chain: identity,
// idempotency, then UseJobReservation in front of a stand-in controller.
func ocrV2ReservationApp(identityType, identityID string, call *ocrV2ReservationCall, handler func(*fiber.Ctx) error) *fiber.App {
	app := fiber.New()
	app.Post(ocrV2ReservationPath, func(c *fiber.Ctx) error {
		c.Locals(identity.LocalIdentityType, identityType)
		c.Locals(identity.LocalIdentityIDKey, identityID)
		return c.Next()
	}, idempotency.UseWithReplay(nil, nil), UseJobReservation(ConvertPDFToMarkdown), func(c *fiber.Ctx) error {
		call.ran = true
		call.dispatchID = OCRV2DispatchID(c)
		return handler(c)
	})
	return app
}

func accepted(c *fiber.Ctx) error {
	return c.Status(fiber.StatusAccepted).JSON(fiber.Map{"job_id": "job-1"})
}

func postOCRV2(t *testing.T, app *fiber.App, idempotencyKey string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, ocrV2ReservationPath, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	resp, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func ocrV2Reservations(t *testing.T, db *gorm.DB, userID string) []config.BillingReservation {
	t.Helper()
	var rows []config.BillingReservation
	if err := db.Where("user_id = ?", userID).Order("created_at ASC").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func signedInOCRV2(t *testing.T, mode string, enabled bool) (*gorm.DB, string) {
	t.Helper()
	t.Setenv("BILLING_MODE", mode)
	if enabled {
		t.Setenv(OCRV2AccountBillingEnv, "true")
	} else {
		t.Setenv(OCRV2AccountBillingEnv, "")
	}
	ocrV2ReservationRedis(t)
	db := ocrV2SettlementDB(t)
	userID, _ := createTestUserAndSub(db)
	return db, userID
}

func TestOCRV2AccountBillingSwitchAcceptsOnlyTrue(t *testing.T) {
	for value, want := range map[string]bool{"": false, "false": false, "1": false, "TRUE": false, "yes": false, "true": true, " true ": true} {
		t.Setenv(OCRV2AccountBillingEnv, value)
		if got := OCRV2AccountBillingEnabled(); got != want {
			t.Fatalf("%s=%q: enabled=%v, want %v", OCRV2AccountBillingEnv, value, got, want)
		}
	}
}

func TestUseJobReservationSwitchOffDoesNotReserve(t *testing.T) {
	db, userID := signedInOCRV2(t, "normal", false)
	call := &ocrV2ReservationCall{}
	status, body := postOCRV2(t, ocrV2ReservationApp(string(identity.TypeUser), userID, call, accepted), "")
	if status != fiber.StatusAccepted || !call.ran {
		t.Fatalf("switch off must pass signed-in users through: status=%d body=%s", status, body)
	}
	if call.dispatchID != "" {
		t.Fatalf("switch off must not assign a dispatch ID, got %q", call.dispatchID)
	}
	if rows := ocrV2Reservations(t, db, userID); len(rows) != 0 {
		t.Fatalf("switch off must not reserve, got %+v", rows)
	}
}

func TestUseJobReservationFreeModeDoesNotReserve(t *testing.T) {
	db, userID := signedInOCRV2(t, "free", true)
	call := &ocrV2ReservationCall{}
	status, body := postOCRV2(t, ocrV2ReservationApp(string(identity.TypeUser), userID, call, accepted), "")
	if status != fiber.StatusAccepted || !call.ran {
		t.Fatalf("free mode must pass signed-in users through: status=%d body=%s", status, body)
	}
	if call.dispatchID != "" {
		t.Fatalf("free mode must not assign a dispatch ID, got %q", call.dispatchID)
	}
	if rows := ocrV2Reservations(t, db, userID); len(rows) != 0 {
		t.Fatalf("free mode must not reserve, got %+v", rows)
	}
}

func TestUseJobReservationReservesAndStaysReservedAfterAccept(t *testing.T) {
	db, userID := signedInOCRV2(t, "normal", true)
	call := &ocrV2ReservationCall{}
	status, body := postOCRV2(t, ocrV2ReservationApp(string(identity.TypeUser), userID, call, accepted), "create-ok")
	if status != fiber.StatusAccepted {
		t.Fatalf("expected 202, got %d body=%s", status, body)
	}
	if call.dispatchID == "" {
		t.Fatal("a billed create must expose its dispatch ID to the controller")
	}
	rows := ocrV2Reservations(t, db, userID)
	if len(rows) != 1 {
		t.Fatalf("expected one reservation, got %+v", rows)
	}
	got := rows[0]
	if got.Status != "reserved" || got.TaskID != OCRV2ReservationTaskID(call.dispatchID) || got.ToolName != ConvertPDFToMarkdown.Name || got.Units == 0 {
		t.Fatalf("expected a reserved V2 reservation tied to the dispatch ID, got %+v", got)
	}
	var sub config.Subscription
	if err := db.First(&sub, "user_id = ?", userID).Error; err != nil {
		t.Fatal(err)
	}
	if sub.UsedUnitsMonthly != 0 {
		t.Fatalf("an accepted create must not charge yet, used=%d", sub.UsedUnitsMonthly)
	}
}

func TestUseJobReservationReleasesWhenCreateFails(t *testing.T) {
	cases := map[string]func(*fiber.Ctx) error{
		"400": func(c *fiber.Ctx) error {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"code": "INVALID_INPUT"})
		},
		"500": func(c *fiber.Ctx) error {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"code": "X"})
		},
		"503": func(c *fiber.Ctx) error { return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{"code": "X"}) },
		"err": func(*fiber.Ctx) error { return errors.New("handler failed") },
	}
	for name, handler := range cases {
		t.Run(name, func(t *testing.T) {
			db, userID := signedInOCRV2(t, "normal", true)
			call := &ocrV2ReservationCall{}
			status, body := postOCRV2(t, ocrV2ReservationApp(string(identity.TypeUser), userID, call, handler), "")
			if status < 400 {
				t.Fatalf("expected a failed create, got %d body=%s", status, body)
			}
			rows := ocrV2Reservations(t, db, userID)
			if len(rows) != 1 || rows[0].Status != "released" {
				t.Fatalf("a failed create must release its reservation, got %+v", rows)
			}
		})
	}
}

func TestUseJobReservationLimitAnswers429AndReleasesIdempotency(t *testing.T) {
	db, userID := signedInOCRV2(t, "normal", true)
	limits := GetTierLimits("free")
	if err := db.Model(&config.Subscription{}).Where("user_id = ?", userID).Updates(map[string]any{"used_units3h": limits.Units3H, "window3_h_reset_at": time.Now().Add(time.Hour), "window_daily_reset_at": time.Now().Add(time.Hour), "window_monthly_reset_at": time.Now().Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	call := &ocrV2ReservationCall{}
	app := ocrV2ReservationApp(string(identity.TypeUser), userID, call, accepted)
	status, body := postOCRV2(t, app, "limit-key")
	if status != fiber.StatusTooManyRequests || call.ran {
		t.Fatalf("expected a 429 before the controller, got %d ran=%v body=%s", status, call.ran, body)
	}
	var berr BillingError
	if err := json.Unmarshal([]byte(body), &berr); err != nil || berr.Code == "" || berr.Tool != ConvertPDFToMarkdown.Name {
		t.Fatalf("expected the classic billing error body, got %s (%v)", body, err)
	}
	if rows := ocrV2Reservations(t, db, userID); len(rows) != 0 {
		t.Fatalf("a rejected create must not leave a reservation, got %+v", rows)
	}
	// The idempotency record was released, so the same key is retried rather
	// than answered "request in progress" (409).
	status, body = postOCRV2(t, app, "limit-key")
	if status != fiber.StatusTooManyRequests {
		t.Fatalf("same-key retry after 429 must be re-evaluated, got %d body=%s", status, body)
	}
}

// ocrV2UnclassifiedBody is everything a client may learn about a reservation
// failure that is not a deliberate billing error.
const ocrV2UnclassifiedBody = `{"code":"BILLING_UNAVAILABLE","message":"Unable to process request."}`

func assertIdempotencyReleased(t *testing.T, userID, key string) {
	t.Helper()
	n, err := config.Redis.Exists(t.Context(), "pdfnest:idempotency:"+userID+":"+key).Result()
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("idempotency record for %q was not released", key)
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return buf
}

// failOn makes every statement of one kind against table fail with message, as
// a database or driver failure would.
func failOn(t *testing.T, db *gorm.DB, kind, table, message string) {
	t.Helper()
	inject := func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			_ = tx.AddError(errors.New(message))
		}
	}
	var err error
	switch kind {
	case "create":
		err = db.Callback().Create().Before("gorm:create").Register("test:fail", inject)
	case "query":
		err = db.Callback().Query().Before("gorm:query").Register("test:fail", inject)
	default:
		t.Fatalf("unknown statement kind %q", kind)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestUseJobReservationDeliberateBillingErrorsAreUnchanged(t *testing.T) {
	limits := GetTierLimits("free")
	units := ConvertPDFToMarkdown.Units(0, 0)
	cases := map[string]struct {
		usage map[string]any
		want  *BillingError
	}{
		"3h limit":            {map[string]any{"used_units3h": limits.Units3H}, HourlyLimitError(units)},
		"daily limit":         {map[string]any{"used_units_daily": limits.UnitsDay}, DailyLimitError(units)},
		"monthly limit":       {map[string]any{"used_units_monthly": limits.UnitsMonth}, MonthlyLimitError(units)},
		"insufficient credit": {map[string]any{"used_units3h": limits.Units3H, "custom_credits": 1}, CreditsExhaustedError(units)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			db, userID := signedInOCRV2(t, "normal", true)
			for _, column := range []string{"window3_h_reset_at", "window_daily_reset_at", "window_monthly_reset_at"} {
				tc.usage[column] = time.Now().Add(time.Hour)
			}
			if err := db.Model(&config.Subscription{}).Where("user_id = ?", userID).Updates(tc.usage).Error; err != nil {
				t.Fatal(err)
			}
			call := &ocrV2ReservationCall{}
			status, body := postOCRV2(t, ocrV2ReservationApp(string(identity.TypeUser), userID, call, accepted), "deliberate-key")
			tc.want.Tool = ConvertPDFToMarkdown.Name
			want, err := json.Marshal(tc.want)
			if err != nil {
				t.Fatal(err)
			}
			if status != fiber.StatusTooManyRequests || body != string(want) || call.ran {
				t.Fatalf("status=%d ran=%v\nbody=%s\nwant=%s", status, call.ran, body, want)
			}
			assertIdempotencyReleased(t, userID, "deliberate-key")
		})
	}
}

func TestUseJobReservationHidesUnclassifiedErrors(t *testing.T) {
	const password = "hunter2-not-real"
	cases := map[string]struct {
		kind, table, message string
		leaked               []string
	}{
		"connection URL": {
			"create", "billing_reservations",
			"failed to connect to postgres://svc:" + password + "@db.internal:5432/billing",
			[]string{"postgres", "svc", "db.internal", password},
		},
		"URL without user": {
			"create", "billing_reservations",
			"dial redis://:" + password + "@cache.internal:6379",
			[]string{"redis", "cache.internal", password},
		},
		"key value DSN": {
			"create", "billing_reservations",
			"cannot parse `host=db.internal user=svc password=" + password + " dbname=billing`",
			[]string{"host=", "db.internal", password},
		},
		"SQL fragment": {
			"create", "billing_reservations",
			`ERROR: INSERT INTO "billing_reservations" violates constraint "billing_pkey" (SQLSTATE 23505)`,
			[]string{"INSERT", "billing_reservations", "billing_pkey", "SQLSTATE"},
		},
		// ReserveWithTaskID turns this one into ErrBillingMissing.
		"subscription lookup": {
			"query", "subscriptions",
			"SELECT * FROM subscriptions failed",
			[]string{"SELECT", "subscription"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			db, userID := signedInOCRV2(t, "normal", true)
			failOn(t, db, tc.kind, tc.table, tc.message)
			logged := captureLog(t)
			call := &ocrV2ReservationCall{}
			app := ocrV2ReservationApp(string(identity.TypeUser), userID, call, accepted)
			status, body := postOCRV2(t, app, "internal-key")
			if status != fiber.StatusPaymentRequired || body != ocrV2UnclassifiedBody || call.ran {
				t.Fatalf("status=%d ran=%v body=%s", status, call.ran, body)
			}
			for _, fragment := range tc.leaked {
				if strings.Contains(body, fragment) {
					t.Fatalf("response leaks %q: %s", fragment, body)
				}
			}
			assertIdempotencyReleased(t, userID, "internal-key")

			line := logged.String()
			if !strings.Contains(line, "V2 job reserve failed") || !strings.Contains(line, "err=") {
				t.Fatalf("the real error must be logged, got %q", line)
			}
			if strings.Contains(line, password) {
				t.Fatalf("the log contains the password: %q", line)
			}
		})
	}
}

func TestUseJobReservationBillingFailureAnswers402AndReleasesIdempotency(t *testing.T) {
	db, userID := signedInOCRV2(t, "normal", true)
	// A storage failure inside the reservation transaction is not a quota
	// error; it keeps classic's 402 but not its error text.
	if err := db.Exec("DROP TABLE task_completions").Error; err != nil {
		t.Fatal(err)
	}
	logged := captureLog(t)
	call := &ocrV2ReservationCall{}
	app := ocrV2ReservationApp(string(identity.TypeUser), userID, call, accepted)
	status, body := postOCRV2(t, app, "failure-key")
	if status != fiber.StatusPaymentRequired || call.ran || body != ocrV2UnclassifiedBody {
		t.Fatalf("expected a generic 402 before the controller, got %d ran=%v body=%s", status, call.ran, body)
	}
	if !strings.Contains(logged.String(), "task_completions") {
		t.Fatalf("the real error must be logged, got %q", logged.String())
	}
	assertIdempotencyReleased(t, userID, "failure-key")
	status, body = postOCRV2(t, app, "failure-key")
	if status != fiber.StatusPaymentRequired {
		t.Fatalf("same-key retry after 402 must be re-evaluated, got %d body=%s", status, body)
	}
}

func TestUseJobReservationGuestsUnchanged(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		name := "switch_off"
		if enabled {
			name = "switch_on"
		}
		t.Run(name, func(t *testing.T) {
			db, userID := signedInOCRV2(t, "normal", enabled)
			guestID := "guest-" + userID
			call := &ocrV2ReservationCall{}
			status, body := postOCRV2(t, ocrV2ReservationApp(string(identity.TypeGuest), guestID, call, accepted), "")
			if status != fiber.StatusAccepted || !call.ran || call.dispatchID != "" {
				t.Fatalf("guest create changed: status=%d ran=%v dispatch=%q body=%s", status, call.ran, call.dispatchID, body)
			}
			var count int64
			if err := db.Model(&config.BillingReservation{}).Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("guests must not get database reservations, got %d", count)
			}
			// The guest quota is still charged when the job is accepted.
			state, err := GuestQuota.loadState(t.Context(), GuestQuota.rdb, guestID)
			if err != nil {
				t.Fatal(err)
			}
			if state.Used3H == 0 || state.Pending3H != 0 {
				t.Fatalf("guest quota must be charged at submission, got %+v", state)
			}
		})
	}
}

func TestUseJobReservationRejectsMissingIdentity(t *testing.T) {
	t.Setenv(OCRV2AccountBillingEnv, "true")
	call := &ocrV2ReservationCall{}
	app := fiber.New()
	app.Post(ocrV2ReservationPath, UseJobReservation(ConvertPDFToMarkdown), func(c *fiber.Ctx) error { call.ran = true; return accepted(c) })
	status, _ := postOCRV2(t, app, "")
	if status != fiber.StatusUnauthorized || call.ran {
		t.Fatalf("expected 401 without identity, got %d ran=%v", status, call.ran)
	}
}
