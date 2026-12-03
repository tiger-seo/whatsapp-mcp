package media

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

type DownloadStore interface {
	cacheJournalStore
	MediaInfo(context.Context, string, string) (store.MessageView, store.MediaMeta, error)
	ListMediaCache(context.Context, store.MediaCacheCursor) ([]store.MediaCacheListRow, error)
}

type DownloadOptions struct {
	Enabled       bool
	RetentionDays int
	DataDir       string
	Store         DownloadStore
	Port          downloadapi.Port
	Log           *slog.Logger
	// CacheNow controls cache timestamps and age, not I/O deadlines.
	CacheNow func() time.Time
	// SweepNow controls maintenance cadence, not I/O deadlines or cache age.
	SweepNow func() time.Time
}

type DownloadService struct {
	options DownloadOptions
	path    string
	root    *private.CacheRoot
	rootErr error
	journal cacheJournal
	stop    context.CancelFunc
	done    chan struct{}
}

// OpenDownloads runs startup recovery before the caller starts serving tools.
// It must run under the app lock. An unsafe cache does not disable other tools.
func OpenDownloads(ctx context.Context, opts DownloadOptions) *DownloadService {
	s := &DownloadService{options: opts, path: filepath.Join(opts.DataDir, "downloads")}
	if !filepath.IsAbs(s.path) || opts.Store == nil {
		s.rootErr = downloadapi.LocalIO
		return s
	}
	if opts.Enabled {
		if err := private.MkdirAll(s.path); err != nil {
			s.rootErr = err
			if opts.Log != nil {
				opts.Log.Warn("download cache directory refused", "event", "download_cache_recovery_failed")
			}
			return s
		}
	}
	s.root, s.rootErr = private.OpenCacheRoot(s.path)
	if s.rootErr != nil {
		// A missing directory with downloads off has nothing to clean; any other
		// refusal stops fills and age cleanup, so the operator must hear of it.
		// Ask about the directory itself: the open refuses linked ancestors with
		// another error even when the directory does not exist.
		if _, err := os.Lstat(s.path); !errors.Is(err, fs.ErrNotExist) && opts.Log != nil {
			opts.Log.Warn("download cache directory refused", "event", "download_cache_recovery_failed")
		}
		return s
	}
	s.journal.db, s.journal.files = opts.Store, s.root
	if err := s.journal.recoverStartup(ctx); err != nil && opts.Log != nil {
		opts.Log.Warn("download cache recovery failed", "event", "download_cache_recovery_failed")
	}
	s.startSweep(ctx)
	return s
}

func (s *DownloadService) Close() error {
	if s.stop != nil {
		s.stop()
		<-s.done
	}
	if s.root != nil {
		return s.root.Close()
	}
	return nil
}

