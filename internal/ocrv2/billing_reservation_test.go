package ocrv2

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"pdfnest-backend/config"
	"pdfnest-backend/internal/billing"
	"pdfnest-backend/internal/identity"
	"pdfnest-backend/internal/models"
	"pdfnest-backend/internal/worker"

	"github.com/alicebob/miniredis/v2"
	"github.com/gofiber/fiber/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// fakeV2Worker is an in-memory OCR V2 worker speaking the private job routes
// the backend client calls. Tests move jobs between states directly.
type fakeV2Worker struct {
	mu   sync.Mutex
	jobs map[string]map[string]any
	// submitStatus, when set, admits the job but answers the submit with this
	// status, as when the worker's acknowledgement is lost or uncertain.
	submitStatus int
}

func (w *fakeV2Worker) set(jobID string, fields map[string]any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for key, value := range fields {
		w.jobs[jobID][key] = value
	}
}

func (w *fakeV2Worker) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rw.Header().Set("Content-Type", "application/json")
	path := strings.TrimPrefix(r.URL.Path, "/internal/ocr/v2/jobs")
	switch {
	case r.Method == http.MethodPost && path == "":
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		jobID := uuid.NewString()
		now := time.Now().UTC().Format(time.RFC3339Nano)
		w.jobs[jobID] = map[string]any{"job_id": jobID, "status": "queued", "profile": payload["profile"], "language": payload["language"], "owner_identity": payload["owner_identity"], "request_id": payload["request_id"], "created_at": now, "updated_at": now}
		if w.submitStatus != 0 {
			rw.WriteHeader(w.submitStatus)
			_, _ = rw.Write([]byte(`{"detail":{"code":"ENGINE_UNAVAILABLE","message":"acknowledgement lost"}}`))
			return
		}
		_ = json.NewEncoder(rw).Encode(w.jobs[jobID])
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/cancel"):
		job, ok := w.jobs[strings.TrimSuffix(strings.TrimPrefix(path, "/"), "/cancel")]
		if !ok {
			http.NotFound(rw, r)
			return
		}
		switch job["status"] {
		case "succeeded", "failed", "cancelled":
		default:
			job["status"] = "cancel_requested"
		}
		_ = json.NewEncoder(rw).Encode(job)
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/result"):
		job, ok := w.jobs[strings.TrimSuffix(strings.TrimPrefix(path, "/"), "/result")]
		if !ok || job["result_key"] == nil {
			rw.WriteHeader(http.StatusConflict)
			_, _ = rw.Write([]byte(`{"detail":{"code":"RESULT_NOT_READY","message":"not ready"}}`))
			return
		}
		_, _ = rw.Write([]byte(`{"schema_version":"test","markdown":"# result"}`))
	case r.Method == http.MethodGet:
		job, ok := w.jobs[strings.TrimPrefix(path, "/")]
		if !ok {
			http.NotFound(rw, r)
			return
		}
		_ = json.NewEncoder(rw).Encode(job)
	default:
		http.NotFound(rw, r)
	}
}

type v2BillingEnv struct {
	t      *testing.T
	db     *gorm.DB
	app    *fiber.App
	worker *fakeV2Worker
	userID string
	cookie *http.Cookie
}

