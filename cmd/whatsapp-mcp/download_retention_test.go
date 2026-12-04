package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/lock"
	"github.com/tiger-seo/whatsapp-mcp/internal/media"
	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

type stdioRetentionStore struct {
	media.DownloadStore
	batches atomic.Int32
	enter   chan context.Context
	resume  chan struct{}
}

func (s *stdioRetentionStore) ListMediaCache(ctx context.Context, cursor store.MediaCacheCursor) ([]store.MediaCacheListRow, error) {
	if s.batches.Add(1) == 2 && s.enter != nil {
		s.enter <- ctx
		<-s.resume
		return nil, errors.New("synthetic sweep failure")
	}
	return s.DownloadStore.ListMediaCache(ctx, cursor)
}

func TestDownloadRetentionStdio(t *testing.T) {
	const chat = "491511000001@s.whatsapp.net"
	for _, mode := range []string{"omitted", "zero", "enabled", "denied", "drain"} {
		t.Run(mode, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(privateDir(t))
			if err != nil {
				t.Fatal(err)
			}
			root, err := private.OpenCacheRoot(dir)
			if errors.Is(err, private.ErrCacheUnsupported) {
				t.Skip("test filesystem not admitted")
			}
			if err != nil {
				t.Fatal(err)
			}
			_ = root.Close()
			ctx := t.Context()
			st, err := store.Open(ctx, dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close(ctx)
			base := time.Now().UTC().Truncate(time.Microsecond)
			var age, cadence atomic.Int64
			clock := func() time.Time { return base.Add(time.Duration(age.Load())) }
			owner := &downloadStdioOwner{scriptedOwner: newScriptedOwner()}
			seed := media.OpenDownloads(ctx, media.DownloadOptions{Enabled: true, DataDir: dir, Store: st, Port: owner, CacheNow: clock})
			defer seed.Close()
			paths := map[string]string{}
			writeMessage := func(id, direct string) {
				t.Helper()
				data := "synthetic attachment: image"
				n, hash := int64(len(data)), sha256.Sum256([]byte(data))
				if err := st.StoreMessage(ctx, store.Message{ChatJID: chat, SenderJID: chat, ID: id, Time: base, MediaType: "image",
					Media: store.MediaMeta{DirectPath: direct, FileLength: &n, FileSHA256: hash[:], FileEncSHA256: hash[:], MediaKey: hash[:]}}); err != nil {
					t.Fatal(err)
				}
			}
			ids := []string{"startup", "refresh", "unavailable", "unsafe"}
			if mode == "denied" {
				for i := range 14 {
					ids = append(ids, fmt.Sprintf("00-%02d", i))
				}
			}
			for _, id := range ids {
				age.Store(int64(-23 * time.Hour))
				if id == "startup" {
					age.Store(int64(-24 * time.Hour))
				}
				writeMessage(id, "/fixture")
				path, err := seed.Download(ctx, chat, id, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				paths[id] = path
			}
			if err := seed.Close(); err != nil {
				t.Fatal(err)
			}
			writeMessage("unavailable", "/expired")
			if mode == "enabled" {
				if err := os.WriteFile(paths["unsafe"], []byte("synthetic attachment: imagE"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := st.Close(ctx); err != nil {
				t.Fatal(err)
			}
			age.Store(0)
			owner.started.Store(0)
			oldOwner, oldOpen := newOwner, openStdioDownloads
			defer func() { newOwner, openStdioDownloads = oldOwner, oldOpen }()
			newOwner = func(ownerDeps) (*ownerHandle, error) { return &ownerHandle{owner: owner}, nil }
			wrapped := &stdioRetentionStore{}
			var unblock func()
			openStdioDownloads = func(ctx context.Context, opts media.DownloadOptions) *media.DownloadService {
				opts.CacheNow = clock
				opts.SweepNow = func() time.Time { return time.Now().Add(time.Duration(cadence.Load())) }
				wrapped.DownloadStore = opts.Store
				opts.Store = wrapped
				return media.OpenDownloads(ctx, opts)
			}
			if mode == "drain" {
				wrapped.enter, wrapped.resume = make(chan context.Context, 1), make(chan struct{})
				unblock = sync.OnceFunc(func() { close(wrapped.resume) })
			}
			args := []string{"stdio", "--data-dir", dir, fmt.Sprintf("--media-download-enabled=%t", mode != "denied")}
			switch mode {
			case "zero":
				args = append(args, "--media-retention-days=0")
			case "omitted":
				t.Setenv("WHATSAPP_MCP_MEDIA_RETENTION_DAYS", "")
			default:
				args = append(args, "--media-retention-days=1")
			}
			p := nativeDownloadPeer(t)
			var stderr bytes.Buffer
			done := make(chan int, 1)
			go func() { done <- run(args, p.stdin, p.stdout, &stderr, nil) }()
			defer func() {
				if unblock != nil {
					unblock()
				}
				_ = p.input.Close()
				if code := awaitStdio(t, done, "stdio exit"); code != exitOK {
					t.Errorf("exit %d: %s", code, stderr.String())
				}
				_ = p.stdout.Close()
				for extra := range p.frames {
					t.Errorf("unexpected stdout: %q", extra)
				}
				if log := stderr.String(); strings.Contains(log, "sweep_succeeded") || strings.Contains(log, chat) || strings.Contains(log, "synthetic sweep failure") {
					t.Errorf("unexpected diagnostics: %s", log)
				} else if mode == "drain" && !strings.Contains(log, "download_cache_sweep_failed") {
					t.Error("sweep failure was not reported")
				}
				requireReleasedLock(t, dir)
			}()
			p.initialize(t)
			callID := 10
			callTool := func(params string) []byte {
				t.Helper()
				for deadline := time.Now().Add(5 * time.Second); ; {
					callID++
					p.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":%s}`, callID, params))
					reply := p.reply(t, callID)
					// A reply can reach the peer before the response guard returns
					// its credit. Do not retry a busy result from the cache itself.
					if !bytes.Contains(reply, []byte(`"message":"Server is busy; retry later"`)) || time.Now().After(deadline) {
						return reply
					}
					time.Sleep(time.Millisecond)
				}
			}
			call := func(id string, want downloadapi.Code) {
				t.Helper()
				reply := callTool(fmt.Sprintf(`{"name":"download_media","arguments":{"chat_jid":%q,"message_id":%q}}`, chat, id))
				var result struct {
					IsError           bool
					StructuredContent struct {
						Path  string `json:"file_path"`
						Error struct{ Code downloadapi.Code }
					}
				}
				if err := json.Unmarshal(reply, &result); err != nil {
					t.Fatal(err)
				}
				path := paths[id]
				if want != "" {
					path = ""
				}
				if got := result.StructuredContent; result.IsError != (want != "") || got.Error.Code != want || got.Path != path {
					t.Fatalf("%s: %+v, wanted code %q and path %q", id, result, want, path)
				}
			}
			readMessages := func() {
				t.Helper()
				if reply := callTool(`{"name":"list_messages","arguments":{}}`); !bytes.Contains(reply, []byte(`"id":"startup"`)) || bytes.Contains(reply, []byte(`"isError":true`)) {
					t.Fatalf("message read affected: %s", reply)
				}
			}
			if mode == "omitted" || mode == "zero" {
				call("startup", "")
				if owner.started.Load() != 0 {
					t.Fatal("old entry was not reused with age retention off")
				}
				return
			}
			wantAbsent(t, paths["startup"])
			readMessages()
			age.Store(int64(time.Hour))
			if mode == "enabled" {
				call("refresh", "")
				call("refresh", "")
				call("unavailable", downloadapi.AttachmentUnavailable)
				wantAbsent(t, paths["unavailable"])
				call("unsafe", downloadapi.LocalIO)
				if got, err := os.ReadFile(paths["unsafe"]); string(got) != "synthetic attachment: imagE" || err != nil || owner.started.Load() != 2 {
					t.Fatalf("unsafe file or fetch count changed: %v, %d", err, owner.started.Load())
				}
				return
			}
			if mode == "denied" {
				call("unavailable", downloadapi.DownloadDisabled)
				deadline := time.Now().Add(10 * time.Second)
				for {
					_, err := os.Stat(paths["unavailable"])
					if errors.Is(err, os.ErrNotExist) {
						break
					}
					if err != nil || time.Now().After(deadline) {
						t.Fatalf("continuation did not remove expired file: %v", err)
					}
					time.Sleep(time.Millisecond)
				}
				readMessages()
			} else {
				cadence.Store(int64(5 * time.Minute))
				// The first request latches the newly due batch; the worker
				// then holds admission in the blocked listing.
				call("refresh", downloadapi.Busy)
				work := awaitStdio(t, wrapped.enter, "blocked sweep")
				call("refresh", downloadapi.Busy)
				readMessages()
				_ = p.input.Close()
				awaitStdio(t, work.Done(), "sweep cancellation")
				if other, err := lock.Acquire(dir); err == nil {
					_ = other.Release()
					t.Fatal("data lock released before sweep returned")
				}
				unblock()
			}
			if owner.started.Load() != 0 || owner.requestN.Load() != 0 {
				t.Fatal("denial or contention reached account")
			}
		})
	}
}
