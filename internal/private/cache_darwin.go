package private

import "golang.org/x/sys/unix"

func cacheUnixGeometry(fd int) (int64, error) {
	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil {
		return 0, err
	}
	if unix.ByteSliceToString(fs.Fstypename[:]) != "apfs" || fs.Flags&unix.MNT_LOCAL == 0 {
		return 0, ErrCacheUnsupported
	}
	return int64(fs.Bsize), nil
}

func preallocateCache(fd int, size int64) error {
	store := unix.Fstore_t{Flags: unix.F_ALLOCATEALL, Posmode: unix.F_PEOFPOSMODE, Length: size}
	if err := unix.FcntlFstore(uintptr(fd), unix.F_PREALLOCATE, &store); err != nil {
		return err
	}
	if store.Bytesalloc != size {
		return ErrCacheUnsupported
	}
	return unix.Ftruncate(fd, size)
}

func checkCacheUnixFlags(fd int, st unix.Stat_t) error {
	if st.Flags&unix.UF_COMPRESSED != 0 {
		return errCacheObject
	}
	if _, err := unix.Fgetxattr(fd, "com.apple.decmpfs", nil); err != unix.ENOATTR {
		return errCacheObject
	}
	return nil
}

func renameCacheNoReplace(fd int, from, to string) error {
	return unix.RenameatxNp(fd, from, fd, to, unix.RENAME_EXCL)
}
