//go:build windows || linux || darwin

package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

func TestDownloadRetentionCutoff(t *testing.T) {
	at := time.Date(2026, 3, 8, 1, 0, 0, 0, time.FixedZone("offset", -5*3600))
	for _, tc := range []struct {
		name string
		days int
		age  time.Duration
		want bool
	}{
		{"rollback", 1, -time.Hour, false},
		{"under", 1, 24*time.Hour - time.Nanosecond, false},
		{"exact", 1, 24 * time.Hour, true},
		{"over", 1, 24*time.Hour + time.Nanosecond, true},
		{"disabled", 0, 48 * time.Hour, false},
		{"maximum", 36500, 36500 * 24 * time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cacheExpired(at.Add(tc.age).UTC(), at, tc.days); got != tc.want {
				t.Fatalf("expired = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestDownloadRetentionCutoffDuringHit(t *testing.T) {
	s, db, port, row, path := hitFixture(t)
	hitMetadata(t, db.Store, row, journalFixture)
	cutoff := row.Object.CachedAt.Add(24 * time.Hour)
	s.options.RetentionDays = 1
	s.options.CacheNow = func() time.Time { return cutoff.Add(-time.Nanosecond) }
	// Advance the clock at the association recheck, after the original file
	// was hashed but before a hit can be returned.
	reads := 0
	db.read = func(ctx context.Context, chat, id string) (store.MessageView, store.MediaMeta, error) {
		reads++
		if reads == 2 {
			s.options.CacheNow = func() time.Time { return cutoff }
		}
		return db.Store.MediaInfo(ctx, chat, id)
	}
	if got, err := hitCall(t, s, row); got != path || err != nil || port.calls != 1 {
		t.Fatalf("hit crossing cutoff did not refill: %q %v, %d fetches", got, err, port.calls)
	}
	if fresh, err := db.MediaCacheEntry(t.Context(), row.Key); err != nil || !fresh.Object.CachedAt.Equal(cutoff) {
		t.Fatalf("refill did not set a new cache instant: %+v %v", fresh, err)
	}
}

func retentionSeed(t *testing.T, j *cacheJournal, db *store.Store, id, data string, at time.Time) store.MediaCacheEntry {
	t.Helper()
	op := journalTestOp(t, j)
	defer op.release()
	row := journalRow()
	row.Key.MessageID = id
	row.Digest = cacheKeyDigest(row.Key)
	row.Object.Bytes = int64(len(data))
	row.Object.Hash = sha256.Sum256([]byte(data))
	row.Object.Allocation = row.Object.Bytes + 8192
	journalSeed(t, db, op, row)
	if err := db.UpdateMediaCache(op.ctx, store.MediaCacheEntry{}, row); err != nil {
		t.Fatal(err)
	}
	f, row, err := j.stage(op, row)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(data); err != nil {
		t.Fatal(err)
	}
	row, err = j.verify(op, row, f)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.publish(op, row, f, at); err != nil {
		t.Fatal(err)
	}
	row.State, row.Object.CachedAt = store.CacheReady, at
	return row
}

func TestDownloadRetentionSweepBoundaries(t *testing.T) {
	dir := journalTestDir(t)
	j, db, root := journalTestOpen(t, dir)
	if err := j.recoverStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	old := now.Add(-24 * time.Hour)
	large := strings.Repeat("a", store.MaxCachePlaintext)
	first := retentionSeed(t, j, db, "00", large, old)
	deferral := retentionSeed(t, j, db, "01", strings.Repeat("b", 1<<20+1), old)
	var last store.MediaCacheEntry
	for i := 2; i <= 17; i++ {
		last = retentionSeed(t, j, db, fmt.Sprintf("%02d", i), journalFixture, old.Add(-time.Microsecond))
	}
	young := retentionSeed(t, j, db, "18", journalFixture, old.Add(time.Microsecond))
	foreign := filepath.Join(dir, "downloads", "unrelated")
	if err := os.WriteFile(foreign, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return now }
	s := &DownloadService{options: DownloadOptions{Store: db, RetentionDays: 1, CacheNow: clock}, root: root}
	s.journal.db, s.journal.files, s.journal.started = db, root, true
	w := &cacheSweep{now: clock, wake: make(chan struct{}, 1)}
	s.journal.slot.sweep = w
	check := func(row store.MediaCacheEntry, present bool) {
		t.Helper()
		_, err := db.MediaCacheEntry(t.Context(), row.Key)
		if present && err != nil || !present && !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("row %s present=%t: %v", row.Key.MessageID, present, err)
		}
		_, err = os.Stat(filepath.Join(dir, "downloads", cacheFinalName(row)))
		if present && err != nil || !present && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("file %s present=%t: %v", row.Key.MessageID, present, err)
		}
	}
	if wait := s.sweepIfDue(t.Context(), w); wait != 5*time.Second {
		t.Fatalf("byte-limited batch wait: %v", wait)
	}
	check(first, false)
	check(deferral, true)
	for i := range 2 {
		now = now.Add(5 * time.Second)
		for range 32 {
			if _, err := s.journal.slot.try(t.Context(), time.Now(), time.Now().Add(time.Minute)); !errors.Is(err, downloadapi.Busy) {
				t.Fatalf("due sweep %d lost priority: %v", i, err)
			}
		}
		// Keep the younger fixture under its cutoff while testing scheduler cadence.
		s.options.CacheNow = func() time.Time { return old.Add(24 * time.Hour) }
		want := 5 * time.Second
		if i == 1 {
			want = 5 * time.Minute
		}
		if wait := s.sweepIfDue(t.Context(), w); wait != want {
			t.Fatalf("batch %d wait: %v", i, wait)
		}
		check(deferral, false)
		check(last, i == 0)
	}
	check(young, true)
	if got, err := os.ReadFile(foreign); string(got) != "preserve" || err != nil {
		t.Fatalf("unrelated file changed: %q %v", got, err)
	}
	if _, _, err := db.MediaInfo(t.Context(), first.Key.ChatJID, first.Key.MessageID); err != nil {
		t.Fatalf("message changed: %v", err)
	}
}

type retentionFiles struct {
	cacheJournalFiles
	failName string
	remove   func(*os.File, string, [80]byte) error
}

func (f retentionFiles) RemoveCacheFile(file *os.File, name string, proof [80]byte) error {
	if name == f.failName {
		return f.remove(file, name, proof)
	}
	return f.cacheJournalFiles.RemoveCacheFile(file, name, proof)
}

func TestDownloadRetentionRemovalRecovery(t *testing.T) {
	for _, removed := range []bool{false, true} {
		t.Run(fmt.Sprintf("removed=%t", removed), func(t *testing.T) {
			dir := journalTestDir(t)
			j, db, root := journalTestOpen(t, dir)
			if err := j.recoverStartup(t.Context()); err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-48 * time.Hour)
			first := retentionSeed(t, j, db, "first", journalFixture, at)
			last := retentionSeed(t, j, db, "last", journalFixture, at)
			var log bytes.Buffer
			s := &DownloadService{options: DownloadOptions{Store: db, RetentionDays: 1, Log: slog.New(slog.NewTextHandler(&log, nil))}, root: root}
			s.journal.db, s.journal.started = db, true
			s.journal.files = retentionFiles{root, cacheFinalName(first), func(f *os.File, name string, proof [80]byte) error {
				if removed {
					if err := root.RemoveCacheFile(f, name, proof); err != nil {
						return err
					}
				}
				return errors.New("synthetic removal failure")
			}}
			w := &cacheSweep{now: time.Now, wake: make(chan struct{}, 1)}
			s.sweepIfDue(t.Context(), w)
			pending, err := db.MediaCacheEntry(t.Context(), first.Key)
			if err != nil || pending.State != store.CacheRemoving || pending.Object.Bytes != first.Object.Bytes {
				t.Fatalf("removal intent/charge lost: %+v %v", pending, err)
			}
			if _, err := db.MediaCacheEntry(t.Context(), last.Key); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("failed row starved later row: %v", err)
			}
			if text := log.String(); !strings.Contains(text, "download_cache_sweep_failed") || strings.Contains(text, "synthetic removal failure") || strings.Contains(text, "sweep_succeeded") {
				t.Fatalf("unexpected diagnostics: %s", text)
			}
			restarted := OpenDownloads(t.Context(), DownloadOptions{DataDir: dir, Store: db, RetentionDays: 1})
			defer restarted.Close()
			if _, err := db.MediaCacheEntry(t.Context(), first.Key); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("restart failed to finish removal: %v", err)
			}
		})
	}
}

