package ocrv2

import (
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
)

func TestPublicJobErrorMapsPasswordAndConfigurationCodesToFixedMessages(t *testing.T) {
	const leaked = "/srv/secret/input.pdf hunter2"
	cases := []struct {
		code    string
		message string
		status  int
	}{
		{ErrPasswordRequired, "This PDF is password-protected. Unlock it and try again.", fiber.StatusUnprocessableEntity},
		{ErrWrongPassword, "The PDF password was rejected. Check the password and try again.", fiber.StatusUnprocessableEntity},
		{ErrInvalidConfiguration, "Document processing is temporarily unavailable. Please try again later.", fiber.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			for _, profile := range []string{ProfilePDFMarkdownV2, ProfileDocumentExtractionV2} {
				job := &JobStatus{JobID: "123e4567-e89b-12d3-a456-426614174000", Status: "failed", Profile: profile, ErrorCode: tc.code, Error: leaked}
				got := publicJobError(job)
				if got == nil {
					t.Fatalf("expected a public error for %s", tc.code)
				}
				if got.Code != tc.code || got.Message != tc.message {
					t.Fatalf("unexpected public error for %s: %+v", tc.code, got)
				}
				if strings.Contains(got.Message, "hunter2") || strings.Contains(got.Message, "/srv/secret") {
					t.Fatalf("public message echoed worker input: %q", got.Message)
				}
				public := publicJobStatus(job)
				if public.Status != "FAILED" || public.Error == nil || public.Error.Message != tc.message {
					t.Fatalf("public job status did not carry the fixed message: %+v", public)
				}
			}
			workerErr := &WorkerError{Code: tc.code, Message: leaked}
			if status := errorStatus(workerErr); status != tc.status {
				t.Fatalf("errorStatus(%s) = %d, want %d", tc.code, status, tc.status)
			}
			if message := publicMessage(workerErr); message != tc.message {
				t.Fatalf("publicMessage(%s) = %q", tc.code, message)
			}
		})
	}
}

func TestPublicJobErrorKeepsGenericMessageForUnknownCodes(t *testing.T) {
	job := &JobStatus{JobID: "123e4567-e89b-12d3-a456-426614174000", Status: "failed", Profile: ProfilePDFMarkdownV2, ErrorCode: "SOMETHING_NEW", Error: "internal detail /srv/secret"}
	got := publicJobError(job)
	if got == nil || got.Code != "SOMETHING_NEW" || got.Message != "OCR V2 could not process the document." {
		t.Fatalf("unknown code did not fall back to the generic message: %+v", got)
	}
	if status := errorStatus(&WorkerError{Code: "SOMETHING_NEW"}); status != fiber.StatusInternalServerError {
		t.Fatalf("unknown code status changed: %d", status)
	}
}

func TestPublicJobErrorIsOmittedForSucceededJobs(t *testing.T) {
	job := &JobStatus{JobID: "123e4567-e89b-12d3-a456-426614174000", Status: "succeeded", Profile: ProfilePDFMarkdownV2, ErrorCode: ErrPasswordRequired}
	if got := publicJobError(job); got != nil {
		t.Fatalf("succeeded job exposed an error: %+v", got)
	}
}
