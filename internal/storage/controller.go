package storage

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
)

type Controller struct {
	uploadGrantKey []byte
	now            func() time.Time
}

func NewController() *Controller {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		key = nil // Issuance and verification fail closed without signing authority.
	}
	return &Controller{uploadGrantKey: key, now: time.Now}
}

type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

const maxLocalOCRUploadBytes = 100 * 1024 * 1024

// OnAnalyzerArchivesPresigned, when set, is told the owned object keys that were just
// authorised for the Repository Analyzer so their retention clock starts at issue time.
var OnAnalyzerArchivesPresigned func(ctx context.Context, keys []string)

func (ctrl *Controller) PresignUploads(c *fiber.Ctx) error {
	var req PresignRequest
	if err := c.BodyParser(&req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(APIError{
			Code:    "INVALID_R2_PRESIGN_REQUEST",
			Message: "Invalid presign request body: " + err.Error(),
		})
	}

	if len(req.Files) == 0 {
		return c.Status(fiber.StatusBadRequest).JSON(APIError{
			Code:    "MISSING_FILES",
			Message: "No files provided for presigning.",
		})
	}

	owner, _ := c.Locals("user_id").(string)
	var err error
	req, err = prepareOwnedUploads(req, owner)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(APIError{Code: "INVALID_UPLOAD_SCOPE", Message: err.Error()})
	}
	// Preserve the existing owner-scoped object-key contract while routing only
	// local-development searchable-PDF image uploads through the filesystem
	// adapter shared with the Worker. Managed environments always select R2.
	if localOCRUploadsEnabled() && req.Purpose == "image_to_text_pdf" {
		items := make([]PresignItem, 0, len(req.Files))
		for _, file := range req.Files {
			mediaType := canonicalLocalOCRMediaType(file.Type)
			if file.Size <= 0 || file.Size > maxLocalOCRUploadBytes || mediaType == "" {
				return c.Status(fiber.StatusBadRequest).JSON(APIError{
					Code:    "INVALID_LOCAL_OCR_UPLOAD",
					Message: "Local searchable-PDF uploads require JPG, PNG, or WebP images up to 100 MiB each.",
				})
			}
			grant, err := ctrl.issueLocalOCRGrant(owner, file.Key, file.Size, mediaType)
			if err != nil {
				return c.Status(fiber.StatusServiceUnavailable).JSON(APIError{Code: "LOCAL_UPLOAD_UNAVAILABLE", Message: "Local upload authorization is unavailable."})
			}
			query := url.Values{}
			query.Set("grant", grant)
			items = append(items, PresignItem{
				Name:            file.Name,
				Size:            file.Size,
				Type:            mediaType,
				Key:             file.Key,
				UploadURL:       strings.TrimRight(c.BaseURL(), "/") + "/api/storage/local-ocr-image?" + query.Encode(),
				Method:          "PUT",
				Headers:         map[string]string{"Content-Type": mediaType},
				WithCredentials: true,
			})
		}
		return c.JSON(PresignResponse{Files: items})
	}
	// Analyzer archives use the authenticated Backend multipart route in local
	// filesystem mode. Do not initialize the remote adapter here: stale R2
	// environment variables must never turn a local upload into a provider PUT.
	if req.Purpose == "repository_analyzer" && !RemoteStorageEnabled() {
		return c.Status(fiber.StatusConflict).JSON(APIError{
			Code:    "LOCAL_ANALYZER_DIRECT_UPLOAD_REQUIRED",
			Message: "Local storage mode requires the Backend analyzer upload route.",
		})
	}
	// This route creates remote presigned destinations. In filesystem mode,
	// only the explicit local OCR grant above is supported; other local upload
	// flows must use their authenticated local handler or fail closed. In
	// particular, a generic Studio request must not initialize R2 merely because
	// stale provider configuration is present in a developer's environment.
	if !RemoteStorageEnabled() {
		return c.Status(fiber.StatusConflict).JSON(APIError{
			Code:    "LOCAL_UPLOAD_UNSUPPORTED_IN_FILESYSTEM_MODE",
			Message: "This upload purpose is not supported by the local filesystem presign route.",
		})
	}

	store, err := Default()
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(APIError{
			Code:    "R2_NOT_CONFIGURED",
			Message: err.Error(),
		})
	}

	resp, err := store.PresignUploads(context.Background(), req, 15*time.Minute)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(APIError{
			Code:    "R2_PRESIGN_FAILED",
			Message: err.Error(),
		})
	}

	if req.Purpose == "repository_analyzer" && OnAnalyzerArchivesPresigned != nil {
		keys := make([]string, 0, len(resp.Files))
		for _, f := range resp.Files {
			keys = append(keys, f.Key)
		}
		OnAnalyzerArchivesPresigned(c.Context(), keys)
	}
	return c.JSON(resp)
}

