//go:build linux || darwin

package token

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/tiger-seo/whatsapp-mcp/internal/private"
)

func TestModeIsOwnerOnly(t *testing.T) {
	dir := dataDir(t)
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	if _, err := Create(dir); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(Path(dir)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
}

func TestExtraPermissions(t *testing.T) {
	for _, mode := range []os.FileMode{0o640, 0o604, 0o660} {
		dir := dataDir(t)
		path := writeFile(t, dir, FileName, example+"\n")
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		refused(t, dir)
		wantContent(t, path, example+"\n")
		var problem *private.Error
		if _, err := Load(dir); !errors.As(err, &problem) || !strings.HasPrefix(problem.Fix, "run: chmod 600 ") {
			t.Errorf("mode %04o: %v, want a chmod 600 remedy", mode, err)
		}
	}
}

func TestFIFO(t *testing.T) {
	dir := dataDir(t)
	if err := syscall.Mkfifo(Path(dir), 0o600); err != nil {
		t.Fatal(err)
	}
	refused(t, dir)
}
