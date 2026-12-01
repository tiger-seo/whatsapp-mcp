package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

func TestDownloadSweepDueLatch(t *testing.T) {
	now := time.Now()
	w := &cacheSweep{now: func() time.Time { return now }, due: now.Add(cacheSweepContinue), wake: make(chan struct{}, 1)}
	slot := &cacheSlot{sweep: w}
	op, err := slot.try(t.Context(), now, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(cacheSweepContinue)
	for range 64 {
		if _, err := slot.try(t.Context(), now, now.Add(time.Minute)); !errors.Is(err, downloadapi.Busy) {
			t.Fatalf("due slot admission = %v", err)
		}
	}
	<-w.wake // The worker noticed the deadline but could not acquire.
	op.release()
	select {
	case <-w.wake:
	default:
		t.Fatal("release did not wake waiting sweep")
	}
	if _, err := slot.try(t.Context(), now, now.Add(time.Minute)); !errors.Is(err, downloadapi.Busy) {
		t.Fatalf("download overtook sweep: %v", err)
	}
}

func TestDownloadSweepAbsentOrphanAndPresent(t *testing.T) {
	dir := journalTestDir(t)
	j, db, _ := journalTestOpen(t, dir)
	if err := j.recoverStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	op := journalTestOp(t, j)
	for i, chat := range []string{"12345@lid", "491511000001@s.whatsapp.net"} {
		row := journalRow()
		row.Key.ChatJID = chat
		row.Digest = cacheKeyDigest(row.Key)
		journalSeed(t, db, op, row)
		if _, err := j.reserve(op, store.MediaCacheEntry{}, row, 4096); err != nil {
			t.Fatal(err)
		}
		f, row, err := j.stage(op, row)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(journalFixture); err != nil {
			t.Fatal(err)
		}
		row, err = j.verify(op, row, f)
		if err != nil {
			t.Fatal(err)
		}
		if err := j.publish(op, row, f, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := os.Remove(filepath.Join(dir, "downloads", cacheFinalName(row))); err != nil {
				t.Fatal(err)
			}
		}
	}
	op.release()
	if err := db.MergeLID(t.Context(), "12345@lid", "491511000001@s.whatsapp.net"); err != nil {
		t.Fatal(err)
	}
	s := OpenDownloads(t.Context(), DownloadOptions{DataDir: dir, Store: db})
	t.Cleanup(func() { _ = s.Close() })
	if s.root == nil {
		t.Fatal(s.rootErr)
	}
	key := journalRow().Key
	if _, err := db.MediaCacheEntry(context.Background(), key); err != nil {
		t.Fatalf("present row changed: %v", err)
	}
	key.ChatJID = "12345@lid"
	if _, err := db.MediaCacheEntry(context.Background(), key); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("absent orphan remained: %v", err)
	}
}