func (s *DownloadService) Download(ctx context.Context, chat, id string, admitted time.Time) (string, error) {
	if !s.options.Enabled {
		return "", downloadapi.DownloadDisabled
	}
	chat, err := store.MediaIdentifiers(chat, id)
	if err != nil {
		return "", downloadapi.InvalidInput
	}
	if s.root == nil {
		return "", errors.Join(downloadapi.LocalIO, s.rootErr)
	}
	op, err := s.journal.slot.try(ctx, time.Now(), admitted.Add(cacheDownloadTime))
	if err != nil {
		return "", err
	}
	defer op.release()
	if s.journal.retry {
		// An earlier abort failed; retry it from the durable row instead of
		// refusing fills until restart.
		if err := s.journal.retryAbort(op); err != nil && s.options.Log != nil {
			s.options.Log.Warn("download cache cleanup left journal work", "event", "download_cache_abort_failed")
		}
	}
	view, meta, err := s.options.Store.MediaInfo(op.ctx, chat, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "", downloadapi.MessageNotFound
	case errors.Is(err, store.ErrNotMedia):
		return "", downloadapi.NotMedia
	case err != nil:
		return "", cacheDiskError(err)
	}
	key := store.MediaCacheKey{ChatJID: view.ChatJID, MessageID: id, MediaType: view.MediaType}
	switch key.MediaType {
	case "image", "video", "audio", "document":
	default:
		return "", downloadapi.NotMedia
	}
	if err = s.journal.check(op, key, false); err != nil {
		return "", err
	}
	var before store.MediaCacheEntry
	entry, err := s.options.Store.MediaCacheEntry(op.ctx, key)
	if err == nil {
		if entry.Key != key {
			return "", downloadapi.LocalIO
		}
		path, absent, err := s.inspectReady(op, entry, meta)
		if errors.Is(err, errCacheExpired) {
			budget := cacheJournalBudget{op: op, remaining: store.MaxCachePlaintext}
			if err := s.journal.removeRetained(op, entry, &budget, s.options.RetentionDays > 0); err != nil {
				return "", errors.Join(downloadapi.LocalIO, err)
			}
		} else if path != "" || err != nil {
			return path, err
		} else if absent {
			if err := s.forgetAbsent(op, entry); err != nil {
				return "", err
			}
		} else {
			before = entry
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", errors.Join(cacheDiskError(err), err)
	}
	if err := s.journal.check(op, key, true); err != nil {
		return "", err
	}
	src, err := downloadSource(view.MediaType, meta)
	if err != nil {
		return "", err
	}
	cluster, record := s.root.AllocationGeometry()
	if cluster <= 0 || cluster > cacheStageBytes || record <= 0 || record > cacheStageBytes {
		return "", downloadapi.LocalIO
	}
	body := 16*(src.PlaintextBytes/16+1) + 10
	allocated := (body + cluster - 1) / cluster * cluster
	row := store.MediaCacheEntry{Key: key, Digest: cacheKeyDigest(key), State: store.CacheReserved,
		Object: store.MediaCacheObject{Bytes: src.PlaintextBytes, Hash: src.PlaintextSHA256, Allocation: allocated + 2*cluster + 2*record}}
	if before.State == store.CacheReady {
		row.Previous = before.Object
	} else {
		if f, err := s.journal.open(op, cacheFinalName(row), [80]byte{}); f != nil || err != nil {
			if f != nil {
				_ = f.Close()
			}
			return "", errors.Join(downloadapi.LocalIO, err)
		}
	}
	if s.options.Port == nil {
		return "", downloadapi.ConnectionUnavailable
	}
	if err := op.ctx.Err(); err != nil {
		return "", err
	}
	workCtx, cancelWork := context.WithDeadline(op.ctx, admitted.Add(cacheDownloadTime-cacheAbortTime))
	defer cancelWork()
	lease, err := s.options.Port.AcquireDownload(workCtx)
	if err != nil {
		return "", err
	}
	defer lease.Release()
	// Cleanup can run after generation or client cancellation, but never after
	// the original deadline and never after surrendering the slot or lease.
	work := &cacheOperation{slot: op.slot, ctx: lease.Context()}
	defer clear(work.buffer[:])
	budget, err := s.journal.reserve(work, before, row, allocated)
	if err != nil && !s.journal.blocked {
		return "", err
	}
	published := false
	cleanup := func() {
		cleanupCtx, cancel := context.WithDeadline(context.WithoutCancel(op.ctx), admitted.Add(cacheDownloadTime))
		defer cancel()
		cleanupOp := &cacheOperation{slot: op.slot, ctx: cleanupCtx}
		defer clear(cleanupOp.buffer[:])
		if err := s.journal.abort(cleanupOp, key); err != nil && s.options.Log != nil {
			s.options.Log.Warn("download cache cleanup left journal work", "event", "download_cache_abort_failed")
		}
	}
	defer func() {
		if !published {
			cleanup()
		}
	}()
	if err != nil {
		return "", err
	}
	f, row, err := s.journal.stage(work, row)
	if err != nil {
		return "", errors.Join(cacheDiskError(err), err)
	}
	defer f.Close()
	stage := &downloadStage{file: f, root: s.root, budget: budget, evidence: row.Object.Evidence}
	err = lease.Download(src, stage)
	if stage.failure != nil {
		return "", stage.failure
	}
	if err != nil {
		return "", err
	}
	row, err = s.journal.verify(work, row, f)
	if err != nil {
		return "", err
	}
	if before.State == store.CacheReady {
		err = s.journal.replace(work, row, f, s.cacheNow())
	} else {
		err = s.journal.publish(work, row, f, s.cacheNow())
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "", downloadapi.MessageNotFound
	case errors.Is(err, store.ErrMediaCacheChanged):
		return "", downloadapi.MediaChanged
	case errors.Is(err, downloadapi.VerificationFailed):
		return "", err
	case err != nil:
		return "", errors.Join(cacheDiskError(err), err)
	}
	published = true
	if before.State == store.CacheReady {
		// Replay must reopen both objects; close the publication handle first.
		if err := f.Close(); err != nil {
			cleanup()
			return "", errors.Join(cacheDiskError(err), err)
		}
		cleanup()
		if err := work.ctx.Err(); err != nil {
			return "", err
		}
		f, err = s.journal.files.OpenCacheFile(cacheFinalName(row), row.Object.Evidence, false)
		if err != nil {
			return "", errors.Join(cacheDiskError(err), err)
		}
		defer f.Close()
	}
	if err := work.ctx.Err(); err != nil {
		return "", err
	}
	if err := s.root.CheckCacheFile(f, cacheFinalName(row), row.Object.Evidence); err != nil {
		return "", errors.Join(downloadapi.LocalIO, err)
	}
	if err := work.ctx.Err(); err != nil {
		return "", err
	}
	return filepath.Join(s.path, cacheFinalName(row)), nil
}

// downloadStage exposes no descriptor or os.File copy fast path to the client.
type downloadStage struct {
	file     *os.File
	root     *private.CacheRoot
	budget   cacheReservation
	evidence [80]byte
	offset   int64
	failure  error
	reserved bool
}

func (s *downloadStage) guard() error {
	if s.failure != nil {
		return s.failure
	}
	return s.budget.ctx.Err()
}

func (s *downloadStage) record(err error) error {
	if err == nil {
		return nil
	}
	var code downloadapi.Code
	if !errors.As(err, &code) {
		err = cacheDiskError(err)
	}
	s.failure = err
	return err
}

func (s *downloadStage) allocation() (uint64, error) {
	n, err := s.root.CacheFileAllocation(s.file)
	return uint64(n), err
}

func (s *downloadStage) Reset() error {
	if err := s.guard(); err != nil {
		return err
	}
	s.reserved = false
	if err := s.file.Truncate(0); err != nil {
		return s.record(err)
	}
	if err := s.budget.checkSpace(0); err != nil {
		return s.record(err)
	}
	if err := s.root.ReserveCacheFile(s.file, s.evidence, s.budget.stage); err != nil {
		return s.record(err)
	}
	s.offset = 0
	s.reserved = true
	return s.guard()
}

func (s *downloadStage) Seek(off int64, whence int) (int64, error) {
	if err := s.guard(); err != nil {
		return 0, err
	}
	var base int64
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		base = s.offset
	case io.SeekEnd:
		st, err := s.Stat()
		if err != nil {
			return 0, err
		}
		base = st.Size()
	default:
		return 0, s.record(downloadapi.LocalIO)
	}
	if off < -base || off > s.budget.stage-base {
		return 0, s.record(downloadapi.CapacityExceeded)
	}
	s.offset = base + off
	return s.offset, nil
}

