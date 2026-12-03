//go:build windows || linux || darwin

package media

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

// stallPort reserves the stage and then waits for its work deadline, like a
// transfer stuck behind a long Retry-After.
type stallPort struct {
	*hitPort
	stall bool
	after func()
}

func (p *stallPort) Download(src downloadapi.Source, stage downloadapi.Stage) error {
	if !p.stall {
		return p.hitPort.Download(src, stage)
	}
	if p.after != nil {
		defer p.after()
	}
	if err := stage.Reset(); err != nil {
		return err
	}
	<-p.ctx.Done()
	return p.ctx.Err()
}

func (p *stallPort) AcquireDownload(ctx context.Context) (downloadapi.Lease, error) {
	if _, err := p.hitPort.AcquireDownload(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

func stallFixture(t *testing.T) (*DownloadService, *hitStore, *stallPort, store.MediaCacheEntry, string) {
	t.Helper()
	s, db, hp, row, path := hitFixture(t)
	hitMetadata(t, db.Store, row, journalFixture)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	p := &stallPort{hitPort: hp, stall: true}
	s.options.Port = p
	return s, db, p, row, path
}

func stallAssertClean(t *testing.T, s *DownloadService, row store.MediaCacheEntry) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(s.path, private.CacheStageName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stage file left behind: %v", err)
	}
	if got, err := s.options.Store.MediaCacheEntry(t.Context(), row.Key); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("journal row left behind: %+v %v", got, err)
	}
}

// A fill that runs out its work deadline must still undo itself, so the next
// request is not refused as a local cache problem.
func TestDownloadMissDeadlineLeavesCacheUsable(t *testing.T) {
	s, _, p, row, path := stallFixture(t)
	admitted := time.Now().Add(-(cacheDownloadTime - cacheAbortTime - 300*time.Millisecond))
	got, err := s.Download(t.Context(), row.Key.ChatJID, row.Key.MessageID, admitted)
	if got != "" || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stalled fill path=%q err=%v", got, err)
	}
	if s.journal.blocked {
		t.Fatal("deadline left fills blocked")
	}
	stallAssertClean(t, s, row)
	p.stall = false
	got, err = hitCall(t, s, row)
	if err != nil || got != path || p.calls != 2 {
		t.Fatalf("next fill path=%q calls=%d err=%v", got, p.calls, err)
	}
}

// When the abort itself fails, the next request retries the cleanup from the
// durable row instead of refusing every fill until restart.
func TestDownloadFailedAbortRetriedByNextRequest(t *testing.T) {
	s, db, p, row, path := stallFixture(t)
	refuse := errors.New("synthetic journal write failure")
	p.after = func() {
		db.update = func(context.Context, store.MediaCacheEntry, store.MediaCacheEntry) error { return refuse }
	}
	admitted := time.Now().Add(-(cacheDownloadTime - cacheAbortTime - 300*time.Millisecond))
	if got, err := s.Download(t.Context(), row.Key.ChatJID, row.Key.MessageID, admitted); got != "" || err == nil {
		t.Fatalf("stalled fill path=%q err=%v", got, err)
	}
	if !s.journal.blocked {
		t.Fatal("refused cleanup did not block fills")
	}
	db.update = nil
	p.stall = false
	got, err := hitCall(t, s, row)
	if err != nil || got != path || p.calls != 2 || s.journal.blocked {
		t.Fatalf("retried fill path=%q calls=%d blocked=%v err=%v", got, p.calls, s.journal.blocked, err)
	}
	if data, e := os.ReadFile(path); e != nil || string(data) != journalFixture {
		t.Fatalf("refetched file: %q %v", data, e)
	}
}

