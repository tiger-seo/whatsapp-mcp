package cache

import (
	"fmt"
	"testing"
)

// supportedFilesystem is the only filesystem the cache may write to on each operating system. Linux
// reports ext2, ext3 and ext4 with one magic number; the required reservation call separates them.
var supportedFilesystem = map[string]string{"windows": "NTFS", "linux": "ext-family", "darwin": "apfs"}

// checkFilesystem refuses a filesystem name the allocation probes have no native evidence for.
func checkFilesystem(goos, name string) error {
	if want, ok := supportedFilesystem[goos]; !ok || name != want {
		return fmt.Errorf("unsupported filesystem %q on %s", name, goos)
	}
	return nil
}

func TestUnknownFilesystemRefused(t *testing.T) {
	for _, tc := range []struct {
		goos, name string
		allowed    bool
	}{
		{"windows", "NTFS", true},
		{"linux", "ext-family", true},
		{"darwin", "apfs", true},
		{"windows", "ReFS", false},
		{"windows", "FAT32", false},
		{"windows", "exFAT", false},
		{"windows", "", false},
		{"windows", "apfs", false},
		{"linux", "magic 0x9123683e", false}, // btrfs
		{"linux", "magic 0x58465342", false}, // XFS
		{"linux", "NTFS", false},
		{"darwin", "hfs", false},
		{"darwin", "ext-family", false},
		{"freebsd", "ufs", false},
		{"freebsd", "", false},
	} {
		if err := checkFilesystem(tc.goos, tc.name); (err == nil) != tc.allowed {
			t.Errorf("%s %q: allowed=%t, error=%v", tc.goos, tc.name, tc.allowed, err)
		}
	}
}
