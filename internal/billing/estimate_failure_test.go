package billing

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
)

const estimateSourceBody = `{"code":"ESTIMATE_SOURCE_UNAVAILABLE","error":"The source file could not be read.","message":"The source file could not be read."}`

// estimateFailures extends the shared internal failures with text shaped like
// a local path and a storage key, which an estimator can also carry.
func estimateFailures() map[string]struct {
	message, logged string
	leaked          []string
} {
	failures := map[string]struct {
		message, logged string
		leaked          []string
	}{
		"local path": {
			"open /srv/platen/storage/uploads/u-123/secret-report.pdf: permission denied",
			"permission denied",
			[]string{"/srv/platen", "secret-report.pdf", "open "},
		},
	}
	for name, failure := range internalFailures {
		failures[name] = failure
	}
	return failures
}

func estimatingTool(estimate Estimator) Tool {
	return Tool{Name: "estimate_probe", Billable: true, BaseUnits: 1, Estimate: estimate}
}

func failingEstimate(err error) Estimator {
	return func(*fiber.Ctx) (int, int, error) { return 0, 0, err }
}

func postEstimate(t *testing.T, app *fiber.App, key, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, ocrV2ReservationPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// assertHiddenEstimateFailure posts twice with one idempotency key: both must
// get wantBody, which proves the key was released (a retained record answers
// 409), and neither the body nor the log may carry the secret.
func assertHiddenEstimateFailure(t *testing.T, app *fiber.App, identityID string, ran *bool, wantStatus int, wantBody string, leaked []string, logged string) {
	t.Helper()
	log := captureLog(t)
	for range 2 {
		status, body := postEstimate(t, app, "estimate-key", "{}")
		if status != wantStatus || body != wantBody || *ran {
			t.Fatalf("status=%d ran=%v body=%s; want %d %s", status, *ran, body, wantStatus, wantBody)
		}
		for _, fragment := range leaked {
			if strings.Contains(body, fragment) {
				t.Fatalf("response leaks %q: %s", fragment, body)
			}
		}
		assertIdempotencyReleased(t, identityID, "estimate-key")
	}
	line := log.String()
	if !strings.Contains(line, "[BILLING] estimate failed") || !strings.Contains(line, logged) {
		t.Fatalf("the real error must be logged, got %q", line)
	}
	if strings.Contains(line, failureTestPassword) {
		t.Fatalf("the log contains the password: %q", line)
	}
}

func TestEstimateInternalFailuresAreHidden(t *testing.T) {
	for chain, billed := range billedChains {
		for name, failure := range estimateFailures() {
			t.Run(chain+"/"+name, func(t *testing.T) {
				identityID, _ := billedFixture(t, billed.caller)
				ran := false
				tool := estimatingTool(failingEstimate(errors.New(failure.message)))
				app := billedApp(billed.middleware(tool), billed.caller, identityID, &ran)
				assertHiddenEstimateFailure(t, app, identityID, &ran, fiber.StatusServiceUnavailable, unavailableBody, failure.leaked, failure.logged)
			})
		}
	}
}

// A file the estimator could not open is an internal failure, not a bad PDF.
func TestEstimatePathErrorIsHidden(t *testing.T) {
	for chain, billed := range billedChains {
		t.Run(chain, func(t *testing.T) {
			identityID, _ := billedFixture(t, billed.caller)
			ran := false
			pathErr := &fs.PathError{Op: "open", Path: "/var/lib/platen/tmp/billing-123.pdf", Err: fs.ErrPermission}
			app := billedApp(billed.middleware(estimatingTool(failingEstimate(pathErr))), billed.caller, identityID, &ran)
			assertHiddenEstimateFailure(t, app, identityID, &ran, fiber.StatusServiceUnavailable, unavailableBody, []string{"/var/lib/platen", "billing-123"}, "permission denied")
		})
	}
}

func TestEstimateSourceFailuresAreHidden(t *testing.T) {
	for chain, billed := range billedChains {
		for name, failure := range estimateFailures() {
			t.Run(chain+"/"+name, func(t *testing.T) {
				identityID, _ := billedFixture(t, billed.caller)
				ran := false
				sourceErr := &estimateSourceError{fmt.Errorf("failed to fetch file for billing estimate: %w", errors.New(failure.message))}
				app := billedApp(billed.middleware(estimatingTool(failingEstimate(sourceErr))), billed.caller, identityID, &ran)
				assertHiddenEstimateFailure(t, app, identityID, &ran, fiber.StatusBadRequest, estimateSourceBody, append(failure.leaked, "billing estimate"), failure.logged)
			})
		}
	}
}

func TestEstimateInputErrorsAreUnchanged(t *testing.T) {
	const message = "invalid character 'x' looking for beginning of value"
	for chain, billed := range billedChains {
		t.Run(chain, func(t *testing.T) {
			identityID, _ := billedFixture(t, billed.caller)
			ran := false
			tool := estimatingTool(failingEstimate(&estimateInputError{errors.New(message)}))
			app := billedApp(billed.middleware(tool), billed.caller, identityID, &ran)
			status, body := postEstimate(t, app, "", "{}")
			want, _ := json.Marshal(fiber.Map{"error": message})
			if status != fiber.StatusBadRequest || body != string(want) || ran {
				t.Fatalf("status=%d ran=%v body=%s; want 400 %s", status, ran, body, want)
			}
		})
	}
}

// The source-tracker estimator used by /api/edit/compile, end to end against
// local storage: request mistakes keep their message, a missing object does not
// echo its key.
func TestSourceTrackerEstimateClassification(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APP_ENV", "")
	t.Setenv("STORAGE_MODE", "local")
	t.Setenv("LOCAL_STORAGE_DIR", dir)
	if err := os.MkdirAll(filepath.Join(dir, "estimates"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "estimates", "not-a-pdf.pdf"), []byte("plain text, not a PDF"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := PDFEditCompile

	for chain, billed := range billedChains {
		t.Run(chain, func(t *testing.T) {
			identityID, _ := billedFixture(t, billed.caller)
			ran := false
			app := billedApp(billed.middleware(tool), billed.caller, identityID, &ran)

			// Malformed JSON: the decoder's message, as before.
			status, body := postEstimate(t, app, "", "{not json")
			var decoded map[string]any
			wantMsg := json.Unmarshal([]byte("{not json"), &decoded).Error()
			if want, _ := json.Marshal(fiber.Map{"error": wantMsg}); status != fiber.StatusBadRequest || body != string(want) {
				t.Fatalf("malformed JSON: status=%d body=%s; want 400 %s", status, body, want)
			}

			// A stored object that is not a PDF: pdfcpu's message, as before.
			status, body = postEstimate(t, app, "", `{"source_tracker":"estimates/not-a-pdf.pdf"}`)
			if status != fiber.StatusBadRequest || !strings.HasPrefix(body, `{"error":"`) || strings.Contains(body, dir) || strings.Contains(body, "ESTIMATE_SOURCE") {
				t.Fatalf("unreadable PDF: status=%d body=%s", status, body)
			}

			// A missing object: generic 400, the key and storage detail stay in the log.
			log := captureLog(t)
			status, body = postEstimate(t, app, "missing-key", `{"source_tracker":"estimates/private-missing-object.pdf"}`)
			if status != fiber.StatusBadRequest || body != estimateSourceBody || ran {
				t.Fatalf("missing object: status=%d ran=%v body=%s", status, ran, body)
			}
			assertIdempotencyReleased(t, identityID, "missing-key")
			if !strings.Contains(log.String(), "private-missing-object") {
				t.Fatalf("the storage error must be logged, got %q", log.String())
			}
		})
	}
}

func TestOCRMarkupEstimateInputErrorKeepsMessage(t *testing.T) {
	app := fiber.New()
	app.Post("/", func(c *fiber.Ctx) error {
		_, _, err := EstimateOCRMarkupPDF("boxes")(c)
		var inputErr *estimateInputError
		if !errors.As(err, &inputErr) {
			return c.SendString(fmt.Sprintf("not an input error: %T %v", err, err))
		}
		return c.SendString("input error")
	})
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("mode=ocr&boxes=%5Bnot-json"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	if string(raw) != "input error" {
		t.Fatalf("got %q", raw)
	}
}
