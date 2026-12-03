package worker

import (
	"context"
	"errors"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/acquisition"
)

// ZIP intake failure messages. They are application-owned text; none includes a path,
// entry name or underlying error string.
const (
	msgInvalidArchive    = "The file is not a valid ZIP archive."
	msgUnsafePath        = "The ZIP contains an unsafe file path."
	msgSymlink           = "The ZIP contains symbolic links, which are not permitted."
	msgTooManyFiles      = "The ZIP has more than 25,000 files."
	msgExtractedTooLarge = "The ZIP expands to more than the allowed size."
	msgNothingAnalyzable = "No analyzable source files were found."
)

// failureCodes maps each approved public message to its stable error code.
var failureCodes = map[string]string{
	"Repository exceeds Git acquisition resource limits.": "GIT_RESOURCE_LIMIT",
	"Repository acquisition timed out.":                   "TIMED_OUT",
	"Repository authentication is required.":              "GIT_AUTH_REQUIRED",
	"Could not connect to the repository host.":           "GIT_UNREACHABLE",
	"Repository was not found or is inaccessible.":        "GIT_INVALID_REPOSITORY",
	"Repository host is not permitted.":                   "GIT_HOST_NOT_PERMITTED",
	"Repository URL must use HTTPS.":                      "GIT_URL_NOT_HTTPS",
	"Repository acquisition failed.":                      "ACQUISITION_FAILED",
	"Repository analysis timed out.":                      "TIMED_OUT",
	"Repository analysis was canceled.":                   "CANCELED",
	"Repository analysis service is currently unavailable. No active analyzer workers are running.": "SERVICE_UNAVAILABLE",
	"Analysis task exceeded maximum queue wait timeout (10 minutes).":                               "TIMED_OUT",
	"Analyzer worker processing this repository terminated unexpectedly.":                           "ANALYSIS_FAILED",
	msgInvalidArchive:    "INVALID_ARCHIVE",
	msgUnsafePath:        "UNSAFE_PATH",
	msgSymlink:           "SYMLINK_NOT_PERMITTED",
	msgTooManyFiles:      "TOO_MANY_FILES",
	msgExtractedTooLarge: "EXTRACTED_TOO_LARGE",
	msgNothingAnalyzable: "NOTHING_ANALYZABLE",
}

// FailureCodeForMessage returns the stable error code for an approved public message;
// anything else is the last-resort ANALYSIS_FAILED.
func FailureCodeForMessage(message string) string {
	if code, ok := failureCodes[message]; ok {
		return code
	}
	return "ANALYSIS_FAILED"
}

// NothingAnalyzableMessage is the public message for a repository with no analyzable files.
func NothingAnalyzableMessage() string { return msgNothingAnalyzable }

// PublicFailureMessage selects only application-owned text. Error strings,
// including output wrapped with a trusted sentinel, are never public messages.
// In particular, quota-like stderr is not evidence of a resource-limit failure.
func PublicFailureMessage(err error) string {
	switch {
	case errors.Is(err, acquisition.ErrGitResourceLimit):
		return "Repository exceeds Git acquisition resource limits."
	case errors.Is(err, acquisition.ErrGitTimeout):
		return "Repository acquisition timed out."
	case errors.Is(err, acquisition.ErrGitAuthRequired):
		return "Repository authentication is required."
	case errors.Is(err, acquisition.ErrGitUnreachable):
		return "Could not connect to the repository host."
	case errors.Is(err, acquisition.ErrGitInvalidRepository):
		return "Repository was not found or is inaccessible."
	case errors.Is(err, acquisition.ErrSSRFBlocked):
		return "Repository host is not permitted."
	case errors.Is(err, acquisition.ErrUnsupportedGitProtocol):
		return "Repository URL must use HTTPS."
	case errors.Is(err, acquisition.ErrGitAcquisitionFailed), errors.Is(err, acquisition.ErrGitCloneFailed):
		return "Repository acquisition failed."
	case errors.Is(err, acquisition.ErrInvalidArchive):
		return msgInvalidArchive
	case errors.Is(err, engine.ErrZipSlipDetected), errors.Is(err, acquisition.ErrSandboxEscape):
		return msgUnsafePath
	case errors.Is(err, acquisition.ErrArchiveSymlinkRejected):
		return msgSymlink
	case errors.Is(err, acquisition.ErrMaxFileCountExceeded):
		return msgTooManyFiles
	case errors.Is(err, acquisition.ErrMaxExtractedSizeExceeded), errors.Is(err, engine.ErrDecompressionRatioExceeded):
		return msgExtractedTooLarge
	case errors.Is(err, acquisition.ErrNothingAnalyzable):
		return msgNothingAnalyzable
	case errors.Is(err, context.DeadlineExceeded):
		return "Repository analysis timed out."
	case errors.Is(err, context.Canceled):
		return "Repository analysis was canceled."
	default:
		return "Repository analysis failed."
	}
}

// SafeStoredFailureMessage is a closed vocabulary, not a diagnostic parser.
// Old records have no typed error provenance: preserve only exact approved
// messages, otherwise use a generic failure without guessing a classification.
func SafeStoredFailureMessage(message string) string {
	if _, ok := failureCodes[message]; ok {
		return message
	}
	return "Repository analysis failed."
}

// PublicTaskProgress applies at writes and reads, including legacy Redis data.
// Keep terminal status/identity/timestamps, but never publish diagnostic stages
// or an embedded result from a failed execution.
func PublicTaskProgress(progress TaskProgress) TaskProgress {
	if progress.Status == StatusFailed {
		progress.StageMessage = "Analysis failed"
		progress.ErrorMessage = SafeStoredFailureMessage(progress.ErrorMessage)
		progress.Result = nil
	} else if progress.ErrorMessage != "" {
		progress.ErrorMessage = SafeStoredFailureMessage(progress.ErrorMessage)
	}
	return progress
}
