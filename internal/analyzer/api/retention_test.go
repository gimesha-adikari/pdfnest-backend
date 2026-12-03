package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"pdfnest-backend/config"
	"pdfnest-backend/internal/analyzer/worker"
	"pdfnest-backend/internal/storage"
)

func TestUploadLimitMatchesServerBodyLimit(t *testing.T) {
	require.Equal(t, int64(config.MaxRequestBodyBytes), MaxUploadArchiveBytes)
	require.EqualValues(t, 100, MaxUploadArchiveMB)
}

func TestArchiveRetentionMatchesProgressRetention(t *testing.T) {
	require.Equal(t, 24*time.Hour, ArchiveRetention)
}

func retentionService(t *testing.T) (*Service, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rc.Close() })
	svc := NewService(nil, rc, worker.DefaultQueueName)
	svc.archiveInUseFn = func(context.Context, string, time.Time) (bool, error) { return false, nil }
	return svc, rc
}

func TestSweepDeletesExpiredUnusedArchiveAndKeepsActiveOnes(t *testing.T) {
	svc, rc := retentionService(t)
	ctx := context.Background()
	now := time.Now()
	old := float64(now.Add(-25 * time.Hour).Unix())
	for _, k := range []string{"owned/x/repository_analyzer/old.zip", "owned/x/repository_analyzer/active.zip", "owned/x/repository_analyzer/fresh.zip"} {
		score := old
		if k == "owned/x/repository_analyzer/fresh.zip" {
			score = float64(now.Add(-time.Hour).Unix())
		}
		require.NoError(t, rc.ZAdd(ctx, archiveIndexKey, redis.Z{Score: score, Member: k}).Err())
	}
	svc.archiveInUseFn = func(_ context.Context, k string, _ time.Time) (bool, error) {
		return k == "owned/x/repository_analyzer/active.zip", nil
	}

	var removed []string
	n, err := svc.SweepExpiredArchives(ctx, now, ArchiveRetention, func(_ context.Context, k string) error { removed = append(removed, k); return nil })
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Equal(t, []string{"owned/x/repository_analyzer/old.zip"}, removed)

	// The in-use archive stays tracked with a restarted clock; the fresh one is untouched.
	left, _ := rc.ZCard(ctx, archiveIndexKey).Result()
	require.EqualValues(t, 2, left)
}

func TestSweepRetriesWhenStorageRefusesDeletion(t *testing.T) {
	svc, rc := retentionService(t)
	ctx := context.Background()
	now := time.Now()
	key := "owned/x/repository_analyzer/locked.zip"
	require.NoError(t, rc.ZAdd(ctx, archiveIndexKey, redis.Z{Score: float64(now.Add(-48 * time.Hour).Unix()), Member: key}).Err())
	n, err := svc.SweepExpiredArchives(ctx, now, ArchiveRetention, func(context.Context, string) error { return errors.New("retention lock") })
	require.NoError(t, err)
	require.Equal(t, 0, n)
	// Still tracked, scheduled for a later retry rather than forgotten.
	_, err = rc.ZScore(ctx, archiveIndexKey, key).Result()
	require.NoError(t, err)
	n, _ = svc.SweepExpiredArchives(ctx, now, ArchiveRetention, func(context.Context, string) error { return nil })
	require.Equal(t, 0, n, "retry is deferred by archiveRetryDelay")
	n, _ = svc.SweepExpiredArchives(ctx, now.Add(archiveRetryDelay+time.Minute), ArchiveRetention, func(context.Context, string) error { return nil })
	require.Equal(t, 1, n)
}

func TestSweepPhysicallyRemovesLocalArchive(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("STORAGE_MODE", "local")
	dir := t.TempDir()
	t.Setenv("LOCAL_STORAGE_DIR", dir)
	svc, _ := retentionService(t)
	ctx := context.Background()

	key := storage.NewOwnedKey("guest:abc", "repository_analyzer", ".zip")
	_, _, err := storage.SaveLocalStream(ctx, key, strings.NewReader("PK\x03\x04 test"))
	require.NoError(t, err)
	require.True(t, storage.ObjectExists(ctx, key))
	require.NoError(t, svc.TrackArchive(ctx, key))

	// Within the retention window nothing is deleted.
	n, err := svc.SweepExpiredArchives(ctx, time.Now().Add(time.Hour), ArchiveRetention, storage.DeleteObject)
	require.NoError(t, err)
	require.Equal(t, 0, n)
	require.True(t, storage.ObjectExists(ctx, key))

	// After the window the object is gone from storage and no longer tracked.
	n, err = svc.SweepExpiredArchives(ctx, time.Now().Add(ArchiveRetention+time.Minute), ArchiveRetention, storage.DeleteObject)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.False(t, storage.ObjectExists(ctx, key))
}