func (s *downloadStage) Write(p []byte) (int, error) {
	n, err := s.WriteAt(p, s.offset)
	s.offset += int64(n)
	return n, err
}

func (s *downloadStage) WriteAt(p []byte, off int64) (int, error) {
	if err := s.guard(); err != nil {
		return 0, err
	}
	if !s.reserved {
		return 0, s.record(downloadapi.LocalIO)
	}
	n, err := s.budget.writeAt(off, p, s.allocation, func(chunk []byte) (int, error) {
		n, err := s.file.WriteAt(chunk, off)
		off += int64(n)
		return n, err
	})
	return n, s.record(err)
}

func (s *downloadStage) Read(p []byte) (int, error) {
	n, err := s.ReadAt(p, s.offset)
	s.offset += int64(n)
	return n, err
}

func (s *downloadStage) ReadAt(p []byte, off int64) (int, error) {
	if err := s.guard(); err != nil {
		return 0, err
	}
	if off < 0 || off > s.budget.stage {
		return 0, s.record(downloadapi.CapacityExceeded)
	}
	for total := 0; ; {
		if total == len(p) {
			return total, nil
		}
		if err := s.guard(); err != nil {
			return total, err
		}
		if off == s.budget.stage {
			return total, io.EOF
		}
		n, err := s.file.ReadAt(p[total:total+int(min(int64(len(p)-total), cacheChunkBytes, s.budget.stage-off))], off)
		total += n
		off += int64(n)
		if errors.Is(err, io.EOF) {
			return total, err
		}
		if err != nil {
			return total, s.record(err)
		}
	}
}

func (s *downloadStage) Truncate(size int64) error {
	if err := s.guard(); err != nil {
		return err
	}
	info, err := s.Stat()
	if err != nil {
		return err
	}
	if size < 0 || size > info.Size() {
		return s.record(downloadapi.CapacityExceeded)
	}
	return s.record(s.file.Truncate(size))
}

func (s *downloadStage) Stat() (fs.FileInfo, error) {
	if err := s.guard(); err != nil {
		return nil, err
	}
	info, err := s.file.Stat()
	return info, s.record(err)
}
