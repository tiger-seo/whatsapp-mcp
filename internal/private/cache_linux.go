package private

import (
	"bufio"
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func cacheUnixGeometry(fd int) (int64, error) {
	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil {
		return 0, err
	}
	if fs.Type != unix.EXT4_SUPER_MAGIC || fs.Frsize != fs.Bsize {
		return 0, ErrCacheUnsupported
	}
	var st unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &st); err != nil || st.Mask&unix.STATX_MNT_ID == 0 {
		return 0, ErrCacheUnsupported
	}
	mounts, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return 0, ErrCacheUnsupported
	}
	defer mounts.Close()
	if !cacheExt4Mount(mounts, st.Mnt_id) {
		return 0, ErrCacheUnsupported
	}
	// A legacy ext2/ext3 volume can be mounted via the ext4 driver. Require
	// the ext4 extent feature on the admitted directory, not just the driver.
	const extents = 0x80000
	if flags, err := unix.IoctlGetInt(fd, unix.FS_IOC_GETFLAGS); err != nil || flags&extents == 0 {
		return 0, ErrCacheUnsupported
	}
	return fs.Bsize, nil
}

func cacheExt4Mount(mounts io.Reader, id uint64) bool {
	scanner := bufio.NewScanner(io.LimitReader(mounts, 4<<20))
	want := strconv.FormatUint(id, 10)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 10 || fields[0] != want {
			continue
		}
		for i := 6; i+3 < len(fields); i++ {
			if fields[i] == "-" {
				return fields[i+1] == "ext4"
			}
		}
		return false
	}
	return false
}

func checkCacheUnixFlags(fd int, _ unix.Stat_t) error {
	const encoded = 0x4 | 0x800 // FS_COMPR_FL | FS_ENCRYPT_FL
	if flags, err := unix.IoctlGetInt(fd, unix.FS_IOC_GETFLAGS); err != nil || flags&encoded != 0 {
		return errCacheObject
	}
	return nil
}

func preallocateCache(fd int, size int64) error { return unix.Fallocate(fd, 0, 0, size) }

func renameCacheNoReplace(fd int, from, to string) error {
	return unix.Renameat2(fd, from, fd, to, unix.RENAME_NOREPLACE)
}