// A refused cache directory must be reported at startup; a missing one with
// downloads off has nothing to clean and stays quiet.
func TestOpenDownloadsReportsRefusedRoot(t *testing.T) {
	for _, tc := range []string{"missing", "missing-under-link", "not-a-directory"} {
		t.Run(tc, func(t *testing.T) {
			if tc == "missing-under-link" && runtime.GOOS == "windows" {
				t.Skip("creating a symbolic link needs a privilege on Windows")
			}
			dir := journalTestDir(t)
			cache := filepath.Join(dir, "downloads")
			if err := os.Remove(cache); err != nil {
				t.Fatal(err)
			}
			if tc == "not-a-directory" {
				if err := os.WriteFile(cache, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			db, err := store.Open(t.Context(), dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close(context.Background()) })
			dataDir := dir
			if tc == "missing-under-link" {
				// Like macOS's /var -> /private/var: the cache open refuses the
				// link, but the missing directory is still not worth a warning.
				dataDir = filepath.Join(filepath.Dir(dir), "link")
				if err := os.Symlink(dir, dataDir); err != nil {
					t.Fatal(err)
				}
			}
			var log bytes.Buffer
			s := OpenDownloads(t.Context(), DownloadOptions{DataDir: dataDir, Store: db, RetentionDays: 1,
				Log: slog.New(slog.NewTextHandler(&log, nil))})
			t.Cleanup(func() { _ = s.Close() })
			warned := strings.Contains(log.String(), "download_cache_recovery_failed")
			if s.rootErr == nil || warned != (tc == "not-a-directory") {
				t.Fatalf("rootErr=%v log=%q", s.rootErr, log.String())
			}
		})
	}
}

// stallAbortFails runs a stalled fill whose abort cannot write, leaving the
// runtime blocker that later calls retry.
func stallAbortFails(t *testing.T, s *DownloadService, db *hitStore, p *stallPort, row store.MediaCacheEntry) {
	t.Helper()
	p.after = func() {
		db.update = func(context.Context, store.MediaCacheEntry, store.MediaCacheEntry) error {
			return errors.New("synthetic journal write failure")
		}
	}
	admitted := time.Now().Add(-(cacheDownloadTime - cacheAbortTime - 300*time.Millisecond))
	if got, err := s.Download(t.Context(), row.Key.ChatJID, row.Key.MessageID, admitted); got != "" || err == nil {
		t.Fatalf("stalled fill path=%q err=%v", got, err)
	}
	if !s.journal.blocked || !s.journal.retry || s.journal.unknown || s.journal.key != row.Key {
		t.Fatalf("blocker after failed abort: blocked=%v retry=%v unknown=%v key=%v",
			s.journal.blocked, s.journal.retry, s.journal.unknown, s.journal.key)
	}
	p.after, p.stall = nil, false
}

// A failed retry keeps the blocker's scope: fills and the blocked key only.
// An unrelated cached file is still served, even when the pending row cannot
// be read.
func TestDownloadFailedRetryKeepsUnrelatedHits(t *testing.T) {
	for _, tc := range []string{"replay-refused", "read-refused"} {
		t.Run(tc, func(t *testing.T) {
			s, db, p, row, path := stallFixture(t)
			other := retentionSeed(t, &s.journal, db.Store, "other", journalFixture, time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond))
			hitMetadata(t, db.Store, other, journalFixture)
			otherPath := filepath.Join(s.path, cacheFinalName(other))
			stallAbortFails(t, s, db, p, row)
			if tc == "read-refused" {
				db.pending = func(context.Context) (store.MediaCacheEntry, error) {
					return store.MediaCacheEntry{}, errors.New("synthetic read failure")
				}
			}
			got, err := hitCall(t, s, other)
			if err != nil || got != otherPath || p.calls != 1 {
				t.Fatalf("unrelated hit path=%q calls=%d err=%v", got, p.calls, err)
			}
			if !s.journal.blocked || !s.journal.retry || s.journal.unknown || s.journal.key != row.Key {
				t.Fatalf("failed retry changed the blocker: blocked=%v retry=%v unknown=%v key=%v",
					s.journal.blocked, s.journal.retry, s.journal.unknown, s.journal.key)
			}
			if got, err := hitCall(t, s, row); got != "" || !errors.Is(err, downloadapi.LocalIO) || p.calls != 1 {
				t.Fatalf("blocked fill path=%q calls=%d err=%v", got, p.calls, err)
			}
			db.update, db.pending = nil, nil
			if got, err := hitCall(t, s, row); err != nil || got != path || p.calls != 2 || s.journal.blocked {
				t.Fatalf("retried fill path=%q calls=%d blocked=%v err=%v", got, p.calls, s.journal.blocked, err)
			}
		})
	}
}

