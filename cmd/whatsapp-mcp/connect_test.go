package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectIsRefusedOutsideStdio(t *testing.T) {
	const url = "http://127.0.0.1:8000/mcp"
	for _, command := range []string{"serve", "status", "pair", "stdio"} {
		dir := filepath.Join(t.TempDir(), "data")
		var stdout, stderr strings.Builder
		code := run([]string{command, "--data-dir", dir, "--connect", url}, strings.NewReader(""), &stdout, &stderr, nil)
		if code != exitUsage || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Errorf("%s: exit %d, %d bytes of stdout, stderr %q; want exit 2 with a reason", command, code, stdout.Len(), stderr.String())
		}
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the data directory was touched: %v", command, err)
		}
	}
}
