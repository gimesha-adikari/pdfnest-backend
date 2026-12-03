package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/gofiber/fiber/v2"

	"pdfnest-backend/internal/storage"
)

// Storage seams, replaced only by tests.
var (
	remoteStorageEnabled = storage.RemoteStorageEnabled
	saveObjectFile       = storage.SaveObjectFile
	deleteObject         = storage.DeleteObject
)

// persistArchive stores the ZIP stream under key. Local development keeps the
// filesystem path; remote (managed) storage stages to a temporary file first,
// which is removed on every path, then uploads through the object store.
func persistArchive(ctx context.Context, key string, stream io.Reader) (int64, string, error) {
	if !remoteStorageEnabled() {
		return storage.SaveLocalStream(ctx, key, stream)
	}
	tmp, err := os.CreateTemp("", "analyzer-upload-*.zip")
	if err != nil {
		return 0, "", fmt.Errorf("stage upload: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	hasher := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(stream, MaxUploadArchiveBytes+1))
	closeErr := tmp.Close()
	if err != nil {
		return 0, "", fmt.Errorf("stage upload: %w", err)
	}
	if closeErr != nil {
		return 0, "", fmt.Errorf("stage upload: %w", closeErr)
	}
	if written > MaxUploadArchiveBytes {
		return 0, "", errArchiveTooLarge
	}
	if err := saveObjectFile(ctx, key, tmpPath, "application/zip"); err != nil {
		return 0, "", err
	}
	return written, hex.EncodeToString(hasher.Sum(nil)), nil
}

var errArchiveTooLarge = fmt.Errorf("archive exceeds the upload limit")

// UploadArchiveResponse returns the canonical storage metadata of the persisted archive.
type UploadArchiveResponse struct {
	StorageKey     string `json:"storageKey"`
	FileName       string `json:"fileName"`
	SHA256         string `json:"sha256"`
	Size           int64  `json:"size"`
	RepositoryName string `json:"repositoryName"`
}

// UploadArchive handles POST /api/v1/analyzer/upload for atomic ZIP and bundled directory uploads.
func (ctrl *Controller) UploadArchive(c *fiber.Ctx) error {
	fileHeader, err := c.FormFile("file")
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(APIError{
			Code:    "UPLOAD_FAILED",
			Message: "No file provided in multipart upload: " + err.Error(),
		})
	}

	// 1. Enforce the archive byte limit (see MaxUploadArchiveBytes)
	if fileHeader.Size > MaxUploadArchiveBytes {
		return c.Status(fiber.StatusRequestEntityTooLarge).JSON(APIError{
			Code:    ErrCodeArchiveTooLarge,
			Message: fmt.Sprintf("ZIP is larger than %d MB.", MaxUploadArchiveMB),
		})
	}

	file, err := fileHeader.Open()
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(APIError{
			Code:    "UPLOAD_FAILED",
			Message: "Failed to open uploaded file: " + err.Error(),
		})
	}
	defer file.Close()

	// 2. Validate ZIP Magic Header (PK\x03\x04)
	magic := make([]byte, 4)
	if _, err := io.ReadFull(file, magic); err != nil || string(magic) != "PK\x03\x04" {
		return c.Status(fiber.StatusBadRequest).JSON(APIError{
			Code:    ErrCodeInvalidArchive,
			Message: "The file is not a valid ZIP archive.",
		})
	}

	// Recombine reader to include magic bytes
	stream := io.MultiReader(bytes.NewReader(magic), file)

	// 3. Build Canonical Storage Key
	cleanName := filepath.Base(fileHeader.Filename)
	cleanName = strings.TrimSpace(cleanName)
	if cleanName == "" || cleanName == "." {
		cleanName = "repository.zip"
	}
	if !strings.HasSuffix(strings.ToLower(cleanName), ".zip") {
		cleanName += ".zip"
	}

	storageKey := storage.NewOwnedKey(ctrl.resolveIdentityID(c), "repository_analyzer", ".zip")

	// 4. Persist to storage backend
	written, sha256Hex, err := persistArchive(c.Context(), storageKey, stream)
	if err != nil {
		if err == errArchiveTooLarge {
			return c.Status(fiber.StatusRequestEntityTooLarge).JSON(APIError{
				Code:    ErrCodeArchiveTooLarge,
				Message: fmt.Sprintf("ZIP is larger than %d MB.", MaxUploadArchiveMB),
			})
		}
		// The cause may name internal configuration; log it, never return it.
		log.Printf("[Analyzer Upload] storage failure: %v", err)
		return c.Status(fiber.StatusServiceUnavailable).JSON(APIError{
			Code:    ErrCodeStorageUnavailable,
			Message: "We couldn't store your upload right now. Please try again in a few minutes.",
		})
	}

	if err := ctrl.service.TrackArchive(c.Context(), storageKey); err != nil {
		_ = deleteObject(c.Context(), storageKey)
		return c.Status(fiber.StatusInternalServerError).JSON(APIError{
			Code:    "UPLOAD_FAILED",
			Message: "Could not store the archive. Please try again.",
		})
	}

	repoName := strings.TrimSuffix(cleanName, ".zip")
	if rName := c.FormValue("repositoryName"); strings.TrimSpace(rName) != "" {
		repoName = strings.TrimSpace(rName)
	}

	return c.Status(fiber.StatusCreated).JSON(UploadArchiveResponse{
		StorageKey:     storageKey,
		FileName:       cleanName,
		SHA256:         sha256Hex,
		Size:           written,
		RepositoryName: repoName,
	})
}