// newV2BillingEnv wires the real V2 routes, worker client and durable job
// ledger to an isolated PostgreSQL schema and a fake worker, with the billing
// settlement hook installed exactly as billing.Initialize installs it.
func newV2BillingEnv(t *testing.T, billingMode string, switchOn bool) *v2BillingEnv {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		t.Skip("isolated PostgreSQL via DATABASE_URL is required")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		t.Skip("DATABASE_URL must be a postgres:// URL for schema isolation")
	}
	t.Setenv("BILLING_MODE", billingMode)
	t.Setenv("JWT_SECRET", "v2-billing-test-secret")
	t.Setenv("WORKER_SHARED_SECRET", "v2-billing-worker-secret")
	if switchOn {
		t.Setenv(billing.OCRV2AccountBillingEnv, "true")
	} else {
		t.Setenv(billing.OCRV2AccountBillingEnv, "")
	}

	root, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	schema := "ocrv2_billing_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	previousDB, previousRedis, previousGuestQuota, previousSettle := config.DB, config.Redis, billing.GuestQuota, worker.SettleOCRV2Job
	config.DB, config.Redis = db, rdb
	billing.GuestQuota = billing.NewGuestQuotaStore(rdb, time.Hour)
	worker.SettleOCRV2Job = billing.SettleOCRV2Job
	worker.SetDurabilityStore(&worker.DurabilityStore{DB: db})

	fake := &fakeV2Worker{jobs: map[string]map[string]any{}}
	server := httptest.NewServer(fake)
	t.Cleanup(func() {
		server.Close()
		worker.SetDurabilityStore(nil)
		config.DB, config.Redis, billing.GuestQuota, worker.SettleOCRV2Job = previousDB, previousRedis, previousGuestQuota, previousSettle
		_ = rdb.Close()
		sqlDB, _ := db.DB()
		_ = sqlDB.Close()
		_ = root.Exec("DROP SCHEMA " + schema + " CASCADE").Error
		rootDB, _ := root.DB()
		_ = rootDB.Close()
	})

	userID := uuid.NewString()
	now := time.Now()
	if err := db.Create(&config.User{ID: userID, Email: userID + "@v2-billing.invalid", Role: "user", Status: "active", EmailVerified: true, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&config.Subscription{ID: uuid.NewString(), UserID: userID, PaddleCustomerID: "cus_" + userID, PaddleSubscriptionID: "sub_" + userID, Tier: "free", Status: "active", CurrentPeriodEnd: now.AddDate(1, 0, 0), CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"user_id": userID, "role": "user", "exp": now.Add(time.Hour).Unix()}).SignedString([]byte("v2-billing-test-secret"))
	if err != nil {
		t.Fatal(err)
	}

	service := NewService(NewClientForTest(worker.Client, server.URL, nil))
	service.artifacts = &fakeArtifactStore{}
	service.maxPages = 10
	service.maxBytes = 10 * 1024 * 1024
	app := fiber.New()
	RegisterRoutes(app.Group("/api"), NewController(service), identity.NewStore(rdb, time.Hour))
	return &v2BillingEnv{t: t, db: db, app: app, worker: fake, userID: userID, cookie: &http.Cookie{Name: "auth_token", Value: token}}
}

