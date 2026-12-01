package private

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCacheNTFSObjectLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache")
	if err := MkdirAll(path); err != nil {
		t.Fatal(err)
	}
	r, err := OpenCacheRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	stage, proof, err := r.CreateCacheStage()
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	if replacement, _, err := r.CreateCacheStage(); err == nil {
		replacement.Close()
		t.Fatal("exclusive stage creation replaced an existing object")
	}
	cluster, _ := r.AllocationGeometry()
	wrong := proof
	wrong[79] ^= 1
	if err := r.ReserveCacheFile(stage, wrong, 2*cluster); !errors.Is(err, errCacheObject) {
		t.Fatalf("reservation accepted wrong proof: %v", err)
	}
	if err := r.ReserveCacheFile(stage, proof, 2*cluster); err != nil {
		t.Fatal(err)
	}
	if bytes, err := r.CacheFileAllocation(stage); err != nil || bytes != 2*cluster {
		t.Fatalf("allocation = %d, %v", bytes, err)
	}
	if _, err := stage.WriteString("synthetic attachment"); err != nil {
		t.Fatal(err)
	}
	if err := stage.Truncate(cluster + 1); err != nil {
		t.Fatal(err)
	}
	if err := r.ReserveCacheFile(stage, proof, cluster); !errors.Is(err, errCacheObject) {
		t.Fatalf("reservation accepted an allocation below EOF: %v", err)
	}
	if info, err := stage.Stat(); err != nil || info.Size() != cluster+1 {
		t.Fatalf("refused reservation changed EOF: %v, %v", info, err)
	}
	const final = "0000000000000000000000000000000000000000000000000000000000000000.bin"
	finalPath := filepath.Join(path, final)
	if err := os.WriteFile(finalPath, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.MoveCacheFile(stage, CacheStageName, final, proof); err == nil {
		t.Fatal("rename replaced an existing object")
	}
	if data, err := os.ReadFile(finalPath); err != nil || string(data) != "unrelated" {
		t.Fatalf("unrelated file changed: %q, %v", data, err)
	}
	if err := os.Remove(finalPath); err != nil {
		t.Fatal(err)
	}
	if err := r.MoveCacheFile(stage, CacheStageName, final, proof); err != nil {
		t.Fatal(err)
	}
	if err := r.RemoveCacheFile(stage, final, wrong); err == nil {
		t.Fatal("removed object with wrong marker")
	}
	if err := stage.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := r.OpenCacheFile(final, proof, true)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data := make([]byte, len("synthetic attachment"))
	if n, err := f.Read(data); n != len(data) || err != nil || string(data) != "synthetic attachment" {
		t.Fatalf("published data: %q, %v", data, err)
	}
	if err := r.RemoveCacheFile(f, final, proof); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(finalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed file still present: %v", err)
	}
}

func TestCacheRootAdmissionAndBinding(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, "private")
	if err := MkdirAll(path); err != nil {
		t.Fatal(err)
	}
	r, err := OpenCacheRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cluster, record := r.AllocationGeometry()
	if cluster <= 0 || record <= 0 || r.Identity() == (FileID{}) {
		t.Fatal("invalid native geometry or identity")
	}
	if err := r.CheckBinding(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, filepath.Join(parent, "old")); err != nil {
		t.Fatal(err)
	}
	if err := MkdirAll(path); err != nil {
		t.Fatal(err)
	}
	if err := r.CheckBinding(); err == nil {
		t.Fatal("accepted substituted root")
	}
}

func TestCacheRootRefusesUnsafeInputs(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, "private")
	if err := MkdirAll(path); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenCacheRoot("relative"); err == nil {
		t.Fatal("accepted relative path")
	}
	file := filepath.Join(parent, "file")
	if err := os.WriteFile(file, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenCacheRoot(file); err == nil {
		t.Fatal("accepted file as root")
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "unrelated" {
		t.Fatalf("unrelated file changed: %q %v", got, err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Logf("symlink creation unavailable: %v", err)
	} else if _, err := OpenCacheRoot(link); err == nil {
		t.Fatal("accepted linked root")
	}
	if _, err := OpenCacheRoot(filepath.Join(parent, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing root: %v", err)
	}
}
