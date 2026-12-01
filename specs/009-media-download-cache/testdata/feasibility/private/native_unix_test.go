//go:build linux || darwin

package privateprobe

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestUnixNoReplaceAndMarker(t *testing.T) {
	dir := privateProbeRoot(t)
	root, err := unix.Open(dir, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(root)
	stage, err := unix.Openat(root, "stage", unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(stage)
	marker := make([]byte, 32)
	if _, err := rand.Read(marker); err != nil {
		t.Fatal(err)
	}
	if err := unix.Fsetxattr(stage, "user.whatsapp-mcp-probe", marker, 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.Fsync(stage); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(dir, "final")
	if err := os.WriteFile(final, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := probeRenameNoReplace(root, "stage", "final"); !errors.Is(err, unix.EEXIST) {
		t.Fatalf("rename to an occupied name: %v", err)
	}
	if b, err := os.ReadFile(final); err != nil || string(b) != "unrelated" {
		t.Fatalf("unrelated file did not survive: %q, %v", b, err)
	}
	if err := unix.Unlinkat(root, "final", 0); err != nil {
		t.Fatal(err)
	}
	if err := probeRenameNoReplace(root, "stage", "final"); err != nil {
		t.Fatal(err)
	}
	if err := unix.Fsync(root); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Openat(root, "final", unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	var before, after unix.Stat_t
	if err := unix.Fstat(stage, &before); err != nil {
		t.Fatal(err)
	}
	if err := unix.Fstat(fd, &after); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(marker))
	n, err := unix.Fgetxattr(fd, "user.whatsapp-mcp-probe", got)
	if err != nil || n != len(marker) || !bytes.Equal(got, marker) || before.Dev != after.Dev || before.Ino != after.Ino || after.Nlink != 1 {
		t.Fatalf("published name does not identify the marked private object: %v", err)
	}
}
