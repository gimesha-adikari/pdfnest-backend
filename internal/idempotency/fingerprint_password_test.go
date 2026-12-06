package idempotency

import (
	"bytes"
	"mime/multipart"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
)

func fingerprintFor(t *testing.T, build func(*multipart.Writer)) string {
	t.Helper()
	app := fiber.New()
	var fingerprint string
	app.Post("/api/conversion/pdf-to-markdown", func(c *fiber.Ctx) error {
		value, err := CalculateFingerprint(c)
		if err != nil {
			return err
		}
		fingerprint = value
		return c.SendStatus(fiber.StatusNoContent)
	})
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	build(writer)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/conversion/pdf-to-markdown", body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusNoContent || fingerprint == "" {
		t.Fatalf("fingerprint request failed: %d", resp.StatusCode)
	}
	return fingerprint
}

func pdfToMarkdownForm(file, lang string, extra map[string]string) func(*multipart.Writer) {
	return func(writer *multipart.Writer) {
		part, _ := writer.CreateFormFile("file", "doc.pdf")
		_, _ = part.Write([]byte(file))
		_ = writer.WriteField("lang", lang)
		for key, value := range extra {
			_ = writer.WriteField(key, value)
		}
	}
}

func TestCalculateFingerprint_IgnoresPasswordFields(t *testing.T) {
	base := fingerprintFor(t, pdfToMarkdownForm("%PDF-1.4 same", "eng", nil))
	for _, extra := range []map[string]string{
		{"password": "first-secret"},
		{"password": "second-secret"},
		{"password": ""},
		{"file_password": "first-secret"},
		{"file_password": "other", "password": "another"},
	} {
		if got := fingerprintFor(t, pdfToMarkdownForm("%PDF-1.4 same", "eng", extra)); got != base {
			t.Fatalf("password fields changed the fingerprint for %v", extra)
		}
	}
}

func TestCalculateFingerprint_PasswordExclusionKeepsOtherDifferences(t *testing.T) {
	base := fingerprintFor(t, pdfToMarkdownForm("%PDF-1.4 same", "eng", map[string]string{"password": "secret"}))
	if fingerprintFor(t, pdfToMarkdownForm("%PDF-1.4 different", "eng", map[string]string{"password": "secret"})) == base {
		t.Fatal("a different file must change the fingerprint")
	}
	if fingerprintFor(t, pdfToMarkdownForm("%PDF-1.4 same", "sin", map[string]string{"password": "secret"})) == base {
		t.Fatal("a different form field must change the fingerprint")
	}
	if fingerprintFor(t, pdfToMarkdownForm("%PDF-1.4 same", "eng", map[string]string{"password": "secret", "embed_images": "true"})) == base {
		t.Fatal("an added form field must change the fingerprint")
	}
}

func TestCalculateFingerprint_JSONBodyStillHashedWhole(t *testing.T) {
	app := fiber.New()
	var fingerprints []string
	app.Post("/json", func(c *fiber.Ctx) error {
		value, err := CalculateFingerprint(c)
		if err != nil {
			return err
		}
		fingerprints = append(fingerprints, value)
		return c.SendStatus(fiber.StatusNoContent)
	})
	for _, body := range []string{`{"a":1,"password":"x"}`, `{"a":1,"password":"y"}`, `{"a":1,"password":"x"}`} {
		req := httptest.NewRequest("POST", "/json", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		if _, err := app.Test(req); err != nil {
			t.Fatal(err)
		}
	}
	if len(fingerprints) != 3 || fingerprints[0] == fingerprints[1] || fingerprints[0] != fingerprints[2] {
		t.Fatalf("JSON fingerprint behaviour changed: %#v", fingerprints)
	}
}
