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
	cacheSweepBytes    = 16 << 20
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
	more := s.sweepBatch(op, w)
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

func (s *DownloadService) sweepBatch(op *cacheOperation, w *cacheSweep) bool {
	failed := func() {
		if s.options.Log != nil {
			s.options.Log.Warn("download cache reconciliation failed", "event", "download_cache_sweep_failed")
		}
	}
	rows, err := s.options.Store.ListMediaCache(op.ctx, w.cursor)
	if err != nil {
		failed()
		return errors.Is(err, context.DeadlineExceeded)
	}
	budget := cacheJournalBudget{op: op, remaining: cacheSweepBytes}
	now := s.cacheNow()
	for _, item := range rows {
		if op.ctx.Err() != nil || budget.remaining == 0 {
			return true
		}
		row := item.Entry
		ageEnabled := s.options.RetentionDays > 0
		removePresent := ageEnabled && (row.State == store.CacheRemoving || cacheExpired(now, row.Object.CachedAt, s.options.RetentionDays))
		if item.Err == nil && removePresent && row.Previous == (store.MediaCacheObject{}) &&
			(row.State == store.CacheReady || row.State == store.CacheRemoving) && row.Object.Bytes > budget.remaining {
			// Leave this row unstarted for the continuation's full budget.
			return true
		}
		w.cursor = item.Cursor
		if item.Err != nil {
			failed()
			continue
		}
		if (row.State != store.CacheReady && row.State != store.CacheRemoving) || row.Previous != (store.MediaCacheObject{}) {
			continue
		}
		if s.journal.check(op, row.Key, false) != nil || row.Digest != cacheKeyDigest(row.Key) {
			failed()
			continue
		}
		if removePresent {
			if err := s.journal.removeRetained(op, row, &budget, true); err != nil {
				failed()
			}
			continue
		}
		f, err := s.journal.files.OpenCacheFile(cacheFinalName(row), row.Object.Evidence, false)
		if f != nil {
			_ = f.Close()
		}
		if err == nil {
			if row.State == store.CacheRemoving {
				failed()
			}
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			failed()
			continue
		}
		if err := s.journal.dropAbsent(op, row); err != nil {
			failed()
		}
	}
	return len(rows) == store.MediaCacheBatchSize
}
