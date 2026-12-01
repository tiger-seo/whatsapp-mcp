package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestMediaCacheTransitions(t *testing.T) {
	ctx := context.Background()
	st, _ := openTest(t, newDataDir(t))
	chat := phoneJID("491511000001")
	key := MediaCacheKey{ChatJID: chat, MessageID: "IMG", MediaType: "image"}
	length := int64(300)
	record := func(b string) MediaCacheObject {
		return MediaCacheObject{Bytes: length, Allocation: 16384, Hash: sha256.Sum256([]byte(b))}
	}
	seed := func(o MediaCacheObject) {
		mustStore(t, st, msg(chat, key.MessageID, chat, at(1), func(m *Message) {
			m.MediaType, m.Media = key.MediaType, MediaMeta{FileSHA256: o.Hash[:], FileLength: &length}
		}))
	}
	tick := time.Now().UTC().Truncate(time.Microsecond)
	reserve := func(b string) MediaCacheEntry {
		return MediaCacheEntry{Key: key, Digest: sha256.Sum256([]byte("name")), State: CacheReserved, Object: record(b)}
	}
	apply := func(before, after MediaCacheEntry) {
		t.Helper()
		if err := st.UpdateMediaCache(ctx, before, after); err != nil {
			t.Fatal(err)
		}
	}
	verify := func(before, r MediaCacheEntry, marker byte) MediaCacheEntry {
		t.Helper()
		apply(before, r)
		s := r
		s.State, s.Object.Evidence[0] = CacheStaged, marker
		apply(r, s)
		v := s
		v.State = CacheVerified
		apply(s, v)
		return v
	}
	first := reserve("first")
	seed(first.Object)
	v := verify(MediaCacheEntry{}, first, 1)
	ready := v
	ready.State, ready.Object.CachedAt = CacheReady, tick
	apply(v, ready)
	if row, err := st.MediaCacheEntry(ctx, key); err != nil || row != ready {
		t.Fatalf("ready row not persisted: %v", err)
	}
	second := reserve("second")
	seed(second.Object)
	second.Previous = ready.Object
	v = verify(ready, second, 2)
	next := v
	next.State, next.Object.CachedAt = CacheReady, tick.Add(time.Second)
	seed(first.Object)
	if err := st.UpdateMediaCache(ctx, v, next); !errors.Is(err, ErrMediaCacheChanged) {
		t.Fatalf("stale replacement commit: %v", err)
	}
	if row, err := st.PendingMediaCache(ctx); err != nil || row != v {
		t.Fatalf("pending row or rollback charge lost: %v", err)
	}
	apply(v, ready)
	seed(second.Object)
	v = verify(ready, second, 3)
	next = v
	next.State, next.Object.CachedAt = CacheReady, tick.Add(2*time.Second)
	apply(v, next)
	clean := next
	clean.Previous = MediaCacheObject{}
	apply(next, clean)
	if got, _, err := st.MediaInfo(ctx, chat, key.MessageID); err != nil || got.MediaType != "image" {
		t.Fatalf("cache writes changed message history: %v", err)
	}
}

func TestMediaCacheQuota(t *testing.T) {
	for _, tt := range []struct {
		name                            string
		baseCount, baseBytes, baseAlloc int64
	}{
		{"count", MaxMediaCacheEntries - 1, 0, 0},
		{"logical", 0, MaxMediaCacheBytes - 1, 0},
		{"allocation", 0, 0, MaxMediaCacheAllocation - 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, delta := range []int64{0, 1} {
				n, b, a := tt.baseCount+1, tt.baseBytes+1, tt.baseAlloc+1
				switch tt.name {
				case "count":
					n += delta
				case "logical":
					b += delta
				case "allocation":
					a += delta
				}
				if got := errors.Is(checkMediaCacheQuota(n, b, a), ErrResourceLimit); got != (delta == 1) {
					t.Errorf("delta=%d: quota refusal=%t", delta, got)
				}
			}
		})
	}
}