func (e *v2BillingEnv) do(method, path string, signedIn bool, headers map[string]string) (int, map[string]any) {
	e.t.Helper()
	var request *http.Request
	if method == http.MethodPost {
		body, contentType := multipartPDFWithFields(e.t, map[string]string{"language": "eng", "language_mode": "EXPLICIT", "routing_policy": "AUTO"})
		request = httptest.NewRequest(method, path, body)
		request.Header.Set("Content-Type", contentType)
	} else {
		request = httptest.NewRequest(method, path, nil)
	}
	if signedIn {
		request.AddCookie(e.cookie)
	} else {
		request.Header.Set("X-Platen-Fingerprint", "v2-billing-guest")
		request.Header.Set("User-Agent", "v2-billing-guest")
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response, err := e.app.Test(request, -1)
	if err != nil {
		e.t.Fatal(err)
	}
	defer response.Body.Close()
	var decoded map[string]any
	_ = json.NewDecoder(response.Body).Decode(&decoded)
	return response.StatusCode, decoded
}

const markdownV2Jobs = "/api/v2/ocr/pdf-to-markdown-v2/jobs"

// create submits a signed-in PDF-to-Markdown V2 job and returns its job ID.
func (e *v2BillingEnv) create(headers map[string]string) string {
	e.t.Helper()
	status, body := e.do(http.MethodPost, markdownV2Jobs, true, headers)
	if status != fiber.StatusAccepted {
		e.t.Fatalf("create: status=%d body=%v", status, body)
	}
	jobID, _ := body["job_id"].(string)
	if jobID == "" {
		e.t.Fatalf("create returned no job ID: %v", body)
	}
	return jobID
}

func (e *v2BillingEnv) pollStatus(jobID string) map[string]any {
	e.t.Helper()
	status, body := e.do(http.MethodGet, markdownV2Jobs+"/"+jobID, true, nil)
	if status != fiber.StatusOK {
		e.t.Fatalf("status read: status=%d body=%v", status, body)
	}
	return body
}

func (e *v2BillingEnv) ledger(jobID string) models.WorkerResultOwnership {
	e.t.Helper()
	var row models.WorkerResultOwnership
	if err := e.db.First(&row, "worker_job_id = ?", jobID).Error; err != nil {
		e.t.Fatalf("ledger row for %s: %v", jobID, err)
	}
	return row
}

func (e *v2BillingEnv) reservations() []config.BillingReservation {
	e.t.Helper()
	var rows []config.BillingReservation
	if err := e.db.Where("user_id = ?", e.userID).Order("created_at ASC").Find(&rows).Error; err != nil {
		e.t.Fatal(err)
	}
	return rows
}

type v2Usage struct {
	status    string
	usageLogs int64
	used      int
}

// usage reports the single reservation's state and what was charged.
func (e *v2BillingEnv) usage() v2Usage {
	e.t.Helper()
	rows := e.reservations()
	if len(rows) != 1 {
		e.t.Fatalf("expected exactly one reservation, got %+v", rows)
	}
	var logs int64
	if err := e.db.Model(&config.UsageLog{}).Where("user_id = ?", e.userID).Count(&logs).Error; err != nil {
		e.t.Fatal(err)
	}
	var sub config.Subscription
	if err := e.db.First(&sub, "user_id = ?", e.userID).Error; err != nil {
		e.t.Fatal(err)
	}
	return v2Usage{status: rows[0].Status, usageLogs: logs, used: sub.UsedUnitsMonthly}
}

func (e *v2BillingEnv) requireCharged() {
	e.t.Helper()
	rows := e.reservations()
	got := e.usage()
	if got.status != "committed" || got.usageLogs != 1 || got.used != rows[0].PlanUnits || got.used == 0 {
		e.t.Fatalf("expected exactly one charge of %d units, got %+v", rows[0].PlanUnits, got)
	}
}

func (e *v2BillingEnv) requireReleased() {
	e.t.Helper()
	if got := e.usage(); got.status != "released" || got.usageLogs != 0 || got.used != 0 {
		e.t.Fatalf("expected a released reservation and no charge, got %+v", got)
	}
}

func markdownResultKey(jobID string) string {
	return "jobs/ocr_v2/structured/pdf_markdown_v2/" + jobID + ".json"
}

func TestMarkdownV2CreateTiesReservationToLedgerBeforeDispatch(t *testing.T) {
	e := newV2BillingEnv(t, "normal", true)
	jobID := e.create(map[string]string{"X-Request-ID": "client-request-id"})
	rows := e.reservations()
	if len(rows) != 1 || rows[0].Status != "reserved" || rows[0].ToolName != billing.ConvertPDFToMarkdown.Name {
		t.Fatalf("expected one reserved PDF-to-Markdown reservation, got %+v", rows)
	}
	row := e.ledger(jobID)
	if row.RequestID == "client-request-id" || rows[0].TaskID != billing.OCRV2ReservationTaskID(row.RequestID) {
		t.Fatalf("ledger request %q is not the reservation's dispatch ID (task %q)", row.RequestID, rows[0].TaskID)
	}
	// Non-terminal polls leave it reserved.
	e.worker.set(jobID, map[string]any{"status": "running"})
	e.pollStatus(jobID)
	if got := e.usage(); got.status != "reserved" || got.usageLogs != 0 {
		t.Fatalf("a running job must stay reserved, got %+v", got)
	}
}

func TestMarkdownV2SuccessChargesOnce(t *testing.T) {
	e := newV2BillingEnv(t, "normal", true)
	jobID := e.create(nil)
	e.worker.set(jobID, map[string]any{"status": "succeeded", "result_key": markdownResultKey(jobID)})
	for i := 0; i < 3; i++ {
		e.pollStatus(jobID)
	}
	e.requireCharged()
	if err := worker.RunDurabilityOnce(t.Context(), time.Now().Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.requireCharged()
}

func TestMarkdownV2FailedJobReleases(t *testing.T) {
	for _, code := range []string{ErrPasswordRequired, ErrWrongPassword, ErrStructuredEngineUnavailable} {
		t.Run(code, func(t *testing.T) {
			e := newV2BillingEnv(t, "normal", true)
			jobID := e.create(nil)
			e.worker.set(jobID, map[string]any{"status": "failed", "error_code": code, "error": "worker failure"})
			body := e.pollStatus(jobID)
			if body["status"] != "FAILED" {
				t.Fatalf("expected a failed job, got %v", body)
			}
			e.requireReleased()
			// Re-reading the failed status (the ledger keeps re-polling it) and
			// a late success never charge.
			e.pollStatus(jobID)
			e.worker.set(jobID, map[string]any{"status": "succeeded", "result_key": markdownResultKey(jobID)})
			e.pollStatus(jobID)
			e.requireReleased()
		})
	}
}

func TestMarkdownV2UncertainAcknowledgementReleases(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			e := newV2BillingEnv(t, "normal", true)
			e.worker.submitStatus = status
			code, body := e.do(http.MethodPost, markdownV2Jobs, true, nil)
			if code < 400 {
				t.Fatalf("an unacknowledged dispatch must fail the create, got %d body=%v", code, body)
			}
			// The ledger keeps the dispatch pinned as uncertain, but the client
			// has no job ID, so the reservation is released.
			var row models.WorkerResultOwnership
			if err := e.db.First(&row).Error; err != nil || row.State != "uncertain" {
				t.Fatalf("expected an uncertain ledger dispatch, got %+v (%v)", row, err)
			}
			e.requireReleased()
		})
	}
}