// A committed replacement whose rollback cleanup failed is finished by the
// next call, while the new file stays available.
func TestDownloadRetryFinishesReplacementCleanup(t *testing.T) {
	s, db, port, old, path := hitFixture(t)
	const data = "replacement synthetic attachment"
	hitMetadata(t, db.Store, old, data)
	port.data = data
	db.update = func(ctx context.Context, before, after store.MediaCacheEntry) error {
		if before.State == store.CacheReady && before.Previous == old.Object {
			return store.ErrDiskLow
		}
		return db.Store.UpdateMediaCache(ctx, before, after)
	}
	if got, err := hitCall(t, s, old); got != path || err != nil || port.calls != 1 {
		t.Fatalf("replacement path=%q calls=%d err=%v", got, port.calls, err)
	}
	if !s.journal.blocked || !s.journal.retry || s.journal.key != (store.MediaCacheKey{}) {
		t.Fatalf("refused cleanup: blocked=%v retry=%v key=%v", s.journal.blocked, s.journal.retry, s.journal.key)
	}
	db.update = nil
	if got, err := hitCall(t, s, old); got != path || err != nil || port.calls != 1 || s.journal.blocked || s.journal.retry {
		t.Fatalf("retried cleanup path=%q calls=%d blocked=%v err=%v", got, port.calls, s.journal.blocked, err)
	}
	row, err := db.MediaCacheEntry(t.Context(), old.Key)
	if err != nil || row.Previous != (store.MediaCacheObject{}) {
		t.Fatalf("rollback charge kept: %+v %v", row, err)
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected work names: %v, %v", entries, err)
	}
}

// A failed startup recovery is not retried by requests; it waits for the
// operator and a restart.
func TestDownloadStartupFailureNotRetried(t *testing.T) {
	s, db, p, row, _ := stallFixture(t)
	p.stall = false
	reads := 0
	db.pending = func(ctx context.Context) (store.MediaCacheEntry, error) {
		reads++
		return store.MediaCacheEntry{}, errors.New("synthetic read failure")
	}
	if err := s.journal.recoverStartup(t.Context()); err == nil {
		t.Fatal("startup recovery succeeded")
	}
	if !s.journal.blocked || s.journal.retry {
		t.Fatalf("startup blocker: blocked=%v retry=%v", s.journal.blocked, s.journal.retry)
	}
	before := reads
	for range 2 {
		if got, err := hitCall(t, s, row); got != "" || !errors.Is(err, downloadapi.LocalIO) {
			t.Fatalf("fill after failed startup path=%q err=%v", got, err)
		}
	}
	if reads != before || p.calls != 0 {
		t.Fatalf("request retried startup recovery: reads=%d->%d calls=%d", before, reads, p.calls)
	}
}

// An abort that starts after its own deadline cannot try at all; the next call
// must still retry it rather than refuse fills until restart.
func TestDownloadAbortPastDeadlineRetried(t *testing.T) {
	s, _, p, row, path := stallFixture(t)
	admitted := time.Now().Add(-(cacheDownloadTime - cacheAbortTime - 300*time.Millisecond))
	p.after = func() {
		// A blocking call that overruns the cleanup deadline too.
		time.Sleep(time.Until(admitted.Add(cacheDownloadTime + 200*time.Millisecond)))
	}
	if got, err := s.Download(t.Context(), row.Key.ChatJID, row.Key.MessageID, admitted); got != "" || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("overrun fill path=%q err=%v", got, err)
	}
	if !s.journal.blocked || !s.journal.retry {
		t.Fatalf("overrun abort: blocked=%v retry=%v", s.journal.blocked, s.journal.retry)
	}
	p.after, p.stall = nil, false
	got, err := hitCall(t, s, row)
	if err != nil || got != path || p.calls != 2 || s.journal.blocked || s.journal.retry {
		t.Fatalf("retried fill path=%q calls=%d blocked=%v err=%v", got, p.calls, s.journal.blocked, err)
	}
	stallAssertCleanStage(t, s)
}

func stallAssertCleanStage(t *testing.T, s *DownloadService) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(s.path, private.CacheStageName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stage file left behind: %v", err)
	}
}
