package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media"
	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

type cacheMCPStore struct {
	*downloadTestStore
	maintenance func(context.Context)
}

func (s cacheMCPStore) ListMediaCache(ctx context.Context, cursor store.MediaCacheCursor) ([]store.MediaCacheListRow, error) {
	s.maintenance(ctx)
	return s.Store.ListMediaCache(ctx, cursor)
}

type cacheMCPPort func(context.Context) (downloadapi.Lease, error)

func (f cacheMCPPort) AcquireDownload(ctx context.Context) (downloadapi.Lease, error) { return f(ctx) }

type cacheMCPLease struct {
	downloadTestLease
	data []byte
}

func (l cacheMCPLease) Download(_ downloadapi.Source, stage downloadapi.Stage) error {
	if err := stage.Reset(); err != nil {
		return err
	}
	if _, err := stage.Write(l.data); err != nil {
		return err
	}
	return stage.Truncate(int64(len(l.data)))
}

func TestDownloadCacheGuardedReuse(t *testing.T) {
	const otherChat = "15550100002@s.whatsapp.net"
	const id = "same-message"
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "private")
	rootPath := filepath.Join(dir, "downloads")
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := private.MkdirAll(rootPath); err != nil {
		t.Fatal(err)
	}
	root, err := private.OpenCacheRoot(rootPath)
	if errors.Is(err, private.ErrCacheUnsupported) {
		t.Skip("test filesystem not admitted")
	}
	if err != nil {
		t.Fatal(err)
	}
	_ = root.Close()
	st, err := store.Open(t.Context(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	data := [][]byte{bytes.Repeat([]byte{0xa5}, 1<<20), []byte("second synthetic attachment")}
	now := time.Now()
	for i, chat := range []string{sendPeerJID, otherChat} {
		n, h := int64(len(data[i])), sha256.Sum256(data[i])
		err := st.StoreMessage(t.Context(), store.Message{ChatJID: chat, SenderJID: chat, ID: id,
			Time: now, MediaType: "document", Media: store.MediaMeta{DirectPath: "/fixture", FileLength: &n,
				FileSHA256: h[:], FileEncSHA256: h[:], MediaKey: h[:], FileName: `../../outside\evil.exe`}})
		if err != nil {
			t.Fatal(err)
		}
	}
	var admissions atomic.Int32
	var offline atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	port := cacheMCPPort(func(ctx context.Context) (downloadapi.Lease, error) {
		n := admissions.Add(1)
		if offline.Load() || n > 2 {
			return nil, downloadapi.ConnectionUnavailable
		}
		if n == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return cacheMCPLease{downloadTestLease{ctx}, data[n-1]}, nil
	})
	var batches atomic.Int32
	var advance atomic.Bool
	active, finish := make(chan struct{}), make(chan struct{})
	db := cacheMCPStore{&downloadTestStore{Store: st}, func(ctx context.Context) {
		if batches.Add(1) == 2 {
			close(active)
			select {
			case <-finish:
			case <-ctx.Done():
			}
		}
	}}
	svc := media.OpenDownloads(t.Context(), media.DownloadOptions{Enabled: true, DataDir: dir, Store: db, Port: port,
		SweepNow: func() time.Time {
			if advance.Load() {
				return now.Add(5 * time.Minute)
			}
			return now
		}})
	t.Cleanup(func() { _ = svc.Close() })
	d := NewDiagnostics(&diagnosticWriter{}, slog.LevelInfo)
	t.Cleanup(func() { d.Finish() })
	r := &sendRig{t: t, server: NewServer(NewSDKErrorLatch(), d)}
	r.server.RegisterDownloadTool(svc)
	c, competing := r.client(), r.client()
	args := func(chat string) map[string]string { return map[string]string{"chat_jid": chat, "message_id": id} }
	wait := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("cache operation did not reach its synchronization point")
		}
	}
	checkBusy := func(chat string) {
		t.Helper()
		lookups, reads, writes, n := db.lookups.Load(), db.cacheReads.Load(), db.cacheWrites.Load(), admissions.Load()
		checkDownloadReply(t, call(t, competing, "download_media", args(chat)), downloadapi.Busy)
		if db.lookups.Load() != lookups || db.cacheReads.Load() != reads || db.cacheWrites.Load() != writes || admissions.Load() != n {
			t.Fatal("busy call reached lookup, cache or account")
		}
	}
	var warm toolReply
	warmed := make(chan struct{})
	go func() {
		defer close(warmed)
		warm = call(t, c, "download_media", args(sendPeerJID))
	}()
	wait(entered)
	checkBusy(sendPeerJID)
	checkBusy(otherChat)
	close(release)
	wait(warmed)
	checkDownloadReply(t, warm, "")
	path := warm.structured["file_path"].(string)
	checkPath := func(path string, data []byte) {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(b, data) || filepath.Dir(path) != rootPath || len(filepath.Base(path)) != 68 || filepath.Ext(path) != ".bin" {
			t.Fatalf("invalid cache fixture at %q: %v", path, err)
		}
	}
	checkPath(path, data[0])
	var fastest, slowest time.Duration
	var within int
	for i := range 20 {
		offline.Store(i >= 10)
		start := time.Now()
		reply := call(t, c, "download_media", args(sendPeerJID))
		elapsed := time.Since(start)
		if i == 0 || elapsed < fastest {
			fastest = elapsed
		}
		slowest = max(slowest, elapsed)
		if elapsed <= time.Second {
			within++
		}
		checkDownloadReply(t, reply, "")
		if reply.structured["file_path"] != path {
			t.Fatal("hit changed path")
		}
	}
	t.Logf("20 hits (10 offline): %d <= 1s, fastest %v, slowest %v", within, fastest, slowest)
	if within < 19 || admissions.Load() != 1 || batches.Load() != 1 {
		t.Fatal("hit timing, no-fetch or isolated maintenance condition failed")
	}
	advance.Store(true)
	checkBusy(sendPeerJID) // Latches the due batch before any request work.
	wait(active)
	checkBusy(sendPeerJID) // The batch now holds the slot.
	close(finish)
	for deadline := time.Now().Add(5 * time.Second); ; {
		reply := call(t, competing, "download_media", args(sendPeerJID))
		if reply.code() != string(downloadapi.Busy) || time.Now().After(deadline) {
			checkDownloadReply(t, reply, "")
			if reply.structured["file_path"] != path || admissions.Load() != 1 {
				t.Fatal("post-maintenance hit changed path or fetched")
			}
			break
		}
		time.Sleep(time.Millisecond)
	}
	offline.Store(false)
	second := call(t, c, "download_media", args(otherChat))
	checkDownloadReply(t, second, "")
	other := second.structured["file_path"].(string)
	if other == path {
		t.Fatal("distinct chats share a cache path")
	}
	checkPath(other, data[1])
	checkPath(path, data[0])
	entries, err := os.ReadDir(rootPath)
	if err != nil || len(entries) != 2 || admissions.Load() != 2 {
		t.Fatalf("extra cache artifacts or fetches: entries=%d admissions=%d err=%v", len(entries), admissions.Load(), err)
	}
}
