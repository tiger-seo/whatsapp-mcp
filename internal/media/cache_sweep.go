package media

import (
	"context"
	"errors"
	"io/fs"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

const (
	cacheSweepTime     = 2 * time.Second
	cacheSweepContinue = 5 * time.Second
	cacheSweepRepeat   = 5 * time.Minute
)

type cacheSweep struct {
	// due, latched and wake are used under the shared admission lock.
	now     func() time.Time
	due     time.Time
	latched bool
	wake    chan struct{}
	cursor  store.MediaCacheCursor
}

func (w *cacheSweep) latch() bool {
	if !w.latched && !w.now().Before(w.due) {
		w.latched = true
		w.notify()
	}
	return w.latched
}

func (w *cacheSweep) notify() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (s *DownloadService) startSweep(ctx context.Context) {
	ctx, s.stop = context.WithCancel(ctx)
	s.done = make(chan struct{})
	w := &cacheSweep{now: time.Now, wake: make(chan struct{}, 1)}
	if s.options.SweepNow != nil {
		w.now = s.options.SweepNow
	}
	s.journal.slot.sweep = w
	s.sweepIfDue(ctx, w) // The first bounded batch runs before serving.
	go func() {
		defer close(s.done)
		for ctx.Err() == nil {
			wait := s.sweepIfDue(ctx, w)
			var timer *time.Timer
			var tick <-chan time.Time
			if wait > 0 {
				timer = time.NewTimer(wait)
				tick = timer.C
			}
			select {
			case <-ctx.Done():
			case <-w.wake:
			case <-tick:
			}
			if timer != nil {
				timer.Stop()
			}
		}
	}()
}

// sweepIfDue returns zero when the worker must wait for a slot release.
func (s *DownloadService) sweepIfDue(ctx context.Context, w *cacheSweep) time.Duration {
	slot := &s.journal.slot
	slot.mu.Lock()
	if !w.latch() {
		wait := max(time.Nanosecond, w.due.Sub(w.now()))
		slot.mu.Unlock()
		return wait
	}
	now := time.Now()
	op, err := slot.acquire(ctx, now, now.Add(cacheSweepTime))
	slot.mu.Unlock()
	if err != nil {
		return 0
	}
	more := s.sweepAbsent(op, w)
	slot.mu.Lock()
	w.latched = false
	w.due = w.now().Add(cacheSweepRepeat)
	if more {
		w.due = w.now().Add(cacheSweepContinue)
	} else {
		w.cursor = store.MediaCacheCursor{}
	}
	wait := max(time.Nanosecond, w.due.Sub(w.now()))
	slot.mu.Unlock()
	op.release()
	return wait
}

func (s *DownloadService) sweepAbsent(op *cacheOperation, w *cacheSweep) bool {
	failed := func() {
		if s.options.Log != nil {
			s.options.Log.Warn("download cache reconciliation failed", "event", "download_cache_sweep_failed")
		}
	}
	rows, err := s.options.Store.ListMediaCache(op.ctx, w.cursor)
	if err != nil {
		failed()
		return false
	}
	for _, item := range rows {
		if op.ctx.Err() != nil {
			return true
		}
		w.cursor = item.Cursor
		if item.Err != nil {
			failed()
			continue
		}
		row := item.Entry
		if row.State != store.CacheReady || row.Previous != (store.MediaCacheObject{}) || s.journal.check(op, row.Key, false) != nil {
			continue
		}
		if row.Digest != cacheKeyDigest(row.Key) {
			failed()
			continue
		}
		f, err := s.root.OpenCacheFile(cacheFinalName(row), row.Object.Evidence, false)
		if f != nil {
			_ = f.Close()
		}
		if err == nil {
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			failed()
			continue
		}
		if op.ctx.Err() != nil {
			return true
		}
		if err := s.root.SyncCacheDirectory(); err != nil {
			failed()
			continue
		}
		if err := s.journal.advance(op, row, store.MediaCacheEntry{}); err != nil {
			failed()
		}
	}
	return len(rows) == store.MediaCacheBatchSize
}
