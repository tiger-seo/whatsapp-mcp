//go:build linux || darwin

package private

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPublishModeAndUmask(t *testing.T) {
	dir := privateTemp(t)
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	if err := PublishNew(dir, "secret", []byte("x\n")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "secret")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
}

func TestPublishRefusesReadableTarget(t *testing.T) {
	dir := privateTemp(t)
	path := filepath.Join(dir, "secret")
	if err := PublishNew(dir, "secret", []byte("kept\n")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	var pe *Error
	if err := PublishReplace(dir, "secret", []byte("lost\n")); !errors.As(err, &pe) {
		t.Errorf("error = %v, want an *Error", err)
	}
	wantContent(t, path, "kept\n")
	wantNames(t, dir, "secret")
}

func TestPublishUnsupported(t *testing.T) {
	for _, cause := range []error{unix.EINVAL, unix.ENOTSUP, unix.ENOSYS} {
		var pe *Error
		if err := noReplaceError(cause); !errors.As(err, &pe) {
			t.Errorf("%v: error = %v, want an *Error that names the cause", cause, err)
		}
	}
}

// The data directory may be on a memory file system, which is another implementation of the rename.
func TestPublishOnTmpfs(t *testing.T) {
	base, err := os.MkdirTemp("/dev/shm", "publish-")
	if err != nil {
		t.Skipf("no memory file system at /dev/shm: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	dir := filepath.Join(base, "p")
	if err := MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	checkPublish(t, dir)
}
