//go:build windows || linux || darwin

package media

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

type hitStore struct {
	*store.Store
	read    func(context.Context, string, string) (store.MessageView, store.MediaMeta, error)
	update  func(context.Context, store.MediaCacheEntry, store.MediaCacheEntry) error
	pending func(context.Context) (store.MediaCacheEntry, error)
}

func (s *hitStore) PendingMediaCache(ctx context.Context) (store.MediaCacheEntry, error) {
	if s.pending != nil {
		return s.pending(ctx)
	}
	return s.Store.PendingMediaCache(ctx)
}

func (s *hitStore) MediaInfo(ctx context.Context, chat, id string) (store.MessageView, store.MediaMeta, error) {
	if s.read != nil {
		return s.read(ctx, chat, id)
	}
	return s.Store.MediaInfo(ctx, chat, id)
}

func (s *hitStore) UpdateMediaCache(ctx context.Context, before, after store.MediaCacheEntry) error {
	if s.update != nil {
		return s.update(ctx, before, after)
	}
	return s.Store.UpdateMediaCache(ctx, before, after)
}

type hitPort struct {
	ctx   context.Context
	data  string
	err   error
	calls int
	after func()
}

func (p *hitPort) AcquireDownload(ctx context.Context) (downloadapi.Lease, error) {
	p.ctx = ctx
	p.calls++
	return p, nil
}
func (p *hitPort) Context() context.Context { return p.ctx }
func (p *hitPort) Release()                 {}
func (p *hitPort) Download(_ downloadapi.Source, stage downloadapi.Stage) error {
	if p.after != nil {
		defer p.after()
	}
	if p.err != nil {
		return p.err
	}
	if err := stage.Reset(); err != nil {
		return err
	}
	if _, err := stage.Write([]byte(p.data)); err != nil {
		return err
	}
	return stage.Truncate(int64(len(p.data)))
}

func hitFixture(t *testing.T) (*DownloadService, *hitStore, *hitPort, store.MediaCacheEntry, string) {
	return hitFixtureChat(t, "491511000001@s.whatsapp.net")
}

func hitFixtureChat(t *testing.T, chat string) (*DownloadService, *hitStore, *hitPort, store.MediaCacheEntry, string) {
	t.Helper()
	return hitFixtureAt(t, journalTestDir(t), chat, time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond))
}

