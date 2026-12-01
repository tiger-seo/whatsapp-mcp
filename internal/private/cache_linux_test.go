package private

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestCacheLinuxFilesystemRefusal(t *testing.T) {
	for _, fs := range []string{"ext4", "ext3", "ext2", "xfs", "overlay"} {
		line := "22 10 8:1 / /test rw shared:1 - " + fs + " /dev/test rw\n"
		if got := cacheExt4Mount(strings.NewReader(line), 22); got != (fs == "ext4") {
			t.Errorf("mount type %s: admitted = %v", fs, got)
		}
		if cacheExt4Mount(strings.NewReader(line), 23) {
			t.Error("admitted an unmatched mount ID")
		}
	}
	path, err := os.MkdirTemp("/dev/shm", "cache-unsupported-")
	if err != nil {
		t.Skipf("no writable tmpfs fixture: %v", err)
	}
	defer os.RemoveAll(path)
	if r, err := OpenCacheRoot(path); r != nil || !errors.Is(err, ErrCacheUnsupported) {
		t.Fatalf("tmpfs admission: %v", err)
	}
	if entries, err := os.ReadDir(path); err != nil || len(entries) != 0 {
		t.Fatalf("refused filesystem changed: %v, %v", entries, err)
	}
}