func TestDownloadSweepReleasesFullAllocationCharge(t *testing.T) {
	dir := journalTestDir(t)
	j, db, _ := journalTestOpen(t, dir)
	ctx := t.Context()
	row := journalRow()
	row.Digest = cacheKeyDigest(row.Key)
	row.Object.Allocation = store.MaxMediaCacheAllocation
	if err := j.recoverStartup(ctx); err != nil {
		t.Fatal(err)
	}
	op := journalTestOp(t, j)
	journalSeed(t, db, op, row)
	// Seed the ledger ceiling without allocating multi-gigabyte synthetic data.
	// A genuine owned file and the production journal still govern reconciliation.
	if err := db.UpdateMediaCache(ctx, store.MediaCacheEntry{}, row); err != nil {
		t.Fatal(err)
	}
	f, staged, err := j.stage(op, row)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(journalFixture); err != nil {
		t.Fatal(err)
	}
	verified, err := j.verify(op, staged, f)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.publish(op, verified, f, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	op.release()
	next := journalRow()
	next.Key.MessageID = "new"
	next.Digest = cacheKeyDigest(next.Key)
	if err := db.UpdateMediaCache(ctx, store.MediaCacheEntry{}, next); !errors.Is(err, store.ErrResourceLimit) {
		t.Fatalf("full-cache admission: %v", err)
	}

	s := OpenDownloads(ctx, DownloadOptions{DataDir: dir, Store: db})
	t.Cleanup(func() { _ = s.Close() })
	if s.root == nil {
		t.Fatal(s.rootErr)
	}
	if _, err := db.MediaCacheEntry(ctx, row.Key); err != nil {
		t.Fatalf("startup removed present row: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "downloads", cacheFinalName(row))); err != nil {
		t.Fatal(err)
	}

	// Hold the production slot across a due boundary, with a manually advanced
	// clock. Use the real worker and wake path, not a direct call to sweepAbsent.
	slot := &s.journal.slot
	slot.mu.Lock()
	sweep := slot.sweep
	now := time.Now()
	sweep.now = func() time.Time { return now }
	sweep.due = now.Add(time.Second)
	active, err := slot.acquire(ctx, now, now.Add(time.Minute))
	now = now.Add(time.Second)
	slot.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	defer active.release()
	for range 64 {
		if _, err := slot.try(ctx, time.Now(), time.Now().Add(time.Minute)); !errors.Is(err, downloadapi.Busy) {
			t.Fatalf("due maintenance contention: %v", err)
		}
	}
	active.release()
	deadline := time.Now().Add(5 * time.Second)
	for {
		candidate, err := slot.try(ctx, time.Now(), deadline)
		if err == nil {
			candidate.release()
			break
		}
		if !errors.Is(err, downloadapi.Busy) || time.Now().After(deadline) {
			t.Fatalf("worker did not release next slot: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := db.MediaCacheEntry(ctx, row.Key); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("absent charge survived due batch: %v", err)
	}
	if err := db.UpdateMediaCache(ctx, store.MediaCacheEntry{}, next); err != nil {
		t.Fatalf("reclaimed quota was not usable: %v", err)
	}
}

func TestDownloadSweepCursorAndCadence(t *testing.T) {
	dir := journalTestDir(t)
	j, db, root := journalTestOpen(t, dir)
	ctx := t.Context()
	if err := j.recoverStartup(ctx); err != nil {
		t.Fatal(err)
	}
	seed := journalRow()
	for i := range store.MediaCacheBatchSize + 1 {
		row := seed
		row.Key.MessageID = fmt.Sprintf("cursor-%02d", i)
		row.Digest = cacheKeyDigest(row.Key)
		op := journalTestOp(t, j)
		journalSeed(t, db, op, row)
		op.release()
		staged, verified, ready := row, row, row
		staged.State, verified.State, ready.State = store.CacheStaged, store.CacheVerified, store.CacheReady
		staged.Object.Evidence[0], verified.Object.Evidence[0], ready.Object.Evidence[0] = 1, 1, 1
		ready.Object.CachedAt = time.Now()
		for _, edge := range [][2]store.MediaCacheEntry{{{}, row}, {row, staged}, {staged, verified}, {verified, ready}} {
			if err := db.UpdateMediaCache(ctx, edge[0], edge[1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	s := &DownloadService{options: DownloadOptions{Store: db}, root: root}
	s.journal.db, s.journal.files, s.journal.started = db, root, true
	now := time.Now()
	w := &cacheSweep{now: func() time.Time { return now }, wake: make(chan struct{}, 1)}
	s.journal.slot.sweep = w
	if wait := s.sweepIfDue(ctx, w); wait != 5*time.Second || w.cursor == (store.MediaCacheCursor{}) {
		t.Fatalf("unfinished sweep: wait %v, cursor zero %t", wait, w.cursor == (store.MediaCacheCursor{}))
	}
	last := seed.Key
	last.MessageID = fmt.Sprintf("cursor-%02d", store.MediaCacheBatchSize)
	if _, err := db.MediaCacheEntry(ctx, last); err != nil {
		t.Fatalf("first batch exceeded its row cap: %v", err)
	}
	now = now.Add(4 * time.Second)
	if wait := s.sweepIfDue(ctx, w); wait != time.Second {
		t.Fatalf("maintenance ran early: wait %v", wait)
	}
	now = now.Add(time.Second)
	if wait := s.sweepIfDue(ctx, w); wait != 5*time.Minute || w.cursor != (store.MediaCacheCursor{}) {
		t.Fatalf("completed sweep: wait %v, cursor zero %t", wait, w.cursor == (store.MediaCacheCursor{}))
	}
	if _, err := db.MediaCacheEntry(ctx, last); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("continuation skipped final row: %v", err)
	}
}
