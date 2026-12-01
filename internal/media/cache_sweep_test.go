package media

import (
	"context"
	"errors"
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
