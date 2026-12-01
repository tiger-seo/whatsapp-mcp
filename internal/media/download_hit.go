package media

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

func matchesCachedPlaintext(meta store.MediaMeta, obj store.MediaCacheObject) bool {
	return bytes.Equal(meta.FileSHA256, obj.Hash[:]) && (meta.FileLength == nil || *meta.FileLength == obj.Bytes)
}

// inspectReady distinguishes a verified hit, a verified stale object, and
// confirmed absence. A present object that fails verification is never a miss.
func (s *DownloadService) inspectReady(op *cacheOperation, row store.MediaCacheEntry, meta store.MediaMeta) (path string, absent bool, err error) {
	if row.Digest != cacheKeyDigest(row.Key) || (row.State != store.CacheReady && row.State != store.CacheRemoving) {
		return "", false, downloadapi.LocalIO
	}
	expired := func() bool { return cacheExpired(s.cacheNow(), row.Object.CachedAt, s.options.RetentionDays) }
	if row.State == store.CacheRemoving || expired() {
		return "", false, errCacheExpired
	}
	if len(meta.FileSHA256) != len(row.Object.Hash) {
		return "", false, downloadapi.InvalidMediaInfo
	}
	name := cacheFinalName(row)
	f, err := s.journal.files.OpenCacheFile(name, row.Object.Evidence, false)
	if errors.Is(err, os.ErrNotExist) && row.Previous == (store.MediaCacheObject{}) {
		return "", true, op.ctx.Err()
	}
	if err != nil {
		return "", false, errors.Join(cacheDiskError(err), err)
	}
	defer f.Close()
	budget := cacheJournalBudget{op: op, remaining: store.MaxCachePlaintext}
	if err := budget.verify(f, row.Object); err != nil {
		return "", false, err
	}
	if !matchesCachedPlaintext(meta, row.Object) {
		if expired() {
			return "", false, errCacheExpired
		}
		return "", false, nil
	}
	key := row.Key
	view, current, err := s.options.Store.MediaInfo(op.ctx, key.ChatJID, key.MessageID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "", false, downloadapi.MessageNotFound
	case errors.Is(err, store.ErrNotMedia):
		return "", false, downloadapi.MediaChanged
	case err != nil:
		return "", false, cacheDiskError(err)
	case view.ChatJID != key.ChatJID || view.MediaType != key.MediaType || !matchesCachedPlaintext(current, row.Object):
		return "", false, downloadapi.MediaChanged
	}
	if err := op.ctx.Err(); err != nil {
		return "", false, err
	}
	if info, err := f.Stat(); err != nil || info.Size() != row.Object.Bytes {
		return "", false, errors.Join(downloadapi.VerificationFailed, err)
	}
	if err := op.ctx.Err(); err != nil {
		return "", false, err
	}
	if err := s.journal.files.CheckCacheFile(f, name, row.Object.Evidence); err != nil {
		return "", false, errors.Join(cacheDiskError(err), err)
	}
	if err := op.ctx.Err(); err != nil {
		return "", false, err
	}
	if expired() {
		return "", false, errCacheExpired
	}
	return filepath.Join(s.path, name), false, nil
}

func (s *DownloadService) forgetAbsent(op *cacheOperation, row store.MediaCacheEntry) error {
	if err := s.journal.check(op, row.Key, true); err != nil {
		return err
	}
	if err := s.journal.dropAbsent(op, row); err != nil {
		return errors.Join(cacheDiskError(err), err)
	}
	return nil
}
