//go:build linux || darwin

package private

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCacheUnixDirectoryRefusalPreservesPermissions(t *testing.T) {
	path := cacheTestPath(t)
	if err := os.Chmod(path, 0755); err != nil {
		t.Fatal(err)
	}
	f, _, err := openCacheDirectory(path)
	if f != nil {
		f.Close()
		t.Fatal("accepted nonprivate cache directory")
	}
	var permission *Error
	if !errors.As(err, &permission) || !strings.HasPrefix(permission.Fix, "run: chmod 700 ") {
		t.Fatalf("missing permission refusal or corrective command: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0755 {
		t.Fatalf("refusal changed permissions: %v, %v", info, err)
	}
}

func TestCacheUnixRefusesUntrustedAncestor(t *testing.T) {
	parent := cacheTestPath(t)
	path := filepath.Join(parent, "cache")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0700) })
	f, _, err := openCacheDirectory(path)
	if f != nil {
		f.Close()
		t.Fatal("accepted cache below writable ancestor")
	}
	var permission *Error
	if !errors.As(err, &permission) || !strings.Contains(permission.Problem, "ancestor") {
		t.Fatalf("missing ancestor refusal: %v", err)
	}
	if info, err := os.Stat(parent); err != nil || info.Mode().Perm() != 0777 {
		t.Fatalf("refusal changed ancestor permissions: %v, %v", info, err)
	}
	if entries, err := os.ReadDir(path); err != nil || len(entries) != 0 {
		t.Fatalf("refusal changed cache directory: %v, %v", entries, err)
	}
}
