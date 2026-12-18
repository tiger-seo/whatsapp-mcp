//go:build linux || darwin

package private

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// openPublishDir holds the directory, so that the temporary file and its final name are in the same one even
// if the path is changed meanwhile.
func openPublishDir(dir string) (*os.File, error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), dir), nil
}

func createTemporary(d *os.File, dir, name string) (*os.File, error) {
	fd, err := unix.Openat(int(d.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), filepath.Join(dir, name)), nil
}

func renameTemporary(d, _ *os.File, from, to string, replace bool) error {
	fd := int(d.Fd())
	if replace {
		return unix.Renameat(fd, from, fd, to)
	}
	return noReplaceError(renameCacheNoReplace(fd, from, to))
}

func noReplaceError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, unix.EEXIST):
		return fmt.Errorf("publish: %w", fs.ErrExist)
	// A file system without the flag answers EINVAL or ENOTSUP, a kernel without the call ENOSYS.
	case errors.Is(err, unix.EINVAL), errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.EOPNOTSUPP), errors.Is(err, unix.ENOSYS):
		return unsupportedRename(err)
	}
	return err
}

func discardTemporary(d, _ *os.File, name string) error {
	return unix.Unlinkat(int(d.Fd()), name, 0)
}
