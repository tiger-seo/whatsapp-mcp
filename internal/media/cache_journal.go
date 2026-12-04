package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

const (
	cacheRecoveryTime  = 10 * time.Second
	cacheRecoveryBytes = 32 << 20
)

type cacheJournalStore interface {
	cacheReservationStore
	PendingMediaCache(context.Context) (store.MediaCacheEntry, error)
	MediaCacheEntry(context.Context, store.MediaCacheKey) (store.MediaCacheEntry, error)
}

type cacheJournalFiles interface {
	CreateCacheStage() (*os.File, [80]byte, error)
	OpenCacheFile(string, [80]byte, bool) (*os.File, error)
	CheckCacheFile(*os.File, string, [80]byte) error
	MoveCacheFile(*os.File, string, string, [80]byte) error
	RemoveCacheFile(*os.File, string, [80]byte) error
	SyncCacheDirectory() error
}

// The blocker is accessed only by the current operation under the shared slot.
// Unknown journal state blocks all hits; an unexplained work name without a row
// blocks fills but does not invalidate an independently attributable hit.
type cacheJournal struct {
	slot    cacheSlot
	db      cacheJournalStore
	files   cacheJournalFiles
	started bool
	blocked bool
	unknown bool
	// retry marks a blocker left by a failed runtime abort. Only that blocker
	// is retried by later calls; a failed startup recovery waits for a restart.
	retry bool
	key   store.MediaCacheKey
}

func (j *cacheJournal) check(op *cacheOperation, key store.MediaCacheKey, fill bool) error {
	if op == nil || op.slot != &j.slot || !j.started {
		return downloadapi.LocalIO
	}
	if err := op.ctx.Err(); err != nil {
		return err
	}
	if j.blocked && (fill || j.unknown || j.key == key) {
		return downloadapi.LocalIO
	}
	return nil
}

func cacheFinalName(row store.MediaCacheEntry) string {
	return hex.EncodeToString(row.Digest[:]) + ".bin"
}

func (j *cacheJournal) reserve(op *cacheOperation, before, pending store.MediaCacheEntry, allocatedStage int64) (cacheReservation, error) {
	if err := j.check(op, pending.Key, true); err != nil {
		return cacheReservation{}, err
	}
	if allocatedStage <= 0 {
		return cacheReservation{}, downloadapi.LocalIO
	}
	// The stage extent and write ceiling come from the same native reservation.
	r, err := reserveCacheFill(op.ctx, j.db, before, pending, allocatedStage, uint64(allocatedStage))
	if err != nil {
		j.checkOutcome(op, before, pending.Key)
	}
	return r, err
}

// checkOutcome does not assume a failed write rolled back. If the prior row
// cannot be confirmed, only recovery may clear the blocker.
func (j *cacheJournal) checkOutcome(op *cacheOperation, before store.MediaCacheEntry, key store.MediaCacheKey) {
	j.blocked, j.key = true, key
	if op.ctx.Err() != nil {
		return
	}
	got, err := j.db.MediaCacheEntry(op.ctx, key)
	if (errors.Is(err, store.ErrNotFound) && before == (store.MediaCacheEntry{})) ||
		(err == nil && got == before && before.State == store.CacheReady && before.Previous == (store.MediaCacheObject{})) {
		j.blocked, j.key = false, store.MediaCacheKey{}
	}
}

func (j *cacheJournal) advance(op *cacheOperation, before, after store.MediaCacheEntry) error {
	if err := op.ctx.Err(); err != nil {
		return err
	}
	return j.db.UpdateMediaCache(op.ctx, before, after)
}

