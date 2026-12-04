package private

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
)

const (
	CacheStageName    = ".stage"
	CacheRollbackName = ".rollback"
)

func cacheName(name string) bool {
	if name == CacheStageName || name == CacheRollbackName {
		return true
	}
	if len(name) != 68 || name[64:] != ".bin" {
		return false
	}
	for _, c := range name[:64] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func cacheEvidence(root, file FileID, marker [32]byte) (proof [80]byte) {
	for i, n := range [...]uint64{root.A, root.B, root.C, file.A, file.B, file.C} {
		binary.LittleEndian.PutUint64(proof[8*i:], n)
	}
	copy(proof[48:], marker[:])
	return proof
}

var errCacheObject = errors.New("cache object identity or binding could not be verified")

// A missing root is not proof that a name in the pinned directory is absent.
func cacheBindingError(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return errCacheObject
	}
	return err
}

// ErrCacheUnsupported means the platform or filesystem cannot safely host the cache.
var ErrCacheUnsupported = errors.New("cache filesystem or native operation is unsupported")

// CacheRoot pins a checked private directory. Call Close after all operations have drained.
type CacheRoot struct {
	file            *os.File
	path            string
	id              FileID
	cluster, record int64
}

// OpenCacheRoot opens an existing absolute private directory and refuses unsupported filesystems.
// It does not create a directory, reserve space, or create a stage.
func OpenCacheRoot(path string) (*CacheRoot, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("cache root must be an absolute clean path")
	}
	return openCacheRoot(path)
}

// Close releases the pinned directory handle.
func (r *CacheRoot) Close() error { return r.file.Close() }

// Identity returns the native identity of the pinned directory.
func (r *CacheRoot) Identity() FileID { return r.id }

// AllocationGeometry returns the native allocation cluster and file-record sizes in bytes.
func (r *CacheRoot) AllocationGeometry() (cluster, record int64) { return r.cluster, r.record }

// CheckBinding verifies that the configured path still names the pinned private directory.
func (r *CacheRoot) CheckBinding() error { return checkCacheBinding(r) }

// SyncCacheDirectory makes prior namespace changes durable before releasing charges.
func (r *CacheRoot) SyncCacheDirectory() error {
	if err := r.CheckBinding(); err != nil {
		return cacheBindingError(err)
	}
	return r.file.Sync()
}
