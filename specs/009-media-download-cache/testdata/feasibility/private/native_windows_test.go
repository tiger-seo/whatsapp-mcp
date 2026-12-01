package privateprobe

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"golang.org/x/sys/windows"
)

func TestWindowsHandleRenameAndRemoval(t *testing.T) {
	dir := privateProbeRoot(t)
	rootName, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	root, err := windows.CreateFile(rootName, windows.FILE_GENERIC_READ|windows.FILE_GENERIC_WRITE, share, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(root)
	stageName, err := windows.NewNTUnicodeString("stage")
	if err != nil {
		t.Fatal(err)
	}
	attrs := windows.OBJECT_ATTRIBUTES{RootDirectory: root, ObjectName: stageName}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var status windows.IO_STATUS_BLOCK
	var handle windows.Handle
	if err := windows.NtCreateFile(&handle, windows.FILE_GENERIC_READ|windows.FILE_GENERIC_WRITE|windows.DELETE, &attrs, &status,
		nil, windows.FILE_ATTRIBUTE_NORMAL, share, windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0); err != nil {
		t.Fatal(err)
	}
	stage := os.NewFile(uintptr(handle), "stage")
	defer stage.Close()
	var filesystem [32]uint16
	if err := windows.GetVolumeInformationByHandle(handle, nil, 0, nil, nil, nil, &filesystem[0], uint32(len(filesystem))); err != nil {
		t.Fatal(err)
	}
	t.Logf("native filesystem: %s", windows.UTF16ToString(filesystem[:]))
	if _, err := stage.WriteString("owned"); err != nil {
		t.Fatal(err)
	}
	if err := stage.Sync(); err != nil {
		t.Fatal(err)
	}
	id, err := private.FileIDOf(stage)
	if err != nil {
		t.Fatal(err)
	}
	// Test whether a flushed named stream follows the file, not whether it is crash-durable.
	const stream = ":whatsapp-mcp-probe"
	marker := make([]byte, 32)
	if _, err := rand.Read(marker); err != nil {
		t.Fatal(err)
	}
	openMarker := func(path string, access, disposition uint32) (*os.File, error) {
		name, err := windows.UTF16PtrFromString(path + stream)
		if err != nil {
			return nil, err
		}
		h, err := windows.CreateFile(name, access, share, nil, disposition, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return nil, err
		}
		return os.NewFile(uintptr(h), "marker"), nil
	}
	mark, err := openMarker(filepath.Join(dir, "stage"), windows.GENERIC_WRITE, windows.CREATE_NEW)
	if err != nil {
		t.Fatal(err)
	}
	defer mark.Close()
	if _, err := mark.Write(marker); err != nil {
		t.Fatal(err)
	}
	if err := mark.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := mark.Close(); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(dir, "final")
	if err := os.WriteFile(final, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	// Use the native structure with ReplaceIfExists left clear and a root-relative name.
	info := struct {
		Flags      uint32
		Root       windows.Handle
		NameLength uint32
		Name       [5]uint16
	}{Root: root, NameLength: 10, Name: [5]uint16{'f', 'i', 'n', 'a', 'l'}}
	n := uint32(unsafe.Offsetof(info.Name) + unsafe.Sizeof(info.Name))
	rename := func() error {
		return windows.NtSetInformationFile(handle, &status, (*byte)(unsafe.Pointer(&info)), n, windows.FileRenameInformation)
	}
	if err := rename(); err == nil {
		t.Fatal("no-replace rename overwrote an unrelated file")
	}
	if b, err := os.ReadFile(final); err != nil || string(b) != "unrelated" {
		t.Fatalf("unrelated file did not survive: %q, %v", b, err)
	}
	if err := os.Remove(final); err != nil {
		t.Fatal(err)
	}
	if err := rename(); err != nil {
		t.Fatalf("rename to free name: %v", err)
	}
	if got, err := private.CheckFile(final); err != nil || got != id {
		t.Fatalf("renamed object has wrong identity or privacy: %v", err)
	}
	readMarker, err := openMarker(final, windows.GENERIC_READ, windows.OPEN_EXISTING)
	if err != nil {
		t.Fatal(err)
	}
	defer readMarker.Close()
	got, err := io.ReadAll(io.LimitReader(readMarker, int64(len(marker)+1)))
	if err != nil || !bytes.Equal(got, marker) {
		t.Fatalf("ownership marker did not follow the renamed file: %v", err)
	}
	if err := readMarker.Close(); err != nil {
		t.Fatal(err)
	}
	deleteFile := byte(1)
	if err := windows.SetFileInformationByHandle(handle, windows.FileDispositionInfo, &deleteFile, 1); err != nil {
		t.Fatal(err)
	}
	if err := stage.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(final); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("handle deletion did not remove the renamed object: %v", err)
	}
}
