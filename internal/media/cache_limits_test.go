package media

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

type cacheTestLowSpace struct {
	*store.Store
	free uint64
}

func (db cacheTestLowSpace) FreshFreeBytes() (uint64, error) { return db.free, nil }

func TestDownloadCacheDiskAndStoreAdmission(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	const stage, peak = int64(4096), uint64(65536)
	const threshold = store.DiskResumeBytes + cacheDiskMargin + peak
	fresh, err := db.FreshFreeBytes()
	if err != nil {
		t.Fatal(err)
	}
	if fresh < threshold {
		t.Skip("test volume has insufficient headroom for a journal reservation")
	}
	e := store.MediaCacheEntry{
		Key:   store.MediaCacheKey{ChatJID: "491511000001@s.whatsapp.net", MessageID: "fixture", MediaType: "image"},
		State: store.CacheReserved, Object: store.MediaCacheObject{Bytes: 1, Allocation: int64(peak)},
	}
	if _, err := reserveCacheFill(ctx, cacheTestLowSpace{db, threshold - 1}, store.MediaCacheEntry{}, e, stage, uint64(stage)); err != downloadapi.CapacityExceeded {
		t.Fatalf("joint admission accepted low free space: %v", err)
	}
	if _, err := db.PendingMediaCache(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("denial left a WAL-backed reservation: %v", err)
	}
	if _, err := reserveCacheFill(ctx, db, store.MediaCacheEntry{}, e, stage, uint64(stage)); err != nil {
		t.Fatalf("joint admission did not recover: %v", err)
	}
	if got, err := db.PendingMediaCache(ctx); err != nil || got != e {
		t.Fatalf("guarded reader did not observe committed charge: %v", err)
	}
}

func TestDownloadCacheSlotKeepsCancelledWork(t *testing.T) {
	var slot cacheSlot
	now := time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	op, err := slot.try(ctx, now, now.Add(cacheDownloadTime))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if !errors.Is(op.ctx.Err(), context.Canceled) {
		t.Fatal("request cancellation was not propagated")
	}
	if _, err := slot.try(context.Background(), now, now.Add(cacheDownloadTime)); err != downloadapi.Busy {
		t.Fatalf("I/O still owned: %v", err)
	}
	op.release()
	for _, delta := range []time.Duration{-1, 0, 1} {
		deadline := now.Add(delta)
		next, err := slot.try(context.Background(), now, deadline)
		if delta <= 0 && !errors.Is(err, context.DeadlineExceeded) || delta > 0 && err != nil {
			t.Fatalf("deadline delta %v: %v", delta, err)
		}
		if next != nil {
			op.release() // A duplicate release must not release the new owner.
			if _, err := slot.try(context.Background(), now, now.Add(cacheDownloadTime)); err != downloadapi.Busy {
				t.Fatalf("duplicate release lost active slot: %v", err)
			}
			next.release()
		}
	}
}

func TestDownloadCacheReservationBoundaries(t *testing.T) {
	ctx := context.Background()
	const peak = cacheStageBytes + 65536
	const threshold = store.DiskResumeBytes + cacheDiskMargin + peak
	for _, delta := range []int64{-1, 0, 1} {
		free := uint64(int64(threshold) + delta)
		_, err := newCacheReservation(ctx, store.MaxCachePlaintext, cacheStageBytes, cacheStageBytes, peak, func() (uint64, error) { return free, nil })
		if (delta < 0 && err != downloadapi.CapacityExceeded) || (delta >= 0 && err != nil) {
			t.Fatalf("space delta %d: %v", delta, err)
		}
	}
	for _, tt := range []struct {
		plain, stage int64
		peak         uint64
		want         error
	}{
		{0, cacheStageBytes, peak, downloadapi.InvalidMediaInfo},
		{1, cacheStageBytes - 1, peak, nil},
		{store.MaxCachePlaintext - 1, cacheStageBytes, peak, nil},
		{store.MaxCachePlaintext + 1, cacheStageBytes, peak, downloadapi.CapacityExceeded},
		{1, cacheStageBytes + 1, peak, downloadapi.CapacityExceeded},
		{1, cacheStageBytes, cacheStageBytes - 1, downloadapi.LocalIO},
		{1, cacheStageBytes, store.MaxMediaCacheAllocation, nil},
		{1, cacheStageBytes, store.MaxMediaCacheAllocation + 1, downloadapi.CapacityExceeded},
	} {
		_, err := newCacheReservation(ctx, tt.plain, tt.stage, uint64(tt.stage), tt.peak, func() (uint64, error) { return ^uint64(0), nil })
		if err != tt.want {
			t.Errorf("(%d,%d,%d): %v, want %v", tt.plain, tt.stage, tt.peak, err, tt.want)
		}
	}
	_, err := newCacheReservation(ctx, 1, 32, 512, 4096, func() (uint64, error) { return 0, errors.New("failed probe") })
	if err != downloadapi.LocalIO {
		t.Fatalf("unknown disk space: %v", err)
	}
}