func TestMarkdownV2SwitchOffKeepsTodaysBehaviour(t *testing.T) {
	e := newV2BillingEnv(t, "normal", false)
	jobID := e.create(map[string]string{"X-Request-ID": "client-request-off"})
	if rows := e.reservations(); len(rows) != 0 {
		t.Fatalf("switch off must not reserve, got %+v", rows)
	}
	if row := e.ledger(jobID); row.RequestID != "client-request-off" {
		t.Fatalf("switch off must keep the client request ID, got %q", row.RequestID)
	}
	e.worker.set(jobID, map[string]any{"status": "succeeded", "result_key": markdownResultKey(jobID)})
	e.pollStatus(jobID)
	var logs int64
	if err := e.db.Model(&config.UsageLog{}).Count(&logs).Error; err != nil {
		t.Fatal(err)
	}
	if logs != 0 {
		t.Fatalf("switch off must not charge, got %d usage logs", logs)
	}
}

func TestMarkdownV2FreeModeDoesNotReserve(t *testing.T) {
	e := newV2BillingEnv(t, "free", true)
	jobID := e.create(map[string]string{"X-Request-ID": "client-request-free"})
	if rows := e.reservations(); len(rows) != 0 {
		t.Fatalf("free mode must not reserve, got %+v", rows)
	}
	if row := e.ledger(jobID); row.RequestID != "client-request-free" {
		t.Fatalf("free mode must run exactly as today, got request %q", row.RequestID)
	}
}

