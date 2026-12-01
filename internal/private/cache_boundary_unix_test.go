//go:build linux || darwin

package private

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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

func TestCacheUnixDeniesUnrelatedIdentity(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires a runner already able to start a child with a different UID")
	}
	base := os.Getenv("WA_CACHE_TEST_PARENT")
	if base == "" {
		base = os.TempDir()
	}
	base, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := os.MkdirTemp(base, "whatsapp-cache-access-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(parent); err != nil {
			t.Error(err)
		}
	})
	if err := os.Chmod(parent, 0711); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "downloads")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := OpenCacheRoot(path)
	if errors.Is(err, ErrCacheUnsupported) && os.Getenv("WA_CACHE_TEST_PARENT") == "" {
		t.Skip("temporary directory is not on an admitted filesystem")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	stage, _, err := root.CreateCacheStage()
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	const payload = "synthetic private attachment"
	if _, err := stage.WriteString(payload); err != nil {
		t.Fatal(err)
	}
	control := filepath.Join(parent, "readable-control")
	if err := os.WriteFile(control, []byte("control\n"), 0644); err != nil {
		t.Fatal(err)
	}
	stagePath := filepath.Join(path, CacheStageName)
	probePath := filepath.Join(path, "unexpected")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// Open the public control through the same ancestors to distinguish a
	// privacy denial from an inaccessible fixture or a failed child launch.
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `
		test "$(/usr/bin/id -u)" = 65534 || exit 1
		read -r control < "$1" && test "$control" = control || exit 2
		( : < "$2" ) 2>/dev/null && exit 3
		( : >> "$2" ) 2>/dev/null && exit 4
		( : > "$3" ) 2>/dev/null && exit 5
		exit 0`, "cache-access-test", control, stagePath, probePath)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("unrelated UID access check (exit 2 is control failure, 3-5 unexpected access): %v: %s", err, output)
	}
	if data, err := os.ReadFile(stagePath); err != nil || string(data) != payload {
		t.Fatalf("owned stage changed: %q, %v", data, err)
	}
	if _, err := os.Lstat(probePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unrelated UID changed the cache namespace: %v", err)
	}
}
