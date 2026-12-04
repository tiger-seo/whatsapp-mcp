//go:build linux || darwin

package private

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func cacheTestPath(t *testing.T) string {
	t.Helper()
	base := os.Getenv("WA_CACHE_TEST_PARENT")
	if base == "" {
		base = t.TempDir()
	}
	base, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	path, err := os.MkdirTemp(base, "cache-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(path) })
	return path
}

func TestCacheUnixLifecycle(t *testing.T) {
	path := cacheTestPath(t)
	r, err := OpenCacheRoot(path)
	if errors.Is(err, ErrCacheUnsupported) && os.Getenv("WA_CACHE_TEST_PARENT") == "" {
		t.Skip("temporary directory is not on an admitted filesystem")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	stage := filepath.Join(path, CacheStageName)
	f, proof, err := r.createCacheStage(func(int, string, []byte, int) error { return unix.ENOTSUP })
	if f != nil || proof != [80]byte{} || !errors.Is(err, unix.ENOTSUP) {
		t.Fatalf("unsupported marker returned ownership: %v", err)
	}
	if f, err := r.OpenCacheFile(CacheStageName, proof, true); f != nil || !errors.Is(err, errCacheObject) {
		t.Fatalf("unmarked file accepted: %v", err)
	}
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	f, proof, err = r.CreateCacheStage()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if second, _, err := r.CreateCacheStage(); !errors.Is(err, os.ErrExist) || second != nil {
		t.Fatalf("exclusive creation: %v", err)
	}
	cluster, _ := r.AllocationGeometry()
	for i := 0; i < 2; i++ {
		if err := r.ReserveCacheFile(f, proof, 2*cluster); err != nil {
			t.Fatal(err)
		}
		if got, err := r.CacheFileAllocation(f); got != 2*cluster || err != nil {
			t.Fatalf("allocated %d: %v", got, err)
		}
		if err := f.Truncate(0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.WriteString("owned"); err != nil {
		t.Fatal(err)
	}
	const final = "0000000000000000000000000000000000000000000000000000000000000000.bin"
	finalPath := filepath.Join(path, final)
	if err := os.Link(stage, finalPath); err != nil {
		t.Fatal(err)
	}
	if err := r.RemoveCacheFile(f, CacheStageName, proof); !errors.Is(err, errCacheObject) {
		t.Fatalf("hard-linked file not refused: %v", err)
	}
	if err := os.Remove(finalPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(finalPath, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.MoveCacheFile(f, CacheStageName, final, proof); !errors.Is(err, os.ErrExist) {
		t.Fatalf("occupied destination: %v", err)
	}
	if got, err := os.ReadFile(finalPath); string(got) != "unrelated" || err != nil {
		t.Fatalf("occupied destination changed: %q, %v", got, err)
	}
	if err := os.Remove(finalPath); err != nil {
		t.Fatal(err)
	}
	if err := r.MoveCacheFile(f, CacheStageName, final, proof); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(finalPath, 0644); err != nil {
		t.Fatal(err)
	}
	var permission *Error
	if another, err := r.OpenCacheFile(final, proof, false); another != nil || !errors.As(err, &permission) || !strings.HasPrefix(permission.Fix, "run: chmod 600 ") {
		t.Fatalf("unsafe mode or missing corrective command: %v", err)
	}
	if info, err := os.Stat(finalPath); err != nil || info.Mode().Perm() != 0644 {
		t.Fatalf("refusal changed permissions: %v, %v", info, err)
	}
	if err := os.Chmod(finalPath, 0600); err != nil {
		t.Fatal(err)
	}
	wrong := proof
	wrong[79] ^= 1
	if err := r.RemoveCacheFile(f, final, wrong); !errors.Is(err, errCacheObject) {
		t.Fatalf("marker mismatch: %v", err)
	}
	if err := r.RemoveCacheFile(f, final, proof); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(stage, 0600); err != nil {
		t.Fatal(err)
	}
	if f, err := r.OpenCacheFile(CacheStageName, proof, true); f != nil || !errors.Is(err, errCacheObject) {
		t.Fatalf("non-regular object: %v", err)
	}
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, stage); err != nil {
		t.Fatal(err)
	}
	if f, err := r.OpenCacheFile(CacheStageName, proof, true); f != nil || !errors.Is(err, errCacheObject) {
		t.Fatalf("linked object: %v", err)
	}
	if alias, err := OpenCacheRoot(stage); alias != nil || err == nil {
		t.Fatalf("accepted root alias: %v", err)
	}
	moved := path + "-old"
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(moved) })
	if f, err := r.OpenCacheFile(CacheRollbackName, proof, true); f != nil || !errors.Is(err, errCacheObject) {
		t.Fatalf("missing root reported as an absent object: %v", err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := r.CheckBinding(); !errors.Is(err, errCacheObject) {
		t.Fatalf("accepted substituted root: %v", err)
	}
}
