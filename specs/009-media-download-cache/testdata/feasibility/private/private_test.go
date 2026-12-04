package privateprobe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/tiger-seo/whatsapp-mcp/internal/private"
)

func privateProbeRoot(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := private.CheckDir(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPinnedRootExclusiveStage(t *testing.T) {
	dir := privateProbeRoot(t)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	stage, err := root.OpenFile("stage", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stage.Close() })
	id, err := private.FileIDOf(stage)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := root.OpenFile("stage", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600); !errors.Is(err, fs.ErrExist) {
		if other != nil {
			_ = other.Close()
		}
		t.Fatalf("exclusive open on an occupied name: %v", err)
	}
	if got, err := private.CheckFile(filepath.Join(dir, "stage")); err != nil || got != id {
		t.Fatalf("stage name does not resolve to the private open object: %v", err)
	}
	if outside, err := root.Open("../unrelated"); err == nil {
		_ = outside.Close()
		t.Fatal("pinned root allowed an escaping name")
	}
}
