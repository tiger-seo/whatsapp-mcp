package media

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

const (
	cacheStageBytes   = 16 << 20
	cacheChunkBytes   = 32 << 10
	cacheDiskMargin   = 1 << 20
	cacheDownloadTime = 60 * time.Second
	// Network and publication stop this long before the download deadline, so
	// an abort still has time to undo the fill.
	cacheAbortTime = 5 * time.Second
)

type cacheSlot struct {
	mu     sync.Mutex
	active *cacheOperation
	sweep  *cacheSweep
}

type cacheOperation struct {
	slot   *cacheSlot
	ctx    context.Context
	cancel context.CancelFunc
	// One shared buffer per live operation; consumers borrow it sequentially.
	buffer [cacheChunkBytes]byte
}

func (s *cacheSlot) try(parent context.Context, now, deadline time.Time) (*cacheOperation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sweep != nil && s.sweep.latch() {
		return nil, downloadapi.Busy
	}
	return s.acquire(parent, now, deadline)
}

// acquire is called under mu. A due sweep uses it without the download gate.
func (s *cacheSlot) acquire(parent context.Context, now, deadline time.Time) (*cacheOperation, error) {
	if err := parent.Err(); err != nil {
		return nil, err
	}
	remaining := deadline.Sub(now)
	if remaining <= 0 {
		return nil, context.DeadlineExceeded
	}
	if s.active != nil {
		return nil, downloadapi.Busy
	}
	ctx, cancel := context.WithTimeout(parent, remaining)
	op := &cacheOperation{slot: s, ctx: ctx, cancel: cancel}
	s.active = op
	return op, nil
}

func (op *cacheOperation) release() {
	op.cancel()
	s := op.slot
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == op {
		clear(op.buffer[:])
		s.active = nil
		if s.sweep != nil && s.sweep.latch() {
			s.sweep.notify()
		}
	}
}

type cacheReservation struct {
	ctx             context.Context
	stage           int64
	stageAllocation uint64
	peak            uint64
	free            func() (uint64, error)
}

type cacheReservationStore interface {
	FreshFreeBytes() (uint64, error)
	UpdateMediaCache(context.Context, store.MediaCacheEntry, store.MediaCacheEntry) error
}

// reserveCacheFill checks fresh disk headroom before committing the quota charge.
// The returned budget is usable only after both checks have succeeded.
func reserveCacheFill(ctx context.Context, db cacheReservationStore, before, pending store.MediaCacheEntry, stage int64, stageAllocation uint64) (cacheReservation, error) {
	if pending.State != store.CacheReserved || pending.Object.Allocation <= 0 {
		return cacheReservation{}, downloadapi.LocalIO
	}
	r, err := newCacheReservation(ctx, pending.Object.Bytes, stage, stageAllocation, uint64(pending.Object.Allocation), db.FreshFreeBytes)
	if err != nil {
		return cacheReservation{}, err
	}
	if err := db.UpdateMediaCache(ctx, before, pending); err != nil {
		return cacheReservation{}, cacheDiskError(err)
	}
	return r, nil
}

// newCacheReservation checks the native peak estimate before any persistent
// reservation. The store separately enforces aggregate quota at commit.
func newCacheReservation(ctx context.Context, plaintext, stage int64, stageAllocation, peak uint64, free func() (uint64, error)) (cacheReservation, error) {
	switch {
	case plaintext <= 0 || stage < plaintext:
		return cacheReservation{}, downloadapi.InvalidMediaInfo
	case plaintext > store.MaxCachePlaintext || stage > cacheStageBytes || peak > store.MaxMediaCacheAllocation:
		return cacheReservation{}, downloadapi.CapacityExceeded
	case stageAllocation < uint64(stage) || peak < stageAllocation || free == nil:
		return cacheReservation{}, downloadapi.LocalIO
	}
	r := cacheReservation{ctx: ctx, stage: stage, stageAllocation: stageAllocation, peak: peak, free: free}
	if err := r.checkSpace(0); err != nil {
		return cacheReservation{}, err
	}
	return r, nil
}

// allocated excludes unrelated objects. Those charges are already represented
// in the volume's measured free space, not in this operation's remaining work.
func (r cacheReservation) checkSpace(allocated uint64) error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if allocated > r.peak {
		return downloadapi.CapacityExceeded
	}
	free, err := r.free()
	if err != nil {
		return cacheDiskError(err)
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if free < store.DiskResumeBytes+cacheDiskMargin+(r.peak-allocated) {
		return downloadapi.CapacityExceeded
	}
	return nil
}

func cacheDiskError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, store.ErrDiskLow), errors.Is(err, store.ErrResourceLimit):
		return downloadapi.CapacityExceeded
	default:
		// Windows reports disk-full writes as Win32 errors, not syscall.ENOSPC.
		if runtime.GOOS == "windows" && (errors.Is(err, syscall.Errno(112)) || errors.Is(err, syscall.Errno(39))) {
			return downloadapi.CapacityExceeded
		}
		var disk *store.StorageError
		if errors.As(err, &disk) && disk.Code == "disk_full" {
			return downloadapi.CapacityExceeded
		}
		return downloadapi.LocalIO
	}
}

// writeAt guards a sequential write at the caller's current file offset. It
// neither seeks nor grows a file on its own. Even a partial or failed write
// leaves the caller responsible for abort and durable cleanup.
func (r cacheReservation) writeAt(offset int64, p []byte, allocation func() (uint64, error), write func([]byte) (int, error)) (int, error) {
	if offset < 0 || offset > r.stage || int64(len(p)) > r.stage-offset {
		return 0, downloadapi.CapacityExceeded
	}
	if allocation == nil || write == nil {
		return 0, downloadapi.LocalIO
	}
	total := 0
	for len(p) != 0 {
		if err := r.ctx.Err(); err != nil {
			return total, err
		}
		used, err := allocation()
		if err != nil {
			return total, cacheDiskError(err)
		}
		if used > r.stageAllocation {
			return total, downloadapi.CapacityExceeded
		}
		if err := r.checkSpace(used); err != nil {
			return total, err
		}
		chunk := p[:min(len(p), cacheChunkBytes)]
		n, err := write(chunk)
		if n < 0 || n > len(chunk) {
			return total, downloadapi.LocalIO
		}
		total += n
		if err := r.ctx.Err(); err != nil {
			return total, err
		}
		used, measureErr := allocation()
		if measureErr != nil {
			return total, cacheDiskError(measureErr)
		}
		if used > r.stageAllocation {
			return total, downloadapi.CapacityExceeded
		}
		if err != nil {
			return total, cacheDiskError(err)
		}
		if n != len(chunk) {
			return total, downloadapi.LocalIO
		}
		p = p[n:]
	}
	return total, r.ctx.Err()
}
