package token

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/tiger-seo/whatsapp-mcp/internal/private"
)

func dataDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// writeFile puts content under name as a private file, whatever it holds.
func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	if err := private.PublishReplace(dir, name, []byte(content)); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, name)
}

func wantFiles(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if !slices.Equal(got, want) {
		t.Errorf("directory holds %q, want %q", got, want)
	}
}

func wantContent(t *testing.T, path, want string) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || string(data) != want {
		t.Errorf("content changed: %d bytes, %v", len(data), err)
	}
}

const example = "wamcp_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func TestCreateAndLoad(t *testing.T) {
	dir := dataDir(t)
	if _, err := Load(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Load with no token: %v, want fs.ErrNotExist", err)
	}
	value, err := Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(value) != 49 || !regexp.MustCompile(`^wamcp_[A-Za-z0-9_-]{43}$`).MatchString(value) {
		t.Errorf("value has the wrong form (%d characters)", len(value))
	}
	wantContent(t, Path(dir), value+"\n")
	wantFiles(t, dir, FileName)
	if got, err := Load(dir); err != nil || got != value {
		t.Errorf("Load returned another value or failed: %v", err)
	}
	if other := generate(); other == value {
		t.Error("two generated values are equal")
	}
}

func TestCreateKeepsAnExistingEntry(t *testing.T) {
	dir := dataDir(t)
	path := writeFile(t, dir, FileName, "something else\n")
	if _, err := Create(dir); !errors.Is(err, fs.ErrExist) {
		t.Errorf("Create: %v, want fs.ErrExist", err)
	}
	wantContent(t, path, "something else\n")
	wantFiles(t, dir, FileName)
}

func TestLoadRefusesContent(t *testing.T) {
	for name, content := range map[string]string{
		"empty":             "",
		"truncated":         example[:30],
		"no newline":        example,
		"two newlines":      example + "\n\n",
		"carriage return":   example + "\r\n",
		"short":             example[:48] + "\n",
		"long":              example + "A\n",
		"other prefix":      "other_" + example[6:] + "\n",
		"standard alphabet": "wamcp_" + strings.Repeat("A", 42) + "+\n",
		"trailing bits":     "wamcp_" + strings.Repeat("A", 42) + "B\n",
		"inner newline":     "wamcp_" + strings.Repeat("A", 20) + "\n" + strings.Repeat("A", 23) + "\n",
		"129 bytes":         example + "\n" + strings.Repeat("x", 129-len(example)-1),
		"one MiB":           strings.Repeat("x", 1<<20),
	} {
		dir := dataDir(t)
		path := writeFile(t, dir, FileName, content)
		_, err := Load(dir)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: error = %v, want ErrInvalid", name, err)
			continue
		}
		if text := err.Error(); !strings.Contains(text, "token --new") || strings.Contains(text, "AAAA") {
			t.Errorf("%s: error text %q", name, text)
		}
		wantContent(t, path, content)

		// Replace accepts an invalid file that is private.
		value, err := Replace(dir)
		if err != nil {
			t.Errorf("%s: Replace: %v", name, err)
			continue
		}
		if got, err := Load(dir); err != nil || got != value {
			t.Errorf("%s: Load after Replace: %v", name, err)
		}
		wantFiles(t, dir, FileName)
	}
}

func TestReplace(t *testing.T) {
	dir := dataDir(t)
	first, err := Replace(dir)
	if err != nil {
		t.Fatalf("Replace with no token: %v", err)
	}
	second, err := Replace(dir)
	if err != nil || second == first {
		t.Fatalf("second Replace: %v", err)
	}
	if got, err := Load(dir); err != nil || got != second {
		t.Errorf("Load: %v", err)
	}
	wantFiles(t, dir, FileName)
}

// refused checks that no operation accepts the entry under the token's name, and that each leaves it alone.
func refused(t *testing.T, dir string) {
	t.Helper()
	before, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var problem *private.Error
	if _, err := Load(dir); !errors.As(err, &problem) {
		t.Errorf("Load: %v, want a *private.Error", err)
	}
	if _, err := Replace(dir); !errors.As(err, &problem) {
		t.Errorf("Replace: %v, want a *private.Error", err)
	}
	if _, err := Create(dir); !errors.Is(err, fs.ErrExist) {
		t.Errorf("Create: %v, want fs.ErrExist", err)
	}
	after, err := os.ReadDir(dir)
	if err != nil || len(after) != len(before) {
		t.Errorf("entries changed from %d to %d, %v", len(before), len(after), err)
	}
}

func TestSecondHardLink(t *testing.T) {
	dir := dataDir(t)
	path := writeFile(t, dir, FileName, example+"\n")
	if err := os.Link(path, filepath.Join(dir, "twin")); err != nil {
		t.Fatal(err)
	}
	refused(t, dir)
	wantContent(t, path, example+"\n")
}

func TestSymbolicLink(t *testing.T) {
	dir := dataDir(t)
	target := writeFile(t, dataDir(t), FileName, example+"\n")
	if err := os.Symlink(target, Path(dir)); err != nil {
		t.Skipf("cannot create a symbolic link: %v", err)
	}
	refused(t, dir)
	wantContent(t, target, example+"\n")
}

func TestRemoveLeftovers(t *testing.T) {
	dir := dataDir(t)
	// What a process stopped between writing and publishing leaves behind.
	writeFile(t, dir, FileName+private.TemporaryInfix+"ABC", example+"\n")
	writeFile(t, dir, "unrelated", "x")
	if err := os.Mkdir(filepath.Join(dir, FileName+private.TemporaryInfix+"DIR"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(dir); err != nil {
		t.Fatalf("Create beside a leftover: %v", err)
	}
	removed, err := RemoveLeftovers(dir)
	if err != nil || removed != 1 {
		t.Errorf("removed %d, %v; want 1", removed, err)
	}
	wantFiles(t, dir, FileName, FileName+private.TemporaryInfix+"DIR", "unrelated")

	if removed, err := RemoveLeftovers(filepath.Join(dir, "missing")); err != nil || removed != 0 {
		t.Errorf("missing directory: removed %d, %v", removed, err)
	}
}
