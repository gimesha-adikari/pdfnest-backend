package api

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/redis/go-redis/v9"

	"pdfnest-backend/internal/analyzer/models"
	"pdfnest-backend/internal/storage"
)

// archiveIndexKey is a Redis sorted set of uploaded archive keys scored by the unix time
// their retention clock started. Tracking is independent of sessions so an upload that is
// never turned into a session is still collected.
const archiveIndexKey = "pdfnest:analyzer:archives"

// archiveRetryDelay is how long a failed deletion (for example a provider retention lock)
// waits before the next attempt.
const archiveRetryDelay = time.Hour

// TrackArchive records an uploaded archive for retention-based deletion.
// An existing entry keeps its original start time.
func (s *Service) TrackArchive(ctx context.Context, storageKey string) error {
	return s.redis.ZAddNX(ctx, archiveIndexKey, redis.Z{Score: float64(time.Now().Unix()), Member: storageKey}).Err()
}

// TrackArchives records several archives, ignoring individual failures after the first error is logged.
func (s *Service) TrackArchives(ctx context.Context, storageKeys []string) {
	for _, k := range storageKeys {
		if err := s.TrackArchive(ctx, k); err != nil {
			log.Printf("[Analyzer Retention] could not track archive: %v", err)
		}
	}
}

// SweepExpiredArchives deletes archives whose retention elapsed and that no recently
// active session still uses. It returns how many objects were deleted. Failed deletions
// are retried after archiveRetryDelay; nothing is forgotten until the store confirms.
func (s *Service) SweepExpiredArchives(ctx context.Context, now time.Time, ttl time.Duration, remove func(context.Context, string) error) (int, error) {
	cutoff := now.Add(-ttl)
	keys, err := s.redis.ZRangeByScore(ctx, archiveIndexKey, &redis.ZRangeBy{
		Min: "-inf", Max: fmt.Sprintf("%d", cutoff.Unix()), Count: archiveSweepBatch,
	}).Result()
	if err != nil {
		return 0, err
	}
	deleted := 0
	for _, key := range keys {
		// ZRem is the claim: only one replica proceeds for a key.
		if n, err := s.redis.ZRem(ctx, archiveIndexKey, key).Result(); err != nil || n != 1 {
			continue
		}
		inUse, err := s.archiveInUse(ctx, key, cutoff)
		if err != nil {
			s.requeueArchive(ctx, key, now.Add(archiveRetryDelay-ttl))
			continue
		}
		if inUse {
			// A session used it recently; restart the retention clock.
			s.requeueArchive(ctx, key, now)
			continue
		}
		if err := remove(ctx, key); err != nil {
			log.Printf("[Analyzer Retention] archive deletion deferred: %v", err)
			s.requeueArchive(ctx, key, now.Add(archiveRetryDelay-ttl))
			continue
		}
		deleted++
	}
	return deleted, nil
}

// archiveInUse reports whether a session referencing the archive was active since cutoff.
func (s *Service) archiveInUse(ctx context.Context, key string, cutoff time.Time) (bool, error) {
	if s.archiveInUseFn != nil {
		return s.archiveInUseFn(ctx, key, cutoff)
	}
	var active int64
	err := s.db.WithContext(ctx).Model(&models.AnalyzerSession{}).
		Where("storage_key = ? AND updated_at >= ?", key, cutoff).Count(&active).Error
	return active > 0, err
}

func (s *Service) requeueArchive(ctx context.Context, key string, scoreTime time.Time) {
	_ = s.redis.ZAdd(ctx, archiveIndexKey, redis.Z{Score: float64(scoreTime.Unix()), Member: key}).Err()
}

// StartArchiveSweeper runs SweepExpiredArchives periodically until ctx ends.
func (s *Service) StartArchiveSweeper(ctx context.Context, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if n, err := s.SweepExpiredArchives(ctx, time.Now(), ArchiveRetention, storage.DeleteObject); err != nil {
					log.Printf("[Analyzer Retention] sweep failed: %v", err)
				} else if n > 0 {
					log.Printf("[Analyzer Retention] deleted %d expired archive(s)", n)
				}
			}
		}
	}()
}