func TestMediaCacheListingAdvancesPastInvalidRow(t *testing.T) {
	ctx := context.Background()
	st, _ := openTest(t, newDataDir(t))
	chat := phoneJID("491511000001")
	err := st.write(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `WITH RECURSIVE ids(i) AS (VALUES (1) UNION ALL SELECT i+1 FROM ids WHERE i < ?)
INSERT INTO media_cache (`+mediaCacheFields+`)
SELECT ?, printf('entry-%04d', i) || CASE WHEN i = ? THEN char(1) ELSE '' END,
 'image', CAST(printf('%032d', i) AS BLOB), 'ready', 1, 1, zeroblob(32),
 CAST('a' || hex(zeroblob(39)) || 'a' AS BLOB), 1, 0, 0, zeroblob(32), zeroblob(80), 0 FROM ids`,
			MediaCacheBatchSize+1, chat, MediaCacheBatchSize)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListMediaCache(ctx, MediaCacheCursor{})
	if err != nil || len(rows) != MediaCacheBatchSize {
		t.Fatalf("first page length = %d, err = %v", len(rows), err)
	}
	for _, row := range rows[:len(rows)-1] {
		if row.Err != nil || row.Entry.State != CacheReady {
			t.Fatalf("valid entry was not usable: %v", row.Err)
		}
	}
	bad := rows[len(rows)-1]
	if !errors.Is(bad.Err, ErrMediaCacheConflict) || bad.Entry != (MediaCacheEntry{}) {
		t.Fatalf("invalid row exposed an entry or lost its error: %v", bad.Err)
	}
	next, err := st.ListMediaCache(ctx, bad.Cursor)
	if err != nil || len(next) != 1 || next[0].Err != nil || next[0].Entry.Key.MessageID != "entry-0017" {
		t.Fatalf("failed to resume after invalid row: %v, %v", next, err)
	}
}

func TestMediaCacheSQLiteQuotaAndCollision(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name                    string
		rows, bytes, allocation int
	}{
		{"count", MaxMediaCacheEntries - 1, 1, 1},
		{"logical", 128, MaxMediaCacheBytes / 128, MaxMediaCacheBytes / 128},
		{"allocation", 1, 1, MaxMediaCacheAllocation},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st, _ := openTest(t, newDataDir(t))
			chat := phoneJID("491511000001")
			err := st.write(ctx, func(ctx context.Context, tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `WITH RECURSIVE ids(i) AS (VALUES (1) UNION ALL SELECT i+1 FROM ids WHERE i < ?)
INSERT INTO media_cache (`+mediaCacheFields+`)
SELECT ?, printf('entry-%04d', i), 'image', CAST(printf('%032d', i) AS BLOB),
 'ready', ?, ?, zeroblob(32), CAST('a' || hex(zeroblob(39)) || 'a' AS BLOB), 1, 0, 0, zeroblob(32), zeroblob(80), 0
FROM ids`, tt.rows, chat, tt.bytes, tt.allocation)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			e := MediaCacheEntry{Key: MediaCacheKey{chat, "candidate", "image"}, State: CacheReserved,
				Digest: sha256.Sum256([]byte("candidate")), Object: MediaCacheObject{Bytes: 1, Allocation: 1}}
			if tt.name == "count" {
				if err := st.UpdateMediaCache(ctx, MediaCacheEntry{}, e); err != nil {
					t.Fatalf("exact count: %v", err)
				}
				v := e
				v.State, v.Object.Evidence[0] = CacheStaged, 1
				if err := st.UpdateMediaCache(ctx, e, v); err != nil {
					t.Fatal(err)
				}
				// Seed ready directly so only the quota (not the single pending slot) can reject the next reserve.
				if err := st.write(ctx, func(ctx context.Context, tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, `UPDATE media_cache SET state = 'ready', cached_at = 1 WHERE digest = ?`, e.Digest[:])
					return err
				}); err != nil {
					t.Fatal(err)
				}
				e.Key.MessageID = "over-count"
				if err := st.UpdateMediaCache(ctx, MediaCacheEntry{}, e); !errors.Is(err, ErrMediaCacheConflict) {
					t.Fatalf("digest collision: %v", err)
				}
				e.Digest = sha256.Sum256([]byte(e.Key.MessageID))
			}
			if err := st.UpdateMediaCache(ctx, MediaCacheEntry{}, e); !errors.Is(err, ErrResourceLimit) {
				t.Fatalf("over-limit reserve: %v", err)
			}
			if _, err := st.PendingMediaCache(ctx); !errors.Is(err, ErrNotFound) {
				t.Fatalf("rejected reserve left a journal: %v", err)
			}
		})
	}
}