func TestMarkdownV2GuestsAreNotReserved(t *testing.T) {
	e := newV2BillingEnv(t, "normal", true)
	status, body := e.do(http.MethodPost, markdownV2Jobs, false, nil)
	if status != fiber.StatusAccepted {
		t.Fatalf("guest create: status=%d body=%v", status, body)
	}
	var count int64
	if err := e.db.Model(&config.BillingReservation{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("guests must not get database reservations, got %d", count)
	}
}

func TestOtherV2RoutesAreNotReservedForSignedInUsers(t *testing.T) {
	e := newV2BillingEnv(t, "normal", true)
	for _, path := range []string{"/api/v2/ocr/document-extraction-v2/jobs", "/api/v2/ocr/markup/highlight/jobs"} {
		status, body := e.do(http.MethodPost, path, true, nil)
		if status >= 500 {
			t.Fatalf("%s: status=%d body=%v", path, status, body)
		}
	}
	if rows := e.reservations(); len(rows) != 0 {
		t.Fatalf("only PDF-to-Markdown V2 may reserve, got %+v", rows)
	}
}

func (e *v2BillingEnv) cancel(jobID string) map[string]any {
	e.t.Helper()
	status, body := e.do(http.MethodDelete, markdownV2Jobs+"/"+jobID, true, nil)
	if status != fiber.StatusOK {
		e.t.Fatalf("cancel: status=%d body=%v", status, body)
	}
	return body
}

func TestMarkdownV2CancelReleases(t *testing.T) {
	for _, start := range []string{"queued", "running"} {
		t.Run(start, func(t *testing.T) {
			e := newV2BillingEnv(t, "normal", true)
			jobID := e.create(nil)
			e.worker.set(jobID, map[string]any{"status": start})
			e.pollStatus(jobID)
			if body := e.cancel(jobID); body["status"] != "CANCELLED" {
				t.Fatalf("expected an accepted cancel, got %v", body)
			}
			e.requireReleased()
			// A repeated cancel, the worker's final cancelled status, and a late
			// success after the cancel are all no-ops.
			e.cancel(jobID)
			e.worker.set(jobID, map[string]any{"status": "cancelled", "error_code": ErrCancelled})
			e.pollStatus(jobID)
			e.requireReleased()
		})
	}
}

func TestMarkdownV2LateSuccessAfterCancelDoesNotCharge(t *testing.T) {
	e := newV2BillingEnv(t, "normal", true)
	jobID := e.create(nil)
	e.cancel(jobID)
	e.requireReleased()
	e.worker.set(jobID, map[string]any{"status": "succeeded", "result_key": markdownResultKey(jobID)})
	e.pollStatus(jobID)
	if err := worker.RunDurabilityOnce(t.Context(), time.Now().Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.requireReleased()
}

func TestMarkdownV2CancelAfterSuccessKeepsCharge(t *testing.T) {
	e := newV2BillingEnv(t, "normal", true)
	jobID := e.create(nil)
	e.worker.set(jobID, map[string]any{"status": "succeeded", "result_key": markdownResultKey(jobID)})
	// No poll recorded the success before the cancel; the cancel's own owned
	// status read records it, and the worker answers the cancel with success.
	if body := e.cancel(jobID); body["status"] != "SUCCEEDED" {
		t.Fatalf("a finished job must report success to the cancel, got %v", body)
	}
	e.requireCharged()
	e.cancel(jobID)
	e.pollStatus(jobID)
	e.requireCharged()
}

func TestMarkdownV2CancelByAnotherUserIsRefused(t *testing.T) {
	e := newV2BillingEnv(t, "normal", true)
	jobID := e.create(nil)
	otherID := uuid.NewString()
	now := time.Now()
	if err := e.db.Create(&config.User{ID: otherID, Email: otherID + "@v2-billing.invalid", Role: "user", Status: "active", EmailVerified: true, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"user_id": otherID, "role": "user", "exp": now.Add(time.Hour).Unix()}).SignedString([]byte("v2-billing-test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodDelete, markdownV2Jobs+"/"+jobID, nil)
	request.AddCookie(&http.Cookie{Name: "auth_token", Value: token})
	response, err := e.app.Test(request, -1)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != fiber.StatusForbidden {
		t.Fatalf("expected a foreign cancel to be forbidden, got %d", response.StatusCode)
	}
	if got := e.usage(); got.status != "reserved" {
		t.Fatalf("a foreign cancel released the reservation: %+v", got)
	}
}

func (e *v2BillingEnv) result(jobID string) (int, map[string]any) {
	e.t.Helper()
	return e.do(http.MethodGet, markdownV2Jobs+"/"+jobID+"/result", true, nil)
}

func TestMarkdownV2CancelledJobResultIsRefused(t *testing.T) {
	cases := []struct {
		name   string
		fields map[string]any
	}{
		{"cancel_requested_with_result", map[string]any{"status": "cancel_requested", "result_key": "set"}},
		{"cancelled_with_result", map[string]any{"status": "cancelled", "result_key": "set"}},
		{"cancel_requested_without_result", map[string]any{"status": "cancel_requested"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newV2BillingEnv(t, "normal", true)
			jobID := e.create(nil)
			e.cancel(jobID)
			if tc.fields["result_key"] != nil {
				tc.fields["result_key"] = markdownResultKey(jobID)
			}
			e.worker.set(jobID, tc.fields)
			status, body := e.result(jobID)
			if status != fiber.StatusGone || body["code"] != ErrJobCancelled {
				t.Fatalf("a cancelled job's result must be refused with 410 %s, got %d %v", ErrJobCancelled, status, body)
			}
			e.requireReleased()
		})
	}
}

func TestMarkdownV2SucceededJobResultIsServed(t *testing.T) {
	e := newV2BillingEnv(t, "normal", true)
	jobID := e.create(nil)
	e.worker.set(jobID, map[string]any{"status": "succeeded", "result_key": markdownResultKey(jobID)})
	status, body := e.result(jobID)
	if status != fiber.StatusOK || body["schema_version"] != "test" {
		t.Fatalf("a succeeded job's result must be served, got %d %v", status, body)
	}
	e.requireCharged()
}

func TestStructuredResultCancelGuardIsLimitedToMarkdownV2(t *testing.T) {
	for _, tc := range []struct {
		profile string
		status  string
		wantErr string
	}{
		{ProfilePDFMarkdownV2, "CANCELLED", ErrJobCancelled},
		{ProfilePDFMarkdownV2, "cancel_requested", ErrJobCancelled},
		{ProfilePDFMarkdownV2, "succeeded", ""},
		// Document extraction V2 is not billed this way; it keeps serving.
		{ProfileDocumentExtractionV2, "cancelled", ""},
		{ProfileDocumentExtractionV2, "cancel_requested", ""},
	} {
		t.Run(tc.profile+"_"+tc.status, func(t *testing.T) {
			async := &fakeAsyncInvoker{job: &JobStatus{JobID: "123e4567-e89b-12d3-a456-426614174000", Status: tc.status, Profile: tc.profile, ResultKey: "jobs/ocr_v2/structured/result.json", OwnerIdentity: "owner"}}
			service := NewService(&fakeInvoker{})
			service.jobs = async
			result, err := service.GetOwnedStructuredResult(t.Context(), async.job.JobID, "owner")
			if tc.wantErr == "" {
				if err != nil || len(result) == 0 {
					t.Fatalf("expected the result to be served, got %v", err)
				}
				return
			}
			if errorCode(err) != tc.wantErr || errorStatus(err) != fiber.StatusGone {
				t.Fatalf("expected %s (410), got %v", tc.wantErr, err)
			}
		})
	}
}