func (ctrl *Controller) UploadLocalOCRImage(c *fiber.Ctx) error {
	if !localOCRUploadsEnabled() {
		return c.SendStatus(fiber.StatusNotFound)
	}
	owner, _ := c.Locals("user_id").(string)
	grant, err := ctrl.verifyLocalOCRGrant(c.Query("grant"), owner)
	if err != nil {
		return c.Status(fiber.StatusForbidden).JSON(APIError{Code: "UPLOAD_NOT_OWNED", Message: "Upload is not authorized."})
	}

	expectedSize := grant.Size
	contentLength := int64(c.Context().Request.Header.ContentLength())
	if contentLength != expectedSize {
		return c.Status(fiber.StatusRequestEntityTooLarge).JSON(APIError{Code: "INVALID_LOCAL_UPLOAD_SIZE", Message: "Upload size does not match its authorized size."})
	}
	if canonicalLocalOCRMediaType(c.Get(fiber.HeaderContentType)) != grant.MediaType {
		return c.Status(fiber.StatusUnsupportedMediaType).JSON(APIError{Code: "INVALID_LOCAL_OCR_MEDIA_TYPE", Message: "Only JPG, PNG, or WebP images are accepted."})
	}
	body := c.Body()
	if int64(len(body)) != expectedSize {
		return c.Status(fiber.StatusBadRequest).JSON(APIError{Code: "LOCAL_UPLOAD_LENGTH_MISMATCH", Message: "Upload body length did not match its authorized size."})
	}
	if err := validateLocalOCRImage(body, grant.MediaType); err != nil {
		return c.Status(fiber.StatusUnsupportedMediaType).JSON(APIError{Code: "INVALID_LOCAL_OCR_IMAGE", Message: "Upload must contain a valid supported image within the image dimension limits."})
	}
	// Recheck expiry after bounded decoding, immediately before consuming the grant.
	if _, err := ctrl.verifyLocalOCRGrant(c.Query("grant"), owner); err != nil {
		return c.Status(fiber.StatusForbidden).JSON(APIError{Code: "UPLOAD_NOT_OWNED", Message: "Upload is not authorized."})
	}
	if err := publishLocalOCRImage(grant, body, ctrl.now); err != nil {
		if errors.Is(err, errLocalOCRGrantExpired) {
			return c.Status(fiber.StatusForbidden).JSON(APIError{Code: "UPLOAD_NOT_OWNED", Message: "Upload is not authorized."})
		}
		if errors.Is(err, errLocalOCRGrantUsed) {
			return c.Status(fiber.StatusConflict).JSON(APIError{Code: "LOCAL_UPLOAD_ALREADY_USED", Message: "This upload authorization has already been used. Request a new upload."})
		}
		return c.Status(fiber.StatusInternalServerError).JSON(APIError{Code: "LOCAL_UPLOAD_FAILED", Message: "Could not persist the local searchable-PDF input."})
	}
	return c.SendStatus(fiber.StatusNoContent)
}
