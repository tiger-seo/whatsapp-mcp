//go:build windows || linux || darwin

package media

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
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

const journalFixture = "synthetic attachment"

func journalRow() store.MediaCacheEntry {
	return store.MediaCacheEntry{
		Key:    store.MediaCacheKey{ChatJID: "491511000001@s.whatsapp.net", MessageID: "journal", MediaType: "image"},
		Digest: sha256.Sum256([]byte("journal")), State: store.CacheReserved,
		Object: store.MediaCacheObject{Bytes: int64(len(journalFixture)), Allocation: 1 << 20, Hash: sha256.Sum256([]byte(journalFixture))},
	}
}

func journalTestDir(t *testing.T) string {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "data")
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := private.MkdirAll(filepath.Join(dir, "downloads")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func journalTestOpen(t *testing.T, dir string) (*cacheJournal, *store.Store, *private.CacheRoot) {
	t.Helper()
	root, err := private.OpenCacheRoot(filepath.Join(dir, "downloads"))
	if errors.Is(err, private.ErrCacheUnsupported) {
		t.Skip("temporary directory is not on an admitted cache filesystem")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	db, err := store.Open(context.Background(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(context.Background()) })
	return &cacheJournal{db: db, files: root}, db, root
}

func journalTestOp(t *testing.T, j *cacheJournal) *cacheOperation {
	t.Helper()
	now := time.Now()
	op, err := j.slot.try(t.Context(), now, now.Add(cacheDownloadTime))
	if err != nil {
		t.Fatal(err)
	}
	return op
}

type journalTestStore struct {
	*store.Store
	update func(context.Context, store.MediaCacheEntry, store.MediaCacheEntry) error
}

func (d journalTestStore) UpdateMediaCache(ctx context.Context, before, after store.MediaCacheEntry) error {
	return d.update(ctx, before, after)
}

func TestDownloadCacheJournalUnknownCommitAndLowDisk(t *testing.T) {
	j, db, root := journalTestOpen(t, journalTestDir(t))
	if err := j.recoverStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	op := journalTestOp(t, j)
	defer op.release()
	row := journalRow()
	uncertain := errors.New("commit response lost")
	j.db = journalTestStore{db, func(ctx context.Context, before, after store.MediaCacheEntry) error {
		if err := db.UpdateMediaCache(ctx, before, after); err != nil {
			return err
		}
		return uncertain
	}}
	cluster, _ := root.AllocationGeometry()
	if _, err := j.reserve(op, store.MediaCacheEntry{}, row, cluster); err == nil {
		t.Fatal("reservation error lost")
	}
	if got, err := db.PendingMediaCache(t.Context()); err != nil || got != row {
		t.Fatalf("lost commit did not leave a durable reservation: %v", err)
	}
	if err := j.check(op, row.Key, false); err != downloadapi.LocalIO {
		t.Fatalf("unresolved hit: %v", err)
	}
	other := row.Key
	other.MessageID = "other"
	if err := j.check(op, other, false); err != nil {
		t.Fatalf("independent hit: %v", err)
	}
	if err := j.check(op, other, true); err != downloadapi.LocalIO {
		t.Fatalf("independent fill: %v", err)
	}

	j.db = db
	if err := j.abort(op, row.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := j.reserve(op, store.MediaCacheEntry{}, row, cluster); err != nil {
		t.Fatal(err)
	}
	f, staged, err := j.stage(op, row)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	j.db = journalTestStore{db, func(context.Context, store.MediaCacheEntry, store.MediaCacheEntry) error { return store.ErrDiskLow }}
	if err := j.abort(op, row.Key); !errors.Is(err, store.ErrDiskLow) {
		t.Fatalf("guard refusal: %v", err)
	}
	if got, err := db.PendingMediaCache(t.Context()); err != nil || got != staged {
		t.Fatalf("guard refusal lost charge: %v", err)
	}
	if f, err := root.OpenCacheFile(private.CacheStageName, staged.Object.Evidence, false); f != nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owned stage not removed: %v", err)
	}
	op.release()
	j.db = db
	if err := j.recoverStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PendingMediaCache(t.Context()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("replay did not release charge: %v", err)
	}
}

func journalSeed(t *testing.T, db *store.Store, op *cacheOperation, row store.MediaCacheEntry) {
	t.Helper()
	key, obj := row.Key, row.Object
	if err := db.StoreMessage(op.ctx, store.Message{ChatJID: key.ChatJID, SenderJID: key.ChatJID, ID: key.MessageID,
		Time: time.Now(), MediaType: key.MediaType, Media: store.MediaMeta{FileSHA256: obj.Hash[:], FileLength: &obj.Bytes}}); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadCacheJournalReplacementReplay(t *testing.T) {
	for _, checkpoint := range []string{"before-old-move", "old-moved", "new-moved", "commit", "restored-before-journal", "conflict"} {
		t.Run(checkpoint, func(t *testing.T) {
			dir := journalTestDir(t)
			j, db, root := journalTestOpen(t, dir)
			if err := j.recoverStartup(t.Context()); err != nil {
				t.Fatal(err)
			}
			op := journalTestOp(t, j)
			defer op.release()
			cluster, _ := root.AllocationGeometry()
			prepare := func(before, pending store.MediaCacheEntry, data string) (store.MediaCacheEntry, *os.File) {
				t.Helper()
				if _, err := j.reserve(op, before, pending, cluster); err != nil {
					t.Fatal(err)
				}
				f, row, err := j.stage(op, pending)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { f.Close() })
				if _, err := f.WriteString(data); err != nil {
					t.Fatal(err)
				}
				row, err = j.verify(op, row, f)
				if err != nil {
					t.Fatal(err)
				}
				journalSeed(t, db, op, row)
				return row, f
			}
			row, f := prepare(store.MediaCacheEntry{}, journalRow(), journalFixture)
			at := time.Now().UTC().Truncate(time.Microsecond)
			if err := j.publish(op, row, f, at); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			old := row
			old.State, old.Object.CachedAt = store.CacheReady, at
			const replacement = "different synthetic bytes"
			pending := journalRow()
			pending.Object.Bytes, pending.Object.Hash = int64(len(replacement)), sha256.Sum256([]byte(replacement))
			pending.Previous = old.Object
			row, f = prepare(old, pending, replacement)
			final := cacheFinalName(row)
			move := func(f *os.File, from, to string, proof [80]byte) {
				t.Helper()
				if err := root.MoveCacheFile(f, from, to, proof); err != nil {
					t.Fatal(err)
				}
			}
			if checkpoint != "before-old-move" {
				prior, err := root.OpenCacheFile(final, old.Object.Evidence, true)
				if err != nil {
					t.Fatal(err)
				}
				defer prior.Close()
				move(prior, final, private.CacheRollbackName, old.Object.Evidence)
				if checkpoint == "restored-before-journal" {
					if err := root.RemoveCacheFile(f, private.CacheStageName, row.Object.Evidence); err != nil {
						t.Fatal(err)
					}
					move(prior, private.CacheRollbackName, final, old.Object.Evidence)
				}
				if err := prior.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if checkpoint == "new-moved" || checkpoint == "commit" {
				move(f, private.CacheStageName, final, row.Object.Evidence)
			}
			if checkpoint == "conflict" {
				if err := os.WriteFile(filepath.Join(dir, "downloads", final), []byte("unrelated"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, wantData := old, journalFixture
			if checkpoint == "commit" {
				ready := row
				ready.State, ready.Object.CachedAt = store.CacheReady, at.Add(time.Second)
				if err := db.UpdateMediaCache(op.ctx, row, ready); err != nil {
					t.Fatal(err)
				}
				want, wantData = ready, replacement
				want.Previous = store.MediaCacheObject{}
			}
			f.Close()
			op.release()
			err := j.recoverStartup(t.Context())
			if checkpoint == "conflict" {
				if err == nil {
					t.Fatal("conflicting final was accepted")
				}
				want, wantData = row, "unrelated"
			} else if err != nil {
				t.Fatal(err)
			}
			if got, err := db.MediaCacheEntry(t.Context(), row.Key); err != nil || got != want {
				t.Fatalf("replayed row state=%s previous=%t: %v", got.State, got.Previous != (store.MediaCacheObject{}), err)
			}
			if data, err := os.ReadFile(filepath.Join(dir, "downloads", final)); err != nil || string(data) != wantData {
				t.Fatalf("final bytes %q: %v", data, err)
			}
			files, err := os.ReadDir(filepath.Join(dir, "downloads"))
			wantCount := 1
			if checkpoint == "conflict" {
				wantCount = 3
			}
			if err != nil || len(files) != wantCount {
				t.Fatalf("replayed namespace: files=%d %v", len(files), err)
			}
		})
	}
}

func TestDownloadCacheJournalReadBudget(t *testing.T) {
	var j cacheJournal
	op := journalTestOp(t, &j)
	defer op.release()
	f, err := os.CreateTemp(t.TempDir(), "payload")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	obj := journalRow().Object
	if _, err := f.WriteString(journalFixture); err != nil {
		t.Fatal(err)
	}
	b := cacheJournalBudget{op: op, remaining: 2*obj.Bytes - 1}
	if err := b.verify(f, obj); err != nil || b.remaining != obj.Bytes-1 {
		t.Fatalf("actual reads not charged: %d, %v", b.remaining, err)
	}
	if err := b.verify(f, obj); !errors.Is(err, downloadapi.VerificationFailed) || b.remaining != obj.Bytes-1 {
		t.Fatalf("read beyond budget: %d, %v", b.remaining, err)
	}
	b.remaining++
	if err := b.verify(f, obj); err != nil || b.remaining != 0 {
		t.Fatalf("exact remaining budget rejected: %d, %v", b.remaining, err)
	}
}

type journalBlockedFiles struct {
	cacheJournalFiles
	entered chan struct{}
	leave   chan struct{}
	calls   int
}

func (f *journalBlockedFiles) OpenCacheFile(string, [80]byte, bool) (*os.File, error) {
	f.calls++
	if f.calls == 1 {
		close(f.entered)
		<-f.leave
	}
	return nil, os.ErrNotExist
}

func TestDownloadCacheJournalDeadlineHoldsSlot(t *testing.T) {
	_, db, root := journalTestOpen(t, journalTestDir(t))
	files := &journalBlockedFiles{cacheJournalFiles: root, entered: make(chan struct{}), leave: make(chan struct{})}
	svc := &DownloadService{options: DownloadOptions{Enabled: true, Store: db}, root: root}
	j := &svc.journal
	j.db, j.files = db, files
	result := make(chan error, 1)
	go func() { result <- j.recoverFor(t.Context(), 2*time.Second) }()
	select {
	case <-files.entered:
	case err := <-result:
		t.Fatalf("recovery exited before entering the file call: %v", err)
	}
	j.slot.mu.Lock()
	deadline := j.slot.active.ctx.Done()
	j.slot.mu.Unlock()
	<-deadline
	key := journalRow().Key
	path, err := svc.Download(t.Context(), key.ChatJID, key.MessageID, time.Now())
	close(files.leave)
	if got := <-result; !errors.Is(got, context.DeadlineExceeded) || files.calls != 1 {
		t.Fatalf("recovery after deadline: %v (%d file calls)", got, files.calls)
	}
	if err != downloadapi.Busy || path != "" {
		t.Fatalf("blocked I/O released the slot early: %v", err)
	}
	op := journalTestOp(t, j)
	defer op.release()
	if err := j.check(op, journalRow().Key, true); err != downloadapi.LocalIO {
		t.Fatalf("late return cleared blocker: %v", err)
	}
}

func TestDownloadCacheJournalProcessReplay(t *testing.T) {
	for _, point := range []string{"before-reserve", "reserved", "unmarked-row", "staged", "verified", "renamed", "committed", "recovery-removed", "recovery-committed"} {
		t.Run(point, func(t *testing.T) {
			dir := journalTestDir(t)
			root, err := private.OpenCacheRoot(filepath.Join(dir, "downloads"))
			if errors.Is(err, private.ErrCacheUnsupported) {
				t.Skip("temporary directory is not on an admitted cache filesystem")
			}
			if err != nil {
				t.Fatal(err)
			}
			root.Close()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestDownloadCacheJournalCrashChild$")
			cmd.Dir, cmd.Stderr = dir, os.Stderr
			cmd.Env = append(os.Environ(), "WA_CACHE_JOURNAL_CRASH="+point)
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
			err = j.recoverStartup(t.Context())
			row := journalRow()
			if point == "unmarked-row" {
				if err == nil {
					t.Fatal("unproven stage was accepted")
				}
				if _, err := os.Stat(filepath.Join(dir, "downloads", private.CacheStageName)); err != nil {
					t.Fatal("unproven stage did not survive", err)
				}
				if got, err := db.PendingMediaCache(t.Context()); err != nil || got != row {
					t.Fatalf("unproven stage lost its charge: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.PendingMediaCache(t.Context()); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("pending after replay: %v", err)
			}
			files, err := os.ReadDir(filepath.Join(dir, "downloads"))
			if err != nil {
				t.Fatal(err)
			}
			if point == "committed" {
				if got, err := db.MediaCacheEntry(t.Context(), row.Key); err != nil || got.State != store.CacheReady {
					t.Fatalf("ready row lost: %v", err)
				}
				b, err := os.ReadFile(filepath.Join(dir, "downloads", cacheFinalName(row)))
				if err != nil || string(b) != journalFixture || len(files) != 1 {
					t.Fatalf("committed fixture: %q, files=%d, %v", b, len(files), err)
				}
			} else if len(files) != 0 {
				t.Fatalf("unexpected files after replay: %v", files)
			}
		})
	}
}

type journalCrashFiles struct{ cacheJournalFiles }

func (f journalCrashFiles) RemoveCacheFile(file *os.File, name string, proof [80]byte) error {
	if err := f.cacheJournalFiles.RemoveCacheFile(file, name, proof); err != nil {
		return err
	}
	journalCheckpoint()
	return nil
}

func journalCheckpoint() {
	fmt.Fprintln(os.Stdout, "journal-checkpoint")
	<-time.After(time.Minute)
}

func TestDownloadCacheJournalCrashChild(t *testing.T) {
	point := os.Getenv("WA_CACHE_JOURNAL_CRASH")
	if point == "" {
		return
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	j, db, root := journalTestOpen(t, dir)
	if err := j.recoverStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	op := journalTestOp(t, j)
	defer op.release()
	if point == "before-reserve" {
		journalCheckpoint()
	}
	row := journalRow()
	cluster, _ := root.AllocationGeometry()
	if _, err := j.reserve(op, store.MediaCacheEntry{}, row, cluster); err != nil {
		t.Fatal(err)
	}
	if point == "reserved" {
		journalCheckpoint()
	}
	if point == "unmarked-row" {
		if _, _, err := root.CreateCacheStage(); err != nil {
			t.Fatal(err)
		}
		journalCheckpoint()
	}
	f, row, err := j.stage(op, row)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if point == "staged" {
		journalCheckpoint()
	}
	if _, err := f.WriteString(journalFixture); err != nil {
		t.Fatal(err)
	}
	row, err = j.verify(op, row, f)
	if err != nil {
		t.Fatal(err)
	}
	if point == "verified" {
		journalCheckpoint()
	}
	if point == "committed" {
		journalSeed(t, db, op, row)
		if err := j.publish(op, row, f, time.Now()); err != nil {
			t.Fatal(err)
		}
		journalCheckpoint()
	}
	if err := root.MoveCacheFile(f, private.CacheStageName, cacheFinalName(row), row.Object.Evidence); err != nil {
		t.Fatal(err)
	}
	if point == "renamed" {
		journalCheckpoint()
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	op.release()
	if point == "recovery-removed" {
		j.files = journalCrashFiles{j.files}
	}
	if err := j.recoverStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if point == "recovery-committed" {
		journalCheckpoint()
	}
	t.Fatal("missed crash checkpoint")
}
