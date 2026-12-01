package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	MaxMediaCacheEntries    = 1024
	MaxMediaCacheBytes      = 1 << 30
	MaxMediaCacheAllocation = 2 << 30
	MaxCachePlaintext       = 15 << 20
	MediaCacheBatchSize     = 16
)

type MediaCacheState string

const (
	CacheReserved MediaCacheState = "reserved"
	CacheStaged   MediaCacheState = "staged"
	CacheVerified MediaCacheState = "verified"
	CacheReady    MediaCacheState = "ready"
	CacheRemoving MediaCacheState = "removing"
)

var (
	ErrMediaCacheChanged  = errors.New("stored attachment changed")
	ErrMediaCacheConflict = errors.New("cache journal conflict")
)

type MediaCacheKey struct{ ChatJID, MessageID, MediaType string }

func (k MediaCacheKey) validate() error {
	chat, err := parseChatJID("chat_jid", k.ChatJID)
	if err != nil {
		return err
	}
	if chat.String() != k.ChatJID {
		return invalid("chat_jid", "not canonical")
	}
	if err := validateID("message_id", k.MessageID); err != nil {
		return err
	}
	if k.MediaType == "" {
		return invalid("media_type", "empty")
	}
	return validateMedia(k.MediaType, MediaMeta{})
}

type MediaCacheObject struct {
	Bytes, Allocation int64
	Hash              [32]byte
	// Evidence binds root identity, file identity and the random ownership marker.
	Evidence [80]byte
	CachedAt time.Time
}

// MediaCacheEntry is the durable journal and charge for one indexed cache key.
// Previous holds the rollback object. With state ready, a nonzero Previous
// means the replacement committed but the old object still carries a charge.
type MediaCacheEntry struct {
	Key              MediaCacheKey
	Digest           [32]byte
	State            MediaCacheState
	Object, Previous MediaCacheObject
}

func (o MediaCacheObject) valid(state MediaCacheState) bool {
	if o.Bytes < 1 || o.Bytes > MaxCachePlaintext || o.Allocation < o.Bytes || o.Allocation > MaxMediaCacheAllocation {
		return false
	}
	if (o.Evidence == [80]byte{}) != (state == CacheReserved) {
		return false
	}
	if state == CacheReady {
		return !o.CachedAt.IsZero() && o.CachedAt.UnixMicro() > 0 && o.CachedAt.Year() <= 9999
	}
	return o.CachedAt.IsZero()
}

func (e MediaCacheEntry) valid() bool {
	switch e.State {
	case CacheReserved, CacheStaged, CacheVerified, CacheReady, CacheRemoving:
	default:
		return false
	}
	return e.Key.validate() == nil && e.Object.valid(e.State) &&
		(e.Previous == (MediaCacheObject{}) || (e.State != CacheRemoving && e.Previous.valid(CacheReady)))
}

const mediaCacheFields = `chat_jid, message_id, media_type, digest, state, bytes, allocation, hash, evidence,
cached_at, old_bytes, old_allocation, old_hash, old_evidence, old_cached_at`
const mediaCacheKeyWhere = ` WHERE chat_jid = ? AND message_id = ? AND media_type = ?`
const mediaCachePendingWhere = ` WHERE state IN ('reserved', 'staged', 'verified') OR old_bytes > 0`

func scanMediaCache(row interface{ Scan(...any) error }) (MediaCacheEntry, error) {
	var e MediaCacheEntry
	var digest, hash, mark, oldHash, oldMark []byte
	var at, oldAt int64
	err := row.Scan(&e.Key.ChatJID, &e.Key.MessageID, &e.Key.MediaType, &digest, &e.State,
		&e.Object.Bytes, &e.Object.Allocation, &hash, &mark, &at,
		&e.Previous.Bytes, &e.Previous.Allocation, &oldHash, &oldMark, &oldAt)
	if err != nil {
		return MediaCacheEntry{}, err
	}
	if len(digest) != len(e.Digest) || len(hash) != len(e.Object.Hash) || len(mark) != len(e.Object.Evidence) ||
		len(oldHash) != len(e.Previous.Hash) || len(oldMark) != len(e.Previous.Evidence) || at < 0 || oldAt < 0 {
		return MediaCacheEntry{Key: e.Key}, ErrMediaCacheConflict
	}
	copy(e.Digest[:], digest)
	copy(e.Object.Hash[:], hash)
	copy(e.Object.Evidence[:], mark)
	copy(e.Previous.Hash[:], oldHash)
	copy(e.Previous.Evidence[:], oldMark)
	if at != 0 {
		e.Object.CachedAt = time.UnixMicro(at).UTC()
	}
	if oldAt != 0 {
		e.Previous.CachedAt = time.UnixMicro(oldAt).UTC()
	}
	if !e.valid() {
		return MediaCacheEntry{Key: e.Key}, ErrMediaCacheConflict
	}
	return e, nil
}

