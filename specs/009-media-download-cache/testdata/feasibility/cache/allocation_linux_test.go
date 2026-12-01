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
	name := "ext-family"
	if fs.Type != unix.EXT4_SUPER_MAGIC {
		name = fmt.Sprintf("magic %#x", fs.Type)
	}
	if err := checkFilesystem("linux", name); err != nil {
		return "", 0, err
	}
	if fs.Frsize != fs.Bsize {
		return "", 0, fmt.Errorf("unsupported geometry: block=%d fragment=%d", fs.Bsize, fs.Frsize)
	}
	return name, int64(fs.Bsize), nil
}

func preallocate(fd int, size int64) error {
	return unix.Fallocate(fd, 0, 0, size)
}

func noReplace(root int, from, to string) error {
	return unix.Renameat2(root, from, root, to, unix.RENAME_NOREPLACE)
}

func checkAllocationFlags(fd int, _ unix.Stat_t) error {
	flags, err := unix.IoctlGetInt(fd, unix.FS_IOC_GETFLAGS)
	if err != nil {
		return err
	}
	const compressionFlags = 0x4 | 0x200 | 0x800 // FS_COMPR_FL, FS_DIRTY_FL, FS_COMPRBLK_FL
	if flags&compressionFlags != 0 {
		return fmt.Errorf("unsupported ext file flags %#x", flags)
	}
	return nil
}