func TestDownloadCacheWritesProbeEveryChunk(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const peak = cacheStageBytes + 65536
	var probes, writes, measured int
	var allocated uint64
	var freeExtra = uint64(peak)
	r, err := newCacheReservation(ctx, 1, cacheStageBytes, cacheStageBytes, peak, func() (uint64, error) {
		probes++
		return store.DiskResumeBytes + cacheDiskMargin + freeExtra, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	allocation := func() (uint64, error) { measured++; return allocated, nil }
	w := func(p []byte) (int, error) {
		writes++
		if len(p) > cacheChunkBytes {
			t.Fatalf("unbounded write of %d", len(p))
		}
		allocated += uint64(len(p))
		freeExtra -= uint64(len(p))
		return len(p), nil
	}
	const size = 3*cacheChunkBytes + 1
	if n, err := r.writeAt(0, make([]byte, size), allocation, w); n != size || err != nil {
		t.Fatalf("write = %d, %v", n, err)
	}
	if probes != 5 || writes != 4 || measured != 8 {
		t.Fatalf("probes=%d writes=%d measurements=%d", probes, writes, measured)
	}
	freeExtra--
	if n, err := r.writeAt(size, []byte{1}, allocation, w); n != 0 || err != downloadapi.CapacityExceeded || writes != 4 {
		t.Fatalf("low space wrote bytes: %d, %v, writes=%d", n, err, writes)
	}
	freeExtra++
	if _, err := r.writeAt(cacheStageBytes, []byte{1}, allocation, w); err != downloadapi.CapacityExceeded || writes != 4 {
		t.Fatalf("stage overrun: %v", err)
	}
	if _, err := r.writeAt(size, []byte{1}, allocation, func([]byte) (int, error) {
		return 0, &os.PathError{Op: "write", Path: "not-for-diagnostics", Err: syscall.ENOSPC}
	}); err != downloadapi.CapacityExceeded {
		t.Fatalf("disk full: %v", err)
	}
	if runtime.GOOS == "windows" && cacheDiskError(syscall.Errno(112)) != downloadapi.CapacityExceeded {
		t.Fatal("native Windows disk-full status was not classified")
	}
	if _, err := r.writeAt(size, []byte{1}, allocation, func([]byte) (int, error) {
		allocated = cacheStageBytes + cacheChunkBytes // Fits the peak charge, but not the stage reservation.
		return 1, nil
	}); err != downloadapi.CapacityExceeded {
		t.Fatalf("unaccounted allocation accepted: %v", err)
	}
	if n, err := r.writeAt(size, []byte{1}, allocation, w); n != 0 || err != downloadapi.CapacityExceeded || writes != 4 {
		t.Fatalf("pre-existing stage overrun allowed a write: %d, %v", n, err)
	}
	cancel()
	if _, err := r.writeAt(size, []byte{1}, allocation, w); !errors.Is(err, context.Canceled) || writes != 4 {
		t.Fatalf("cancelled write: %v", err)
	}
}
