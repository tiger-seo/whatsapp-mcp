package media

import (
	"errors"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

var errCacheExpired = errors.New("cache entry expired")

func cacheExpired(now, cachedAt time.Time, days int) bool {
	return days > 0 && !now.Before(cachedAt.Add(time.Duration(days)*24*time.Hour))
}

func (s *DownloadService) cacheNow() time.Time {
	if s.options.CacheNow != nil {
		return s.options.CacheNow().UTC()
	}
	return time.Now().UTC()
}

// removeRetained uses the same handle for digest verification and deletion.
// A removal intent is per entry and never occupies the fill work names.
func (j *cacheJournal) removeRetained(op *cacheOperation, row store.MediaCacheEntry, budget *cacheJournalBudget, allowPresent bool) error {
	if err := j.check(op, row.Key, false); err != nil {
		return err
	}
	if row.Digest != cacheKeyDigest(row.Key) || row.Previous != (store.MediaCacheObject{}) ||
		(row.State != store.CacheReady && row.State != store.CacheRemoving) {
		return downloadapi.LocalIO
	}
	name := cacheFinalName(row)
	f, err := j.open(op, name, row.Object.Evidence)
	if err != nil {
		return err
	}
	if f == nil {
		return j.dropAbsent(op, row)
	}
	defer f.Close()
	if !allowPresent {
		return downloadapi.LocalIO
	}
	if err := budget.verify(f, row.Object); err != nil {
		return err
	}
	if row.State == store.CacheReady {
		next := row
		next.State, next.Object.CachedAt = store.CacheRemoving, time.Time{}
		if err := j.advance(op, row, next); err != nil {
			return err
		}
		row = next
	}
	if err := op.ctx.Err(); err != nil {
		return err
	}
	// Removal establishes durability; if it fails or times out, retain the
	// intent and charge. A later pass can verify the object or confirm absence.
	if err := j.files.RemoveCacheFile(f, name, row.Object.Evidence); err != nil {
		return err
	}
	return j.advance(op, row, store.MediaCacheEntry{})
}

func (j *cacheJournal) dropAbsent(op *cacheOperation, row store.MediaCacheEntry) error {
	if err := op.ctx.Err(); err != nil {
		return err
	}
	if err := j.files.SyncCacheDirectory(); err != nil {
		return err
	}
	return j.advance(op, row, store.MediaCacheEntry{})
}