func (j *cacheJournal) stage(op *cacheOperation, row store.MediaCacheEntry) (*os.File, store.MediaCacheEntry, error) {
	if err := j.check(op, row.Key, true); err != nil {
		return nil, row, err
	}
	if row.State != store.CacheReserved {
		return nil, row, downloadapi.LocalIO
	}
	current, err := j.db.MediaCacheEntry(op.ctx, row.Key)
	if err != nil || current != row || op.ctx.Err() != nil {
		return nil, row, errors.Join(downloadapi.LocalIO, err, op.ctx.Err())
	}
	f, evidence, err := j.files.CreateCacheStage()
	if err != nil {
		j.blocked, j.key = true, row.Key
		return nil, row, err
	}
	next := row
	next.State, next.Object.Evidence = store.CacheStaged, evidence
	if err := j.advance(op, row, next); err != nil {
		f.Close()
		j.checkOutcome(op, row, row.Key)
		return nil, row, err
	}
	return f, next, nil
}

func (j *cacheJournal) verify(op *cacheOperation, row store.MediaCacheEntry, f *os.File) (store.MediaCacheEntry, error) {
	if err := j.check(op, row.Key, true); err != nil {
		return row, err
	}
	if row.State != store.CacheStaged {
		return row, downloadapi.LocalIO
	}
	if err := j.files.CheckCacheFile(f, private.CacheStageName, row.Object.Evidence); err != nil {
		return row, err
	}
	budget := cacheJournalBudget{op: op, remaining: store.MaxCachePlaintext}
	if err := budget.verify(f, row.Object); err != nil {
		return row, err
	}
	if err := op.ctx.Err(); err != nil {
		return row, err
	}
	if err := f.Sync(); err != nil {
		return row, err
	}
	next := row
	next.State = store.CacheVerified
	if err := j.advance(op, row, next); err != nil {
		j.checkOutcome(op, row, row.Key)
		return row, err
	}
	return next, nil
}

// publish handles a new fill. Replacement's two-move forward path belongs to
// the replacement service; startup replay handles both kinds of transaction.
func (j *cacheJournal) publish(op *cacheOperation, row store.MediaCacheEntry, f *os.File, at time.Time) error {
	if err := j.check(op, row.Key, true); err != nil {
		return err
	}
	if row.State != store.CacheVerified || row.Previous != (store.MediaCacheObject{}) {
		return downloadapi.LocalIO
	}
	if err := j.files.MoveCacheFile(f, private.CacheStageName, cacheFinalName(row), row.Object.Evidence); err != nil {
		j.blocked, j.key = true, row.Key
		return err
	}
	next := row
	next.State, next.Object.CachedAt = store.CacheReady, at.UTC().Truncate(time.Microsecond)
	if err := j.advance(op, row, next); err != nil {
		j.checkOutcome(op, row, row.Key)
		return err
	}
	return op.ctx.Err()
}

// abort uses the durable row, not the caller's last snapshot. The caller first
// closes its stage handle and retains the cache slot and download lease.
func (j *cacheJournal) abort(op *cacheOperation, key store.MediaCacheKey) error {
	// Mark the blocker retryable first: an abort that starts after its deadline
	// returns before it can try, and must not leave fills refused until restart.
	j.blocked, j.key, j.retry = true, key, true
	if err := op.ctx.Err(); err != nil {
		return err
	}
	row, err := j.db.MediaCacheEntry(op.ctx, key)
	if err == nil && (row.State != store.CacheReady || row.Previous != (store.MediaCacheObject{})) {
		if row.State == store.CacheReady {
			// The commit is confirmed. A cleanup failure blocks fills, not
			// independent verification of the new ready file.
			j.key = store.MediaCacheKey{}
		}
		err = j.replay(op, row)
	} else if errors.Is(err, store.ErrNotFound) || err == nil {
		// Respect a confirmed commit, but do not clear a blocker while an
		// unaccounted work name still exists.
		err = j.requireEmptyWorkNames(op)
	}
	if err == nil {
		j.blocked, j.key = false, store.MediaCacheKey{}
	}
	j.retry = err != nil
	return err
}

