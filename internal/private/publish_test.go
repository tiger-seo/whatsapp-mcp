package private

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func wantNames(t *testing.T, dir string, want ...string) {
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
		t.Errorf("content = %q, %v; want %q", data, err, want)
	}
}

// checkPublish runs the whole contract in dir, a private directory on the file system under test.
func checkPublish(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, "secret")
	if err := PublishNew(dir, "secret", []byte("first\n")); err != nil {
		t.Fatalf("PublishNew: %v", err)
	}
	if _, err := CheckFile(path); err != nil {
		t.Errorf("published file: %v", err)
	}
	wantContent(t, path, "first\n")
	wantNames(t, dir, "secret")

	if err := PublishNew(dir, "secret", []byte("second\n")); !errors.Is(err, fs.ErrExist) {
		t.Errorf("PublishNew over an existing file: %v, want fs.ErrExist", err)
	}
	wantContent(t, path, "first\n")
	wantNames(t, dir, "secret")

	before, err := CheckFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := PublishReplace(dir, "secret", []byte("third\n")); err != nil {
		t.Fatalf("PublishReplace: %v", err)
	}
	after, err := CheckFile(path)
	if err != nil || after == before {
		t.Errorf("replaced file: identity %v then %v, %v; want another file", before, after, err)
	}
	wantContent(t, path, "third\n")
	wantNames(t, dir, "secret")

	if err := PublishReplace(dir, "other", []byte("new\n")); err != nil {
		t.Fatalf("PublishReplace with no file there: %v", err)
	}
	wantContent(t, filepath.Join(dir, "other"), "new\n")
	wantNames(t, dir, "other", "secret")
}

func TestPublish(t *testing.T) {
	checkPublish(t, privateTemp(t))
}

func TestPublishRemovesTemporaryOnFailure(t *testing.T) {
	for _, step := range []string{"write", "sync", "rename"} {
		for _, replace := range []bool{false, true} {
			dir := privateTemp(t)
			if replace {
				if err := PublishNew(dir, "secret", []byte("kept\n")); err != nil {
					t.Fatal(err)
				}
			}
			injected := errors.New("injected")
			err := publish(dir, "secret", []byte("lost\n"), replace, func(s string) error {
				if s == step {
					return injected
				}
				return nil
			})
			if !errors.Is(err, injected) {
				t.Errorf("%s, replace %v: error = %v, want the injected one", step, replace, err)
			}
			if replace {
				wantNames(t, dir, "secret")
				wantContent(t, filepath.Join(dir, "secret"), "kept\n")
			} else {
				wantNames(t, dir)
			}
		}
	}
}

func TestPublishRefusals(t *testing.T) {
	dir := privateTemp(t)
	for _, name := range []string{"", ".", "..", "a/b", filepath.Join("a", "b")} {
		if err := PublishNew(dir, name, nil); err == nil {
			t.Errorf("name %q was accepted", name)
		}
	}
	if err := PublishNew(filepath.Join(dir, "missing"), "secret", nil); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing directory: %v, want fs.ErrNotExist", err)
	}

	// A second hard link is refused by both, and left as it is.
	path := filepath.Join(dir, "secret")
	if err := PublishNew(dir, "secret", []byte("kept\n")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, filepath.Join(dir, "twin")); err != nil {
		t.Fatal(err)
	}
	if err := PublishNew(dir, "secret", []byte("lost\n")); !errors.Is(err, fs.ErrExist) {
		t.Errorf("PublishNew over a linked file: %v, want fs.ErrExist", err)
	}
	wantError(t, PublishReplace(dir, "secret", []byte("lost\n")), errHardLnk)
	wantContent(t, path, "kept\n")
	wantNames(t, dir, "secret", "twin")

	// A directory under the name is not replaced either.
	sub := privateTemp(t)
	if err := os.Mkdir(filepath.Join(sub, "secret"), 0o700); err != nil {
		t.Fatal(err)
	}
	wantError(t, PublishReplace(sub, "secret", nil), errIrreg)
	wantNames(t, sub, "secret")
}

func TestPublishSymlinkTarget(t *testing.T) {
	dir := privateTemp(t)
	target, check := sentinel(t)
	if err := os.Symlink(target, filepath.Join(dir, "secret")); err != nil {
		t.Skipf("cannot create a symbolic link: %v", err)
	}
	if err := PublishNew(dir, "secret", []byte("lost\n")); !errors.Is(err, fs.ErrExist) {
		t.Errorf("PublishNew over a link: %v, want fs.ErrExist", err)
	}
	wantError(t, PublishReplace(dir, "secret", []byte("lost\n")), errLinkF)
	check()
	wantNames(t, dir, "secret")
}