func hitFixtureAt(t *testing.T, dir, chat string, at time.Time) (*DownloadService, *hitStore, *hitPort, store.MediaCacheEntry, string) {
	t.Helper()
	j, db, root := journalTestOpen(t, dir)
	if err := j.recoverStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	op := journalTestOp(t, j)
	row := journalRow()
	row.Key.ChatJID = chat
	row.Digest = cacheKeyDigest(row.Key)
	journalSeed(t, db, op, row)
	cluster, _ := root.AllocationGeometry()
	if _, err := j.reserve(op, store.MediaCacheEntry{}, row, cluster); err != nil {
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
	if err := j.publish(op, row, f, at); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	op.release()
	row.State, row.Object.CachedAt = store.CacheReady, at
	d := &hitStore{Store: db}
	p := &hitPort{data: journalFixture}
	s := OpenDownloads(t.Context(), DownloadOptions{Enabled: true, DataDir: dir, Store: d, Port: p})
	t.Cleanup(func() { _ = s.Close() })
	if s.root == nil {
		t.Fatal(s.rootErr)
	}
	return s, d, p, row, filepath.Join(dir, "downloads", cacheFinalName(row))
}

func TestDownloadHitLIDMergeDoesNotReassign(t *testing.T) {
	for _, collision := range []bool{false, true} {
		t.Run(map[bool]string{false: "merge", true: "collision"}[collision], func(t *testing.T) {
			s, db, port, row, oldPath := hitFixtureChat(t, "12345@lid")
			hitMetadata(t, db.Store, row, journalFixture)
			phone := row
			phone.Key.ChatJID = "491511000001@s.whatsapp.net"
			if collision {
				hitMetadata(t, db.Store, phone, journalFixture)
			}
			if err := db.MergeLID(t.Context(), row.Key.ChatJID, phone.Key.ChatJID); err != nil {
				t.Fatal(err)
			}
			got, err := hitCall(t, s, phone)
			if err != nil || got == "" || got == oldPath || port.calls != 1 {
				t.Errorf("merged path=%q old=%q calls=%d err=%v", got, oldPath, port.calls, err)
			}
			old, err := db.MediaCacheEntry(t.Context(), row.Key)
			if err != nil || old != row {
				t.Errorf("LID cache reassigned: %+v %v", old, err)
			}
			data, err := os.ReadFile(oldPath)
			if err != nil || string(data) != journalFixture {
				t.Errorf("LID file changed: %q %v", data, err)
			}
		})
	}
}

func hitCall(t *testing.T, s *DownloadService, row store.MediaCacheEntry) (string, error) {
	t.Helper()
	return s.Download(t.Context(), row.Key.ChatJID, row.Key.MessageID, time.Now())
}

func hitMetadata(t *testing.T, db *store.Store, row store.MediaCacheEntry, data string) {
	t.Helper()
	hash := sha256.Sum256([]byte(data))
	n := int64(len(data))
	err := db.StoreMessage(t.Context(), store.Message{ChatJID: row.Key.ChatJID, SenderJID: row.Key.ChatJID,
		ID: row.Key.MessageID, Time: time.Now(), MediaType: row.Key.MediaType,
		Media: store.MediaMeta{FileSHA256: hash[:], FileLength: &n, DirectPath: "/synthetic", MediaKey: make([]byte, 32), FileEncSHA256: make([]byte, 32)}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDownloadHitReuseAndCurrentMetadata(t *testing.T) {
	for _, tc := range []string{"unchanged", "transport-only", "malformed-hash", "changed-hash", "changed-length"} {
		t.Run(tc, func(t *testing.T) {
			s, db, port, row, path := hitFixture(t)
			view, meta, err := db.Store.MediaInfo(t.Context(), row.Key.ChatJID, row.Key.MessageID)
			if err != nil {
				t.Fatal(err)
			}
			switch tc {
			case "transport-only":
				meta.DirectPath, meta.MediaKey, meta.FileEncSHA256 = "/changed", nil, nil
				meta.FileLength = nil
			case "malformed-hash":
				meta.FileSHA256 = []byte{1}
			case "changed-hash":
				h := sha256.Sum256([]byte("different"))
				meta.FileSHA256 = h[:]
			case "changed-length":
				n := row.Object.Bytes + 1
				meta.FileLength = &n
			}
			db.read = func(context.Context, string, string) (store.MessageView, store.MediaMeta, error) {
				return view, meta, nil
			}
			got, err := hitCall(t, s, row)
			switch tc {
			case "unchanged", "transport-only":
				if err != nil || got != path || port.calls != 0 {
					t.Fatalf("hit path=%q calls=%d err=%v", got, port.calls, err)
				}
			case "malformed-hash":
				if got != "" || !errors.Is(err, downloadapi.InvalidMediaInfo) {
					t.Fatalf("malformed path=%q err=%v", got, err)
				}
			default:
				if got == path || err == nil {
					t.Fatalf("stale file returned: %q, %v", got, err)
				}
			}
			if saved, e := db.MediaCacheEntry(t.Context(), row.Key); e != nil || saved != row {
				t.Fatalf("old row changed: %+v %v", saved, e)
			}
		})
	}
}

func TestDownloadHitUnsafeOrCorrupt(t *testing.T) {
	for _, tc := range []string{"oversized", "altered", "hardlink", "substituted"} {
		t.Run(tc, func(t *testing.T) {
			s, _, port, row, path := hitFixture(t)
			switch tc {
			case "oversized":
				if err := os.WriteFile(path, []byte(journalFixture+"x"), 0600); err != nil {
					t.Fatal(err)
				}
			case "altered":
				if err := os.WriteFile(path, []byte("X"+journalFixture[1:]), 0600); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(path, path+".link"); err != nil {
					t.Skipf("hard links unavailable: %v", err)
				}
			case "substituted":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("unrelated"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			got, err := hitCall(t, s, row)
			want := downloadapi.VerificationFailed
			if tc == "hardlink" || tc == "substituted" {
				want = downloadapi.LocalIO
			}
			if got != "" || !errors.Is(err, want) || port.calls != 0 {
				t.Errorf("unsafe path=%q calls=%d err=%v, want %v", got, port.calls, err, want)
			}
			after, e := os.ReadFile(path)
			if e != nil || string(after) != string(before) {
				t.Fatalf("unsafe file modified: %v", e)
			}
		})
	}
}

func TestDownloadHitMissingReconcilesAndRefetches(t *testing.T) {
	s, db, port, row, path := hitFixture(t)
	hitMetadata(t, db.Store, row, journalFixture)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	got, err := hitCall(t, s, row)
	if err != nil || got != path || port.calls != 1 {
		t.Fatalf("refetch path=%q calls=%d err=%v", got, port.calls, err)
	}
	if data, e := os.ReadFile(path); e != nil || string(data) != journalFixture {
		t.Fatalf("refetched file: %q %v", data, e)
	}
}

func TestDownloadHitAssociationRecheck(t *testing.T) {
	for _, tc := range []string{"changed", "disappeared"} {
		t.Run(tc, func(t *testing.T) {
			s, db, port, row, _ := hitFixture(t)
			view, meta, err := db.Store.MediaInfo(t.Context(), row.Key.ChatJID, row.Key.MessageID)
			if err != nil {
				t.Fatal(err)
			}
			reads := 0
			db.read = func(context.Context, string, string) (store.MessageView, store.MediaMeta, error) {
				reads++
				if reads > 1 {
					if tc == "disappeared" {
						return store.MessageView{}, store.MediaMeta{}, store.ErrNotFound
					}
					h := sha256.Sum256([]byte("new association"))
					meta.FileSHA256 = h[:]
				}
				return view, meta, nil
			}
			got, err := hitCall(t, s, row)
			want := downloadapi.MediaChanged
			if tc == "disappeared" {
				want = downloadapi.MessageNotFound
			}
			if got != "" || !errors.Is(err, want) || reads < 2 || port.calls != 0 {
				t.Fatalf("association path=%q reads=%d calls=%d err=%v", got, reads, port.calls, err)
			}
		})
	}
}

func TestDownloadReplacementFailurePreservesOld(t *testing.T) {
	for _, tc := range []string{"fetch-failure", "commit-failure", "cancel", "second-change", "disappeared", "ambiguous-commit"} {
		t.Run(tc, func(t *testing.T) {
			s, db, port, row, path := hitFixture(t)
			const replacement = "replacement synthetic attachment"
			hitMetadata(t, db.Store, row, replacement)
			port.data = replacement
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch tc {
			case "fetch-failure":
				port.err = downloadapi.AttachmentUnavailable
			case "cancel":
				port.after = cancel
			case "second-change":
				port.after = func() { hitMetadata(t, db.Store, row, journalFixture) }
			case "disappeared":
				db.update = func(ctx context.Context, before, after store.MediaCacheEntry) error {
					if before.State == store.CacheVerified && after.State == store.CacheReady && after.Previous == row.Object {
						return store.ErrNotFound
					}
					return db.Store.UpdateMediaCache(ctx, before, after)
				}
			case "commit-failure", "ambiguous-commit":
				db.update = func(ctx context.Context, before, after store.MediaCacheEntry) error {
					if before.State == store.CacheVerified && after.State == store.CacheReady && before.Previous != (store.MediaCacheObject{}) && after.Previous == before.Previous {
						if tc == "ambiguous-commit" {
							if err := db.Store.UpdateMediaCache(ctx, before, after); err != nil {
								return err
							}
						}
						return errors.New("synthetic commit failure")
					}
					return db.Store.UpdateMediaCache(ctx, before, after)
				}
			}
			got, err := s.Download(ctx, row.Key.ChatJID, row.Key.MessageID, time.Now())
			if got != "" || err == nil || port.calls != 1 {
				t.Errorf("replacement path=%q calls=%d err=%v", got, port.calls, err)
			}
			if tc == "second-change" && !errors.Is(err, downloadapi.MediaChanged) {
				t.Errorf("replacement race returned %v, want media_changed", err)
			}
			if tc == "disappeared" && !errors.Is(err, downloadapi.MessageNotFound) {
				t.Errorf("replacement disappearance returned %v, want message_not_found", err)
			}
			if tc == "ambiguous-commit" {
				if err := s.journal.recoverStartup(t.Context()); err != nil {
					t.Fatalf("recover committed replacement: %v", err)
				}
				saved, e := db.MediaCacheEntry(t.Context(), row.Key)
				want := sha256.Sum256([]byte(replacement))
				if e != nil || saved.State != store.CacheReady || saved.Object.Hash != want || saved.Previous != (store.MediaCacheObject{}) {
					t.Errorf("ambiguous committed row: %+v %v", saved, e)
				}
				data, e := os.ReadFile(path)
				if e != nil || string(data) != replacement {
					t.Errorf("ambiguous committed file: %q %v", data, e)
				}
				return
			}
			saved, e := db.MediaCacheEntry(t.Context(), row.Key)
			if e != nil || saved != row {
				t.Errorf("old row/timestamp lost: %+v %v", saved, e)
			}
			data, e := os.ReadFile(path)
			if e != nil || string(data) != journalFixture {
				t.Errorf("old file lost: %q %v", data, e)
			}
			if tc == "second-change" {
				if got, err := hitCall(t, s, row); got != path || err != nil || port.calls != 1 {
					t.Errorf("restored current entry did not hit: path=%q calls=%d err=%v", got, port.calls, err)
				}
			}
		})
	}
}

func TestDownloadReplacementCommitsAndReuses(t *testing.T) {
	for _, refuseCleanup := range []bool{false, true} {
		t.Run(map[bool]string{false: "cleaned", true: "cleanup-refused"}[refuseCleanup], func(t *testing.T) {
			s, db, port, old, path := hitFixture(t)
			const data = "replacement synthetic attachment"
			hitMetadata(t, db.Store, old, data)
			port.data = data
			if refuseCleanup {
				db.update = func(ctx context.Context, before, after store.MediaCacheEntry) error {
					if before.State == store.CacheReady && before.Previous == old.Object {
						return store.ErrDiskLow
					}
					return db.Store.UpdateMediaCache(ctx, before, after)
				}
			}
			for range 2 {
				if got, err := hitCall(t, s, old); got != path || err != nil || port.calls != 1 {
					t.Fatalf("replacement or subsequent hit: path=%q calls=%d err=%v", got, port.calls, err)
				}
			}
			row, err := db.MediaCacheEntry(t.Context(), old.Key)
			if err != nil || !row.Object.CachedAt.After(old.Object.CachedAt) || row.Object.Hash != sha256.Sum256([]byte(data)) {
				t.Fatalf("new ready object not committed: %v", err)
			}
			if (row.Previous == old.Object) != refuseCleanup {
				t.Fatal("rollback charge disagrees with cleanup outcome")
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != data {
				t.Fatalf("wrong retained bytes: %v", err)
			}
			if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
				t.Fatalf("unexpected work names: %v, %v", entries, err)
			}
		})
	}
}

const replacementCrashData = "replacement crash fixture"

func replacementCrashTime() time.Time { return time.Unix(1800000000, 0).UTC() }

type replacementCrashFiles struct {
	cacheJournalFiles
	point string
}

func (f replacementCrashFiles) MoveCacheFile(file *os.File, from, to string, proof [80]byte) error {
	if err := f.cacheJournalFiles.MoveCacheFile(file, from, to, proof); err != nil {
		return err
	}
	if (f.point == "old-moved" && to == private.CacheRollbackName) || (f.point == "new-moved" && from == private.CacheStageName) {
		journalCheckpoint()
	}
	return nil
}

func TestDownloadReplacementCrashChild(t *testing.T) {
	point := os.Getenv("WA_CACHE_REPLACEMENT_CRASH")
	if point == "" {
		return
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	s, db, port, old, _ := hitFixtureAt(t, dir, journalRow().Key.ChatJID, replacementCrashTime())
	hitMetadata(t, db.Store, old, replacementCrashData)
	port.data = replacementCrashData
	s.journal.files = replacementCrashFiles{s.journal.files, point}
	db.update = func(ctx context.Context, before, after store.MediaCacheEntry) error {
		commit := before.State == store.CacheVerified && after.State == store.CacheReady && after.Previous == old.Object
		if commit && point == "before-commit" {
			journalCheckpoint()
		}
		err := db.Store.UpdateMediaCache(ctx, before, after)
		if err == nil && commit && point == "after-commit" {
			journalCheckpoint()
		}
		return err
	}
	_, err = hitCall(t, s, old)
	t.Fatalf("missed replacement checkpoint: %v", err)
}

func TestDownloadReplacementProcessReplay(t *testing.T) {
	for _, point := range []string{"old-moved", "new-moved", "before-commit", "after-commit"} {
		t.Run(point, func(t *testing.T) {
			dir := journalTestDir(t)
			root, err := private.OpenCacheRoot(filepath.Join(dir, "downloads"))
			if errors.Is(err, private.ErrCacheUnsupported) {
				t.Skip("temporary directory is not on an admitted cache filesystem")
			}
			if err != nil {
				t.Fatal(err)
			}
			_ = root.Close()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestDownloadReplacementCrashChild$")
			cmd.Dir, cmd.Stderr = dir, os.Stderr
			cmd.Env = append(os.Environ(), "WA_CACHE_REPLACEMENT_CRASH="+point)
			pipe, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			line, readErr := bufio.NewReader(io.LimitReader(pipe, 4096)).ReadString('\n')
			killErr, waitErr := cmd.Process.Kill(), cmd.Wait()
			if readErr != nil || line != "journal-checkpoint\n" || killErr != nil || waitErr == nil || ctx.Err() != nil {
				t.Fatalf("checkpoint %q: read=%v kill=%v wait=%v context=%v", line, readErr, killErr, waitErr, ctx.Err())
			}
			j, db, _ := journalTestOpen(t, dir)
			key := journalRow().Key
			pending, err := db.PendingMediaCache(t.Context())
			if err != nil || pending.Previous.CachedAt != replacementCrashTime() || pending.Object.Allocation <= 0 || pending.Previous.Allocation <= 0 {
				t.Fatalf("replacement charges not durable at %s: %v", point, err)
			}
			if err := j.recoverStartup(t.Context()); err != nil {
				t.Fatal(err)
			}
			obj, data := pending.Previous, journalFixture
			if point == "after-commit" {
				obj, data = pending.Object, replacementCrashData
			}
			row, err := db.MediaCacheEntry(t.Context(), key)
			if err != nil || row.State != store.CacheReady || row.Object != obj || row.Previous != (store.MediaCacheObject{}) {
				t.Fatalf("wrong ready object after %s: %v", point, err)
			}
			rootPath := filepath.Join(dir, "downloads")
			files, err := os.ReadDir(rootPath)
			if err != nil || len(files) != 1 {
				t.Fatalf("files after replay: %v %v", files, err)
			}
			if got, err := os.ReadFile(filepath.Join(rootPath, cacheFinalName(row))); err != nil || string(got) != data {
				t.Fatalf("wrong retained bytes after %s: %v", point, err)
			}
		})
	}
}