func (s *Store) MediaCacheEntry(ctx context.Context, k MediaCacheKey) (MediaCacheEntry, error) {
	if err := k.validate(); err != nil {
		return MediaCacheEntry{}, err
	}
	return s.readMediaCache(ctx, mediaCacheKeyWhere, k.ChatJID, k.MessageID, k.MediaType)
}

func (s *Store) PendingMediaCache(ctx context.Context) (MediaCacheEntry, error) {
	return s.readMediaCache(ctx, mediaCachePendingWhere)
}

func (s *Store) readMediaCache(ctx context.Context, where string, args ...any) (e MediaCacheEntry, err error) {
	err = s.read(ctx, "MediaCacheEntry", func(ctx context.Context, conn *sql.Conn) error {
		var err error
		e, err = scanMediaCache(conn.QueryRowContext(ctx, `SELECT `+mediaCacheFields+` FROM media_cache`+where, args...))
		return err
	})
	if err != nil {
		return MediaCacheEntry{}, err
	}
	return e, err
}

// MediaCacheCursor is a listing position, not a validated attachment key.
type MediaCacheCursor struct{ key MediaCacheKey }

type MediaCacheListRow struct {
	Cursor MediaCacheCursor
	Entry  MediaCacheEntry
	// Err identifies a row that must be reported and skipped without a file operation.
	Err error
}