// retryAbort repeats a failed abort from the durable row. If the row cannot be
// read, the blocker keeps its earlier scope.
func (j *cacheJournal) retryAbort(op *cacheOperation) error {
	if !j.retry || !j.blocked || j.unknown {
		return nil
	}
	row, err := j.db.PendingMediaCache(op.ctx)
	switch {
	case errors.Is(err, store.ErrNotFound):
		err = j.requireEmptyWorkNames(op)
	case err == nil:
		j.key = row.Key
		if row.State == store.CacheReady {
			j.key = store.MediaCacheKey{} // Only committed rollback cleanup remains.
		}
		err = j.replay(op, row)
	}
	if err == nil {
		j.blocked, j.retry, j.key = false, false, store.MediaCacheKey{}
	}
	return err
}

type cacheJournalBudget struct {
	op        *cacheOperation
	remaining int64
}

func (b *cacheJournalBudget) verify(f *os.File, obj store.MediaCacheObject) error {
	if err := b.op.ctx.Err(); err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if obj.Bytes < 1 || obj.Bytes > store.MaxCachePlaintext || st.Size() != obj.Bytes || obj.Bytes > b.remaining {
		return downloadapi.VerificationFailed
	}
	h := sha256.New()
	for off := int64(0); off < obj.Bytes; {
		if err := b.op.ctx.Err(); err != nil {
			return err
		}
		p := b.op.buffer[:min(obj.Bytes-off, cacheChunkBytes)]
		n, err := f.ReadAt(p, off)
		b.remaining -= int64(n)
		if err != nil || n != len(p) {
			return errors.Join(downloadapi.VerificationFailed, err)
		}
		h.Write(p)
		off += int64(n)
	}
	if err := b.op.ctx.Err(); err != nil {
		return err
	}
	if [32]byte(h.Sum(nil)) != obj.Hash {
		return downloadapi.VerificationFailed
	}
	return nil
}

// recoverStartup is synchronous even if a native call takes longer than the
// recovery deadline. In that case it starts no further journal or file work.
func (j *cacheJournal) recoverStartup(ctx context.Context) error {
	return j.recoverFor(ctx, cacheRecoveryTime)
}

func (j *cacheJournal) recoverFor(ctx context.Context, limit time.Duration) (err error) {
	now := time.Now()
	op, err := j.slot.try(ctx, now, now.Add(limit))
	if err != nil {
		return err
	}
	defer op.release()
	j.started, j.retry = true, false
	return j.recover(op)
}

// recover replays the one pending row from its durable state at startup.
func (j *cacheJournal) recover(op *cacheOperation) (err error) {
	j.blocked, j.unknown, j.key = true, true, store.MediaCacheKey{}
	defer func() {
		if err == nil {
			j.blocked, j.unknown, j.key = false, false, store.MediaCacheKey{}
		}
	}()
	row, err := j.db.PendingMediaCache(op.ctx)
	if errors.Is(err, store.ErrNotFound) {
		j.unknown = false
		return j.requireEmptyWorkNames(op)
	}
	if err != nil {
		return err
	}
	j.unknown, j.key = false, row.Key
	if row.State == store.CacheReady {
		j.key = store.MediaCacheKey{} // Only committed rollback cleanup remains.
	}
	return j.replay(op, row)
}

func (j *cacheJournal) requireEmptyWorkNames(op *cacheOperation) error {
	for _, name := range []string{private.CacheStageName, private.CacheRollbackName} {
		f, err := j.open(op, name, [80]byte{})
		if f != nil {
			f.Close()
		}
		if f != nil || err != nil {
			return errors.Join(downloadapi.LocalIO, err)
		}
	}
	return op.ctx.Err()
}

