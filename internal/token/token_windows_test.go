package token

import (
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/tiger-seo/whatsapp-mcp/internal/private"
)

func TestExtraPermissions(t *testing.T) {
	dir := dataDir(t)
	path := writeFile(t, dir, FileName, example+"\n")
	// BUILTIN\Users, which every local account belongs to.
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /c icacls "` + path + `" /grant *S-1-5-32-545:R`}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("icacls: %v\n%s", err, out)
	}
	refused(t, dir)
	wantContent(t, path, example+"\n")
	var problem *private.Error
	if _, err := Load(dir); !errors.As(err, &problem) || !strings.HasPrefix(problem.Fix, "run: icacls ") {
		t.Errorf("error = %v, want an icacls remedy", err)
	}
}
