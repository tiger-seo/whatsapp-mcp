package private

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// openPublishDir holds the directory, so that the rename is relative to it.
func openPublishDir(dir string) (*os.File, error) {
	h, err := openHandle(dir, windows.FILE_GENERIC_READ|windows.FILE_GENERIC_WRITE,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), dir), nil
}

// createTemporary creates a new file, which inherits the private directory's access list. It is opened with
// the right to delete it, which renaming by handle needs, and without sharing that right.
func createTemporary(_ *os.File, dir, name string) (*os.File, error) {
	path := filepath.Join(dir, name)
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE, windows.FILE_SHARE_READ,
		nil, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func renameTemporary(d, f *os.File, _, to string, replace bool) error {
	name := utf16.Encode([]rune(to))
	info := struct {
		Replace uint32
		Root    windows.Handle
		Length  uint32
		Name    [260]uint16
	}{Root: windows.Handle(d.Fd())}
	if len(name) > len(info.Name) {
		return errPublishName
	}
	if replace {
		info.Replace = 1
	}
	info.Length = uint32(copy(info.Name[:], name) * 2)
	var status windows.IO_STATUS_BLOCK
	err := windows.NtSetInformationFile(windows.Handle(f.Fd()), &status, (*byte)(unsafe.Pointer(&info)),
		uint32(unsafe.Offsetof(info.Name))+info.Length, windows.FileRenameInformation)
	var nt windows.NTStatus
	if !errors.As(err, &nt) {
		return err
	}
	switch nt {
	case windows.STATUS_OBJECT_NAME_COLLISION:
		return fmt.Errorf("publish: %w", fs.ErrExist)
	case windows.STATUS_NOT_SUPPORTED, windows.STATUS_INVALID_PARAMETER, windows.STATUS_INVALID_INFO_CLASS, windows.STATUS_NOT_IMPLEMENTED:
		return unsupportedRename(nt.Errno())
	}
	return nt.Errno()
}

// discardTemporary deletes through the handle, so it cannot delete another file that took the name.
func discardTemporary(_, f *os.File, _ string) error {
	flag := byte(1)
	return windows.SetFileInformationByHandle(windows.Handle(f.Fd()), windows.FileDispositionInfo, &flag, 1)
}