// ListMediaCache returns a fixed-size, key-ordered batch strictly after the
// cursor. A zero cursor starts a pass. Invalid entries consume one row of the
// batch and still provide a cursor so a sweep can continue past them.
func (s *Store) ListMediaCache(ctx context.Context, after MediaCacheCursor) ([]MediaCacheListRow, error) {
	var out []MediaCacheListRow
	err := s.read(ctx, "ListMediaCache", func(ctx context.Context, conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT `+mediaCacheFields+` FROM media_cache
WHERE (chat_jid, message_id, media_type) > (?, ?, ?) ORDER BY chat_jid, message_id, media_type LIMIT ?`,
			after.key.ChatJID, after.key.MessageID, after.key.MediaType, MediaCacheBatchSize)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			e, err := scanMediaCache(rows)
			if err != nil && !errors.Is(err, ErrMediaCacheConflict) {
				return err
			}
			row := MediaCacheListRow{Cursor: MediaCacheCursor{key: e.Key}, Err: err}
			if err == nil {
				row.Entry = e
			}
			out = append(out, row)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func checkMediaCacheQuota(count, logical, allocation int64) error {
	if count > MaxMediaCacheEntries || logical > MaxMediaCacheBytes || allocation > MaxMediaCacheAllocation {
		return limitErr("media cache")
	}
	return nil
}

// UpdateMediaCache advances a journal from the exact preceding snapshot. A zero
// before or after denotes absence. The caller must verify native ownership and
// durability before reporting a move or releasing a charge via this method.
func (s *Store) UpdateMediaCache(ctx context.Context, before, after MediaCacheEntry) error {
	for _, o := range []*MediaCacheObject{&before.Object, &before.Previous, &after.Object, &after.Previous} {
		if !o.CachedAt.IsZero() {
			o.CachedAt = o.CachedAt.UTC().Truncate(time.Microsecond)
		}
	}
	if !mediaCacheTransition(before, after) {
		return ErrMediaCacheConflict
	}
	k := after.Key
	if after.State == "" {
		k = before.Key
	}
	return s.write(ctx, func(ctx context.Context, tx *sql.Tx) error {
		args := []any{k.ChatJID, k.MessageID, k.MediaType}
		got, err := scanMediaCache(tx.QueryRowContext(ctx, `SELECT `+mediaCacheFields+` FROM media_cache`+mediaCacheKeyWhere, args...))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if got != before {
			return ErrMediaCacheConflict
		}
		if before.State == CacheVerified && after.State == CacheReady && after.Previous == before.Previous {
			var typ string
			var digest []byte
			var length sql.NullInt64
			err := tx.QueryRowContext(ctx, `SELECT media_type, file_sha256, file_length FROM messages WHERE chat_jid = ? AND id = ?`,
				k.ChatJID, k.MessageID).Scan(&typ, &digest, &length)
			if err != nil {
				return err
			}
			if typ != k.MediaType || !bytes.Equal(digest, after.Object.Hash[:]) || !length.Valid || length.Int64 != after.Object.Bytes {
				return ErrMediaCacheChanged
			}
		}
		if before.State != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM media_cache`+mediaCacheKeyWhere, args...); err != nil {
				return err
			}
		}
		if after.State == "" {
			return nil
		}
		if after.State == CacheReserved {
			var occupied bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM media_cache WHERE digest = ?)
OR EXISTS (SELECT 1 FROM media_cache`+mediaCachePendingWhere+`)`, after.Digest[:]).Scan(&occupied); err != nil {
				return err
			}
			if occupied {
				return ErrMediaCacheConflict
			}
			var n, logical, alloc int64
			if err := tx.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(bytes+old_bytes),0),
coalesce(sum(allocation+old_allocation),0) FROM media_cache`).Scan(&n, &logical, &alloc); err != nil {
				return err
			}
			if err := checkMediaCacheQuota(n+1, logical+after.Object.Bytes+after.Previous.Bytes,
				alloc+after.Object.Allocation+after.Previous.Allocation); err != nil {
				return err
			}
		}
		timestamp := func(t time.Time) int64 {
			if t.IsZero() {
				return 0
			}
			return t.UnixMicro()
		}
		o, p := after.Object, after.Previous
		_, err = tx.ExecContext(ctx, `INSERT INTO media_cache (`+mediaCacheFields+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			k.ChatJID, k.MessageID, k.MediaType, after.Digest[:], after.State, o.Bytes, o.Allocation,
			o.Hash[:], o.Evidence[:], timestamp(o.CachedAt), p.Bytes, p.Allocation, p.Hash[:], p.Evidence[:], timestamp(p.CachedAt))
		return err
	})
}

func mediaCacheTransition(before, after MediaCacheEntry) bool {
	empty := MediaCacheEntry{}
	if (before == empty && after == empty) || (before != empty && !before.valid()) || (after != empty && !after.valid()) {
		return false
	}
	if before != empty && after != empty && (before.Key != after.Key || before.Digest != after.Digest) {
		return false
	}
	zero := MediaCacheObject{}
	b, a := before.Object, after.Object
	switch before.State {
	case "":
		return after.State == CacheReserved && after.Previous == zero
	case CacheReserved, CacheStaged, CacheVerified:
		if before.Previous == zero && after == empty {
			return true
		}
		if before.Previous != zero && after.State == CacheReady && a == before.Previous && after.Previous == zero {
			return true
		}
		if before.Previous != after.Previous {
			return false
		}
		switch before.State {
		case CacheReserved:
			a.Evidence = [80]byte{}
			return after.State == CacheStaged && a == b
		case CacheStaged:
			return after.State == CacheVerified && a == b
		case CacheVerified:
			a.CachedAt = time.Time{}
			return after.State == CacheReady && a == b
		}
	case CacheReady:
		if before.Previous != zero {
			return after.State == CacheReady && a == b && after.Previous == zero
		}
		if after.State == CacheReserved {
			return after.Previous == b
		}
		b.CachedAt = time.Time{}
		return after == empty || (after.State == CacheRemoving && a == b && after.Previous == zero)
	case CacheRemoving:
		return after == empty
	}
	return false
}
