//go:build linux || darwin

package private

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const cacheMarker = "user.whatsapp-mcp-cache"

func openCacheDirectory(path string) (*os.File, FileID, error) {
	// Walk from / without following any component, including ancestors.
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Open("/", flags, 0)
	if err != nil {
		return nil, FileID{}, err
	}
	for _, name := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if name == "" {
			continue
		}
		var parent unix.Stat_t
		if err := unix.Fstat(fd, &parent); err != nil {
			unix.Close(fd)
			return nil, FileID{}, err
		}
		if (parent.Uid != 0 && parent.Uid != uint32(os.Geteuid())) ||
			(parent.Mode&022 != 0 && parent.Mode&unix.S_ISVTX == 0) {
			unix.Close(fd)
			return nil, FileID{}, &Error{Problem: "an ancestor of the cache directory can be replaced by another user", Fix: "use a private data directory beneath trusted parents"}
		}
		next, err := unix.Openat(fd, name, flags, 0)
		unix.Close(fd)
		if err != nil {
			return nil, FileID{}, err
		}
		fd = next
	}
	f := os.NewFile(uintptr(fd), path)
	if err := checkCacheDirectory(f); err != nil {
		f.Close()
		return nil, FileID{}, err
	}
	id, err := fileID(f)
	if err != nil || id.B == 0 {
		f.Close()
		return nil, FileID{}, errors.Join(errCacheObject, err)
	}
	return f, id, nil
}

func checkCacheDirectory(f *os.File) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return errNotDir
	}
	if err := checkOwner(fi); err != nil {
		return err
	}
	if fi.Mode().Perm()&077 != 0 {
		return &Error{Problem: "other users can access the cache directory", Fix: "run: chmod 700 " + shellQuote(f.Name())}
	}
	return checkACL(f)
}

func openCacheRoot(path string) (*CacheRoot, error) {
	f, id, err := openCacheDirectory(path)
	if err != nil {
		return nil, err
	}
	cluster, err := cacheUnixGeometry(int(f.Fd()))
	if err == nil && (cluster < 512 || cluster > 32<<10 || cluster&(cluster-1) != 0) {
		err = ErrCacheUnsupported
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	// Conservative ownership and namespace metadata allowance from the native probe.
	r := &CacheRoot{file: f, path: path, id: id, cluster: cluster, record: cluster + 64<<10}
	if err := r.CheckBinding(); err != nil {
		f.Close()
		return nil, err
	}
	return r, nil
}

func checkCacheBinding(r *CacheRoot) error {
	f, id, err := openCacheDirectory(r.path)
	if err != nil {
		return err
	}
	defer f.Close()
	if id != r.id {
		return errCacheObject
	}
	return checkCacheDirectory(r.file)
}

func (r *CacheRoot) openRelative(name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(int(r.file.Fd()), name, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), filepath.Join(r.path, name)), nil
}

func (r *CacheRoot) checkCacheHandle(f *os.File) (unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return st, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || uint64(st.Dev) != r.id.A || st.Ino == 0 {
		return st, errCacheObject
	}
	if st.Uid != uint32(os.Geteuid()) {
		return st, &Error{Problem: "cache file is owned by a different user", Fix: "use a file this user owns"}
	}
	if err := checkFileStrict(f); err != nil {
		return st, err
	}
	return st, checkCacheUnixFlags(int(f.Fd()), st)
}

// CreateCacheStage leaves any unproven object untouched on failure.
func (r *CacheRoot) CreateCacheStage() (*os.File, [80]byte, error) {
	return r.createCacheStage(unix.Fsetxattr)
}

func (r *CacheRoot) createCacheStage(setMarker func(int, string, []byte, int) error) (*os.File, [80]byte, error) {
	if err := r.CheckBinding(); err != nil {
		return nil, [80]byte{}, err
	}
	var marker [32]byte
	if _, err := rand.Read(marker[:]); err != nil {
		return nil, [80]byte{}, err
	}
	f, err := r.openRelative(CacheStageName, unix.O_CREAT|unix.O_EXCL|unix.O_RDWR)
	if err != nil {
		return nil, [80]byte{}, err
	}
	st, err := r.checkCacheHandle(f)
	if err == nil {
		err = setMarker(int(f.Fd()), cacheMarker, marker[:], unix.XATTR_CREATE)
	}
	proof := cacheEvidence(r.id, FileID{A: uint64(st.Dev), B: st.Ino}, marker)
	if err == nil {
		err = r.verifyCacheFile(f, CacheStageName, proof)
	}
	if err == nil {
		err = errors.Join(f.Sync(), r.file.Sync())
	}
	if err != nil {
		f.Close()
		return nil, [80]byte{}, err
	}
	return f, proof, nil
}

