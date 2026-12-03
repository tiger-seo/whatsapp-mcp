package media

import (
	"os"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

// replace moves only the two journaled objects. The caller closes the handles
// before replaying the durable outcome, including when commit returns an error.
func (j *cacheJournal) replace(op *cacheOperation, row store.MediaCacheEntry, stage *os.File, at time.Time) error {
	if err := j.check(op, row.Key, true); err != nil {
		return err
	}
	if row.State != store.CacheVerified || row.Previous == (store.MediaCacheObject{}) {
		return downloadapi.LocalIO
	}
	name := cacheFinalName(row)
	old, err := j.open(op, name, row.Previous.Evidence)
	if err != nil {
		return err
	}
	if old == nil {
		return downloadapi.LocalIO
	}
	defer old.Close()
	// The old file was verified before admission; recheck it after the transfer
	// so an altered object is never treated as a verified rollback copy.
	budget := cacheJournalBudget{op: op, remaining: store.MaxCachePlaintext}
	if err := budget.verify(old, row.Previous); err != nil {
		return err
	}
	if err := op.ctx.Err(); err != nil {
		return err
	}
	if err := j.files.MoveCacheFile(old, name, private.CacheRollbackName, row.Previous.Evidence); err != nil {
		return err
	}
	if err := op.ctx.Err(); err != nil {
		return err
	}
	if err := j.files.MoveCacheFile(stage, private.CacheStageName, name, row.Object.Evidence); err != nil {
		return err
	}
	next := row
	next.State, next.Object.CachedAt = store.CacheReady, at.UTC().Truncate(time.Microsecond)
	return j.advance(op, row, next)
}
