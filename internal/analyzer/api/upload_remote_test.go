package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gofiber/fiber/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeObjects struct {
	saved     map[string][]byte
	deleted   []string
	stagedTmp []string
	saveErr   error
}

type remoteHarness struct {
	app   *fiber.App
	mr    *miniredis.Miniredis
	store *fakeObjects
}

func newRemoteHarness(t *testing.T, remote bool) *remoteHarness {
	t.Helper()
	mr, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(mr.Close)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rc.Close() })

	store := &fakeObjects{saved: map[string][]byte{}}
	origRemote, origSave, origDelete := remoteStorageEnabled, saveObjectFile, deleteObject
	t.Cleanup(func() { remoteStorageEnabled, saveObjectFile, deleteObject = origRemote, origSave, origDelete })
	remoteStorageEnabled = func() bool { return remote }
	saveObjectFile = func(_ context.Context, key, path, contentType string) error {
		store.stagedTmp = append(store.stagedTmp, path)
		if store.saveErr != nil {
			return store.saveErr
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		assert.Equal(t, "application/zip", contentType)
		store.saved[key] = data
		return nil
	}
	deleteObject = func(_ context.Context, key string) error {
		store.deleted = append(store.deleted, key)
		delete(store.saved, key)
		return nil
	}

	app := fiber.New(fiber.Config{BodyLimit: int(MaxUploadArchiveBytes) + 16<<20})
	RegisterRoutes(app.Group("/api"), NewController(&Service{redis: rc}))
	return &remoteHarness{app: app, mr: mr, store: store}
}

func (h *remoteHarness) upload(t *testing.T, name string, data []byte) (*http.Response, []byte) {
	t.Helper()
	body := new(bytes.Buffer)
	mw := multipart.NewWriter(body)
	part, err := mw.CreateFormFile("file", name)
	require.NoError(t, err)
	_, _ = part.Write(data)
	require.NoError(t, mw.Close())
	req := httptest.NewRequest(http.MethodPost, "/api/v1/analyzer/upload", body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Platen-Fingerprint", "guest-a")
	resp, err := h.app.Test(req, -1)
	require.NoError(t, err)
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp, buf.Bytes()
}

func (h *remoteHarness) tracked() []string {
	m, _ := h.mr.ZMembers(archiveIndexKey)
	return m
}

func TestUploadArchiveRemote_StoresUnderOwnerKeyAndTracks(t *testing.T) {
	t.Setenv("APP_ENV", "staging")
	h := newRemoteHarness(t, true)
	zipData := createValidZipBuffer(t)

	resp, raw := h.upload(t, "app.zip", zipData)
	require.Equal(t, http.StatusCreated, resp.StatusCode, string(raw))
	var out UploadArchiveResponse
	require.NoError(t, json.Unmarshal(raw, &out))

	assert.True(t, strings.HasPrefix(out.StorageKey, "owned/"), out.StorageKey)
	assert.True(t, strings.HasSuffix(out.StorageKey, "/repository_analyzer/"+filepath.Base(out.StorageKey)))
	assert.Equal(t, zipData, h.store.saved[out.StorageKey])
	assert.EqualValues(t, len(zipData), out.Size)
	assert.Equal(t, []string{out.StorageKey}, h.tracked())
	for _, p := range h.store.stagedTmp {
		_, err := os.Stat(p)
		assert.True(t, os.IsNotExist(err), "temp file must be removed: %s", p)
	}
}

func TestUploadArchiveRemote_RejectsNonZipWithoutStoring(t *testing.T) {
	t.Setenv("APP_ENV", "staging")
	h := newRemoteHarness(t, true)
	resp, raw := h.upload(t, "notes.zip", []byte("this is not a zip"))
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Contains(t, string(raw), ErrCodeInvalidArchive)
	assert.Empty(t, h.store.saved)
	assert.Empty(t, h.tracked())
}

func TestUploadArchiveRemote_OversizedRejectedWithExistingCode(t *testing.T) {
	t.Setenv("APP_ENV", "staging")
	h := newRemoteHarness(t, true)
	big := append([]byte("PK\x03\x04"), make([]byte, MaxUploadArchiveBytes)...)
	resp, raw := h.upload(t, "big.zip", big)
	assert.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
	assert.Contains(t, string(raw), ErrCodeArchiveTooLarge)
	assert.Empty(t, h.store.saved)
	assert.Empty(t, h.tracked())
}

func TestUploadArchiveRemote_StoreFailureHidesInternalMessage(t *testing.T) {
	t.Setenv("APP_ENV", "staging")
	h := newRemoteHarness(t, true)
	h.store.saveErr = errors.New("dial tcp 10.0.0.9:9000: secret-endpoint refused")

	resp, raw := h.upload(t, "app.zip", createValidZipBuffer(t))
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Contains(t, string(raw), ErrCodeStorageUnavailable)
	assert.NotContains(t, string(raw), "secret-endpoint")
	assert.NotContains(t, string(raw), "10.0.0.9")
	assert.Empty(t, h.tracked())
	for _, p := range h.store.stagedTmp {
		_, err := os.Stat(p)
		assert.True(t, os.IsNotExist(err), "temp file must be removed after failure")
	}
}

func TestUploadArchiveRemote_DeletesObjectWhenTrackingFails(t *testing.T) {
	t.Setenv("APP_ENV", "staging")
	h := newRemoteHarness(t, true)
	h.mr.SetError("OOM redis down") // every redis command now fails

	resp, raw := h.upload(t, "app.zip", createValidZipBuffer(t))
	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode, string(raw))
	require.Len(t, h.store.deleted, 1)
	assert.Empty(t, h.store.saved, "object must be removed when tracking fails")
}

func TestUploadArchiveLocalMode_UsesFilesystemNotObjectStore(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APP_ENV", "development")
	t.Setenv("STORAGE_MODE", "local")
	t.Setenv("LOCAL_STORAGE_DIR", dir)
	h := newRemoteHarness(t, false)
	zipData := createValidZipBuffer(t)

	resp, raw := h.upload(t, "app.zip", zipData)
	require.Equal(t, http.StatusCreated, resp.StatusCode, string(raw))
	var out UploadArchiveResponse
	require.NoError(t, json.Unmarshal(raw, &out))
	onDisk, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(out.StorageKey)))
	require.NoError(t, err)
	assert.Equal(t, zipData, onDisk)
	assert.Empty(t, h.store.saved, "local mode must not touch the object store")
	assert.Equal(t, []string{out.StorageKey}, h.tracked())
}