func (r *CacheRoot) OpenCacheFile(name string, proof [80]byte, mutate bool) (*os.File, error) {
	if !cacheName(name) {
		return nil, errCacheObject
	}
	if err := r.CheckBinding(); err != nil {
		return nil, cacheBindingError(err)
	}
	// Reject non-regular entries before opening; O_NOFOLLOW and the handle
	// verification also cover a substitution between the check and open.
	var bound unix.Stat_t
	if err := unix.Fstatat(int(r.file.Fd()), name, &bound, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, os.ErrNotExist) && r.CheckBinding() != nil {
			return nil, errCacheObject
		}
		return nil, err
	}
	if bound.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, errCacheObject
	}
	flags := unix.O_RDONLY
	if mutate {
		flags = unix.O_RDWR
	}
	f, err := r.openRelative(name, flags)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if e := r.CheckBinding(); e != nil {
				return nil, errCacheObject
			}
		}
		return nil, err
	}
	if err := r.verifyCacheFile(f, name, proof); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (r *CacheRoot) verifyCacheFile(f *os.File, name string, proof [80]byte) error {
	if !cacheName(name) {
		return errCacheObject
	}
	if err := r.CheckBinding(); err != nil {
		return cacheBindingError(err)
	}
	st, err := r.checkCacheHandle(f)
	if err != nil {
		return err
	}
	var marker [33]byte
	n, err := unix.Fgetxattr(int(f.Fd()), cacheMarker, marker[:])
	if err != nil || n != 32 || proof != cacheEvidence(r.id, FileID{A: uint64(st.Dev), B: st.Ino}, [32]byte(marker[:32])) {
		return errCacheObject
	}
	var bound unix.Stat_t
	if err := unix.Fstatat(int(r.file.Fd()), name, &bound, unix.AT_SYMLINK_NOFOLLOW); err != nil || bound.Dev != st.Dev || bound.Ino != st.Ino || bound.Nlink != 1 {
		return errCacheObject
	}
	return nil
}

func (r *CacheRoot) MoveCacheFile(f *os.File, from, to string, proof [80]byte) error {
	if !cacheName(to) || from == to {
		return errCacheObject
	}
	if err := r.verifyCacheFile(f, from, proof); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := r.verifyCacheFile(f, from, proof); err != nil {
		return err
	}
	if err := renameCacheNoReplace(int(r.file.Fd()), from, to); err != nil {
		return err
	}
	return errors.Join(r.file.Sync(), r.verifyCacheFile(f, to, proof))
}

// CheckCacheFile checks identity, ownership and name binding on the held handle.
func (r *CacheRoot) CheckCacheFile(f *os.File, name string, proof [80]byte) error {
	return r.verifyCacheFile(f, name, proof)
}

func (r *CacheRoot) RemoveCacheFile(f *os.File, name string, proof [80]byte) error {
	if err := r.verifyCacheFile(f, name, proof); err != nil {
		return err
	}
	if err := unix.Unlinkat(int(r.file.Fd()), name, 0); err != nil {
		return err
	}
	return errors.Join(f.Close(), r.file.Sync(), r.CheckBinding())
}

func (r *CacheRoot) ReserveCacheFile(f *os.File, proof [80]byte, size int64) error {
	if r.cluster <= 0 || size <= 0 || size > 16<<20 || size%r.cluster != 0 {
		return ErrCacheUnsupported
	}
	if err := r.verifyCacheFile(f, CacheStageName, proof); err != nil {
		return err
	}
	st, err := r.checkCacheHandle(f)
	if err != nil {
		return err
	}
	if st.Size == size && st.Blocks == size/512 {
		return nil
	}
	if st.Size != 0 || st.Blocks != 0 {
		return errCacheObject
	}
	if err := preallocateCache(int(f.Fd()), size); err != nil {
		return err
	}
	got, err := r.CacheFileAllocation(f)
	if err == nil && got != size {
		err = ErrCacheUnsupported
	}
	return err
}

func (r *CacheRoot) CacheFileAllocation(f *os.File) (int64, error) {
	st, err := r.checkCacheHandle(f)
	if err != nil {
		return 0, err
	}
	if st.Blocks < 0 || st.Blocks > (1<<63-1)/512 {
		return 0, errCacheObject
	}
	return st.Blocks * 512, nil
}
