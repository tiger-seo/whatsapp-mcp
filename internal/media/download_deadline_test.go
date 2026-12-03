//go:build windows || linux || darwin

package media

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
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
	for _, tc := range []string{"missing", "not-a-directory"} {
		t.Run(tc, func(t *testing.T) {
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
			var log bytes.Buffer
			s := OpenDownloads(t.Context(), DownloadOptions{DataDir: dir, Store: db, RetentionDays: 1,
				Log: slog.New(slog.NewTextHandler(&log, nil))})
			t.Cleanup(func() { _ = s.Close() })
			warned := strings.Contains(log.String(), "download_cache_recovery_failed")
			if s.rootErr == nil || warned != (tc == "not-a-directory") {
				t.Fatalf("rootErr=%v log=%q", s.rootErr, log.String())
			}
		})
	}
}