type retentionBlockedList struct {
	DownloadStore
	entered chan context.Context
	resume  chan struct{}
}

func (d retentionBlockedList) ListMediaCache(ctx context.Context, cursor store.MediaCacheCursor) ([]store.MediaCacheListRow, error) {
	d.entered <- ctx
	<-d.resume
	return d.DownloadStore.ListMediaCache(context.WithoutCancel(ctx), cursor)
}

func TestDownloadRetentionDeadlineHoldsSlot(t *testing.T) {
	dir := journalTestDir(t)
	j, db, root := journalTestOpen(t, dir)
	if err := j.recoverStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	row := retentionSeed(t, j, db, "late", journalFixture, time.Now().UTC().Truncate(time.Microsecond).Add(-48*time.Hour))
	d := retentionBlockedList{db, make(chan context.Context, 1), make(chan struct{})}
	s := &DownloadService{options: DownloadOptions{Store: d, RetentionDays: 1}, root: root}
	s.journal.db, s.journal.files, s.journal.started = db, root, true
	w := &cacheSweep{now: time.Now, wake: make(chan struct{}, 1)}
	done := make(chan time.Duration, 1)
	go func() { done <- s.sweepIfDue(t.Context(), w) }()
	drained := false
	defer func() {
		if !drained {
			close(d.resume)
			<-done
		}
	}()
	ctx := <-d.entered
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("batch deadline did not expire")
	}
	if _, err := s.journal.slot.try(t.Context(), time.Now(), time.Now().Add(time.Minute)); !errors.Is(err, downloadapi.Busy) {
		t.Fatalf("slot released while listing was blocked: %v", err)
	}
	close(d.resume)
	wait := <-done
	drained = true
	if wait > 5*time.Second || wait <= 0 {
		t.Fatalf("late list was not deferred: %v", wait)
	}
	if current, err := db.MediaCacheEntry(t.Context(), row.Key); err != nil || current != row {
		t.Fatalf("expired batch performed late work: %+v %v", current, err)
	}
}
