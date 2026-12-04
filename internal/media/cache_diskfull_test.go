//go:build windows || linux || darwin

package media

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

// The operator supplies a pre-filled disposable volume. This test never fills,
// provisions, or mounts a volume; it attempts only one bounded allocation.
func TestDownloadCacheRealDiskFull(t *testing.T) {
	parent := os.Getenv("WA_CACHE_DISKFULL_PARENT")
	if parent == "" {
		t.Skip("WA_CACHE_DISKFULL_PARENT is not set to an isolated, pre-filled supported volume")
	}
	if !filepath.IsAbs(parent) || filepath.Clean(parent) != parent {
		t.Fatal("fixture path must be absolute and clean")
	}
	free, total, err := cacheTestDiskSpace(parent)
	if err != nil {
		t.Fatal(err)
	}
	if total > 512<<20 || free < 1<<20 || free >= cacheStageBytes || free >= total {
		t.Fatalf("not a small, nearly full test volume: capacity=%d available=%d", total, free)
	}
	dir, err := private.MkdirTemp(parent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove disk-full fixture: %v", err)
		}
	})
	root, err := private.OpenCacheRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	probe := diskFullAdmission{dir: dir}
	pending := store.MediaCacheEntry{State: store.CacheReserved, Object: store.MediaCacheObject{Bytes: 1, Allocation: cacheStageBytes + 64<<10}}
	if _, err := reserveCacheFill(context.Background(), &probe, store.MediaCacheEntry{}, pending, cacheStageBytes, cacheStageBytes); err != downloadapi.CapacityExceeded || probe.writes != 0 {
		t.Fatalf("admission on low disk: %v, journal writes=%d", err, probe.writes)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("admission refusal created an object: %v, %v", entries, err)
	}
	// Bypass admission only in this test to observe and classify the actual
	// native allocation failure that could race a previously good probe.
	stage, proof, err := root.CreateCacheStage()
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	if err := root.ReserveCacheFile(stage, proof, cacheStageBytes); err == nil || cacheDiskError(err) != downloadapi.CapacityExceeded {
		t.Fatalf("native 16 MiB allocation did not report disk full: %v", err)
	} else {
		t.Logf("capacity=%d available=%d native error=%v", total, free, err)
	}
	if err := root.RemoveCacheFile(stage, private.CacheStageName, proof); err != nil {
		t.Fatal(err)
	}
}

type diskFullAdmission struct {
	dir    string
	writes int
}

func (d *diskFullAdmission) FreshFreeBytes() (uint64, error) {
	free, _, err := cacheTestDiskSpace(d.dir)
	return free, err
}

func (d *diskFullAdmission) UpdateMediaCache(context.Context, store.MediaCacheEntry, store.MediaCacheEntry) error {
	d.writes++
	return nil
}
