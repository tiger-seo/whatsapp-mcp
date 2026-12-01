package cache

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func allocationBlockSize(fd int) (string, int64, error) {
	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil {
		return "", 0, err
	}
	name := unix.ByteSliceToString(fs.Fstypename[:])
	if name != "apfs" {
		return "", 0, fmt.Errorf("unsupported filesystem %q", name)
	}
	return name, int64(fs.Bsize), nil
}

func preallocate(fd int, size int64) error {
	store := unix.Fstore_t{Flags: unix.F_ALLOCATEALL, Posmode: unix.F_PEOFPOSMODE, Length: size}
	if err := unix.FcntlFstore(uintptr(fd), unix.F_PREALLOCATE, &store); err != nil {
		return err
	}
	if store.Bytesalloc != size {
		return fmt.Errorf("F_PREALLOCATE allocated %d, requested %d", store.Bytesalloc, size)
	}
	return unix.Ftruncate(fd, size)
}

func noReplace(root int, from, to string) error {
	return unix.RenameatxNp(root, from, root, to, unix.RENAME_EXCL)
}

func checkAllocationFlags(fd int, st unix.Stat_t) error {
	if st.Flags&unix.UF_COMPRESSED != 0 {
		return fmt.Errorf("compressed APFS file (flags %#x)", st.Flags)
	}
	if _, err := unix.Fgetxattr(fd, "com.apple.decmpfs", nil); err != unix.ENOATTR {
		return fmt.Errorf("cannot rule out APFS compression: com.apple.decmpfs query: %v", err)
	}
	return nil
}
