package private

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// TemporaryInfix comes between a published name and the random part of its temporary name, so a caller can
// recognise what a stopped process left behind.
const TemporaryInfix = ".tmp-"

var errPublishName = errors.New("not a plain file name")

// PublishNew writes data as the private file name in the private directory dir. The file appears under its
// name complete or not at all. An existing entry of that name is never replaced: the error matches fs.ErrExist.
// The published file never has a second hard link.
func PublishNew(dir, name string, data []byte) error {
	return publish(dir, name, data, false, nil)
}

// PublishReplace writes data as PublishNew does, but replaces an existing private regular file. Anything else
// under that name, a link included, is refused and left as it is.
func PublishReplace(dir, name string, data []byte) error {
	return publish(dir, name, data, true, nil)
}

// publish calls fail, which only tests set, before each step that can fail on a real system.
func publish(dir, name string, data []byte, replace bool, fail func(step string) error) (err error) {
	if name == "" || name == "." || name == ".." || name != filepath.Base(name) {
		return errPublishName
	}
	step := func(s string) error {
		if fail == nil {
			return nil
		}
		return fail(s)
	}
	if err := CheckDir(dir); err != nil {
		return err
	}
	if replace {
		if _, err := CheckFile(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	d, err := openPublishDir(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	temporary := name + TemporaryInfix + rand.Text()
	f, err := createTemporary(d, dir, temporary)
	if err != nil {
		return fmt.Errorf("create a temporary file: %w", err)
	}
	published := false
	defer func() {
		if !published {
			err = errors.Join(err, discardTemporary(d, f, temporary))
		}
		// Every byte was flushed before the file was published.
		_ = f.Close()
	}()
	if err := errors.Join(checkFile(f), checkFileStrict(f)); err != nil {
		return err
	}
	if err := writeSynced(f, data, step); err != nil {
		return fmt.Errorf("write a temporary file: %w", err)
	}
	if err := step("rename"); err != nil {
		return err
	}
	if err := renameTemporary(d, f, temporary, name, replace); err != nil {
		return err
	}
	published = true
	return d.Sync()
}

func writeSynced(f *os.File, data []byte, step func(string) error) error {
	if err := step("write"); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := step("sync"); err != nil {
		return err
	}
	return f.Sync()
}

// unsupportedRename names the cause when the file system cannot publish a file without the risk of replacing
// another one. Nothing falls back to a weaker method.
func unsupportedRename(cause error) error {
	return &Error{
		Problem: fmt.Sprintf("its file system cannot publish a file without replacing an existing one (%v)", cause),
		Fix:     "use a directory on a local file system such as NTFS, ext4 or APFS",
	}
}
