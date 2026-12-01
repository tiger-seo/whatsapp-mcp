//go:build linux || darwin

package privateprobe

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const unixProbeMarker = "user.whatsapp-mcp-probe"

func probePrivateStat(fd int, directory bool) (unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return st, err
	}
	typeBits := uint32(unix.S_IFREG)
	mode := uint32(0600)
	if directory {
		typeBits, mode = unix.S_IFDIR, 0700
	}
	if uint32(st.Mode)&unix.S_IFMT != typeBits {
		return st, errors.New("unsafe object type")
	}
	if !directory && st.Nlink != 1 {
		return st, errors.New("unsafe link count")
	}
	if st.Uid != uint32(os.Geteuid()) {
		return st, errors.New("unsafe owner")
	}
	if uint32(st.Mode)&07777 != mode {
		return st, fmt.Errorf("unsafe mode; run chmod %04o '%s'", mode, "<private path>")
	}
	return st, nil
}

func probeOpenRoot(path string) (int, unix.Stat_t, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, unix.Stat_t{}, err
	}
	st, err := probePrivateStat(fd, true)
	if err != nil {
		unix.Close(fd)
		return -1, st, err
	}
	return fd, st, nil
}

func probeRemoveOwned(root int, rootPath string, rootID, fileID unix.Stat_t, name string, marker []byte) error {
	current, currentID, err := probeOpenRoot(rootPath)
	if err != nil {
		return err
	}
	defer unix.Close(current)
	if currentID.Dev != rootID.Dev || currentID.Ino != rootID.Ino {
		return errors.New("root binding changed")
	}
	fd, err := unix.Openat(root, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	st, err := probePrivateStat(fd, false)
	if err != nil {
		return err
	}
	if st.Dev != fileID.Dev || st.Ino != fileID.Ino {
		return errors.New("object binding changed")
	}
	got := make([]byte, len(marker)+1)
	n, err := unix.Fgetxattr(fd, unixProbeMarker, got)
	if err != nil || !bytes.Equal(got[:n], marker) {
		return errors.New("ownership proof missing or mismatched")
	}
	var binding unix.Stat_t
	if err := unix.Fstatat(root, name, &binding, unix.AT_SYMLINK_NOFOLLOW); err != nil || binding.Dev != st.Dev || binding.Ino != st.Ino {
		return errors.New("object binding changed")
	}
	return unix.Unlinkat(root, name, 0)
}

func TestUnixPrivateRefusals(t *testing.T) {
	dir := privateProbeRoot(t)
	root, rootID, err := probeOpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(root)
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Openat(root, "target", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	id, err := probePrivateStat(fd, false)
	if err != nil {
		t.Fatal(err)
	}
	marker := []byte("expected")
	checkUntouched := func(path, want string) {
		t.Helper()
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("target changed: %q, %v", got, err)
		}
	}
	for _, tc := range []struct {
		name   string
		create func(string) error
		want   string
	}{
		{"symlink", func(p string) error { return os.Symlink(target, p) }, ""},
		{"hardlink", func(p string) error { return os.Link(target, p) }, "unsafe link count"},
		{"fifo", func(p string) error { return unix.Mkfifo(p, 0600) }, "unsafe object type"},
		{"directory", func(p string) error { return os.Mkdir(p, 0700) }, "unsafe object type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, tc.name)
			if err := tc.create(path); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(path)
			err := probeRemoveOwned(root, dir, rootID, id, tc.name, marker)
			if tc.want == "" && !errors.Is(err, unix.ELOOP) || tc.want != "" && (err == nil || err.Error() != tc.want) {
				t.Fatalf("wrong refusal: %v", err)
			}
			if _, err := os.Lstat(path); err != nil {
				t.Fatalf("refusal changed the fixture binding: %v", err)
			}
			checkUntouched(target, "unchanged")
		})
	}
	for _, value := range [][]byte{nil, []byte("wrong")} {
		if value != nil {
			if err := unix.Fsetxattr(fd, unixProbeMarker, value, 0); err != nil {
				t.Fatal(err)
			}
		}
		if err := probeRemoveOwned(root, dir, rootID, id, "target", marker); err == nil || !strings.Contains(err.Error(), "ownership proof") {
			t.Fatalf("marker refusal: %v", err)
		}
		checkUntouched(target, "unchanged")
	}
	if err := os.Chmod(target, 0644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		err := probeRemoveOwned(root, dir, rootID, id, "target", marker)
		if err == nil || !strings.Contains(err.Error(), "chmod 0600 '<private path>'") {
			t.Fatalf("mode refusal: %v", err)
		}
	}
	if st, err := os.Stat(target); err != nil || st.Mode().Perm() != 0644 {
		t.Fatalf("mode changed: %v, %v", st, err)
	}
	checkUntouched(target, "unchanged")
	if err := os.Chmod(target, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := probeOpenRoot(dir); err == nil || !strings.Contains(err.Error(), "chmod 0700 '<private path>'") {
		t.Fatalf("root mode refusal: %v", err)
	}
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0755 {
		t.Fatalf("root mode changed: %v, %v", st, err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	old := dir + "-old"
	if err := os.Rename(dir, old); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(old) })
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "target"), []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := probeRemoveOwned(root, dir, rootID, id, "target", marker); err == nil || !strings.Contains(err.Error(), "root binding changed") {
		t.Fatalf("root substitution refusal: %v", err)
	}
	checkUntouched(filepath.Join(old, "target"), "unchanged")
	checkUntouched(filepath.Join(dir, "target"), "replacement")
}
