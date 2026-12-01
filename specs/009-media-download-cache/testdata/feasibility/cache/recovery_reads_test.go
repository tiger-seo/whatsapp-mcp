package cache

import (
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/private"
)

var errRecoveryBudget = errors.New("recovery budget exhausted")

func fixtureRoot(t *testing.T) string {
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

// This probe counts bytes returned by actual reads; the clock is injected so
// deadline boundaries can be tested without waiting for a slow device.
func readRecovery(files []*os.File, limit int64, now func() time.Time, deadline time.Time) (int64, error) {
	if len(files) > 2 {
		return 0, errRecoveryBudget
	}
	var used int64
	buf := make([]byte, 32<<10)
	for _, f := range files {
		if !now().Before(deadline) {
			return used, errRecoveryBudget
		}
		info, err := f.Stat()
		if err != nil {
			return used, err
		}
		if info.Size() > limit-used {
			return used, errRecoveryBudget
		}
		hash := sha256.New()
		for remaining := info.Size(); remaining > 0; {
			if !now().Before(deadline) {
				return used, errRecoveryBudget
			}
			chunk := int64(len(buf))
			if remaining < chunk {
				chunk = remaining
			}
			n, err := f.Read(buf[:chunk])
			used += int64(n)
			remaining -= int64(n)
			_, _ = hash.Write(buf[:n])
			if err != nil {
				return used, err
			}
			if n == 0 {
				return used, io.ErrNoProgress
			}
		}
	}
	if !now().Before(deadline) {
		return used, errRecoveryBudget
	}
	return used, nil
}

func TestRecoveryActualReadBudget(t *testing.T) {
	dir := fixtureRoot(t)
	var files []*os.File
	for _, name := range []string{"old", "new", "extra"} {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		block := make([]byte, 32<<10)
		for n := int64(0); n < maxFile; n += int64(len(block)) {
			if _, err := f.Write(block); err != nil {
				t.Fatal(err)
			}
		}
		files = append(files, f)
	}
	start := time.Unix(0, 0)
	for _, tc := range []struct {
		name    string
		count   int
		limit   int64
		advance int
		want    int64
		denied  bool
	}{
		{"two-exact", 2, 2 * maxFile, 0, 2 * maxFile, false},
		{"one-byte-short", 2, 2*maxFile - 1, 0, maxFile, true},
		{"three-objects", 3, 3 * maxFile, 0, 0, true},
		{"deadline-before-first-read", 1, maxFile, 1, 0, true},
		{"deadline-during-read", 1, maxFile, 3, 32 << 10, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, f := range files {
				if _, err := f.Seek(0, io.SeekStart); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			now := func() time.Time {
				calls++
				if tc.advance > 0 && calls >= tc.advance {
					return start.Add(10 * time.Second)
				}
				return start.Add(10*time.Second - time.Nanosecond)
			}
			used, err := readRecovery(files[:tc.count], tc.limit, now, start.Add(10*time.Second))
			if used != tc.want || errors.Is(err, errRecoveryBudget) != tc.denied || (!tc.denied && err != nil) {
				t.Fatalf("read %d, error %v; want %d, denied %v", used, err, tc.want, tc.denied)
			}
		})
	}
}