// nil, nil means confirmed absent in the pinned root, not an unsafe object.
func (j *cacheJournal) open(op *cacheOperation, name string, proof [80]byte) (*os.File, error) {
	if err := op.ctx.Err(); err != nil {
		return nil, err
	}
	f, err := j.files.OpenCacheFile(name, proof, true)
	if late := op.ctx.Err(); late != nil {
		if f != nil {
			f.Close()
		}
		return nil, late
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return f, err
}

func (j *cacheJournal) replay(op *cacheOperation, row store.MediaCacheEntry) error {
	zero := store.MediaCacheObject{}
	if row.State != store.CacheReserved && row.State != store.CacheStaged && row.State != store.CacheVerified &&
		!(row.State == store.CacheReady && row.Previous != zero) {
		return downloadapi.LocalIO
	}
	final := cacheFinalName(row)
	// A stage is only attributable before publication, and a final name is
	// eligible for the new proof only after verification was journaled.
	var stageProof, finalProof [80]byte
	if row.State == store.CacheStaged || row.State == store.CacheVerified {
		stageProof = row.Object.Evidence
	}
	if row.State == store.CacheVerified || row.State == store.CacheReady {
		finalProof = row.Object.Evidence
	}
	stage, err := j.open(op, private.CacheStageName, stageProof)
	if err != nil {
		return err
	}
	if stage != nil {
		defer stage.Close()
	}
	rollback, err := j.open(op, private.CacheRollbackName, row.Previous.Evidence)
	if err != nil {
		return err
	}
	if rollback != nil {
		defer rollback.Close()
	}
	f, err := j.open(op, final, finalProof)
	oldAtFinal := false
	if err != nil && row.Previous != zero && row.State != store.CacheReady && rollback == nil {
		f, err = j.open(op, final, row.Previous.Evidence)
		oldAtFinal = f != nil
	}
	if err != nil {
		return err
	}
	if f != nil {
		defer f.Close()
	}

	if (stage != nil && f != nil && !oldAtFinal) ||
		(row.State == store.CacheReady && f == nil) ||
		(row.Previous != zero && row.State != store.CacheReady && !oldAtFinal && rollback == nil) {
		return downloadapi.LocalIO
	}
	budget := cacheJournalBudget{op: op, remaining: cacheRecoveryBytes}
	if f != nil {
		obj := row.Object
		if oldAtFinal {
			obj = row.Previous
		}
		if err := budget.verify(f, obj); err != nil {
			return err
		}
	}
	if stage != nil && row.State == store.CacheVerified {
		if err := budget.verify(stage, row.Object); err != nil {
			return err
		}
	}
	if rollback != nil {
		if err := budget.verify(rollback, row.Previous); err != nil {
			return err
		}
	}
	remove := func(f *os.File, name string, obj store.MediaCacheObject) error {
		if err := op.ctx.Err(); err != nil {
			return err
		}
		return j.files.RemoveCacheFile(f, name, obj.Evidence)
	}
	var next store.MediaCacheEntry
	switch {
	case row.State == store.CacheReady:
		if rollback != nil {
			if err := remove(rollback, private.CacheRollbackName, row.Previous); err != nil {
				return err
			}
		}
		next = row
		next.Previous = zero
	default:
		if stage != nil {
			if err := remove(stage, private.CacheStageName, row.Object); err != nil {
				return err
			}
		} else if f != nil && !oldAtFinal {
			if err := remove(f, final, row.Object); err != nil {
				return err
			}
		}
		if row.Previous != zero {
			if rollback != nil {
				if err := op.ctx.Err(); err != nil {
					return err
				}
				if err := j.files.MoveCacheFile(rollback, private.CacheRollbackName, final, row.Previous.Evidence); err != nil {
					return err
				}
			}
			next = row
			next.State, next.Object, next.Previous = store.CacheReady, row.Previous, zero
		}
	}
	if err := op.ctx.Err(); err != nil {
		return err
	}
	if err := j.files.SyncCacheDirectory(); err != nil {
		return err
	}
	// The ordinary guarded writer can still be refusing low disk. If so, leave
	// the charge. Replay can resume from the now-confirmed absence next startup.
	return j.advance(op, row, next)
}
