package private

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const cacheStream = ":whatsapp-mcp-cache"

func (r *CacheRoot) openRelative(name string, access, disposition uint32) (*os.File, error) {
	n, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return nil, err
	}
	attrs := windows.OBJECT_ATTRIBUTES{RootDirectory: windows.Handle(r.file.Fd()), ObjectName: n}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var h windows.Handle
	var status windows.IO_STATUS_BLOCK
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	if cacheName(name) {
		// Pin the base name while accessing its ownership stream. Moves and
		// deletion use this exact handle rather than reopening with DELETE.
		share &^= windows.FILE_SHARE_DELETE
	}
	const options = windows.FILE_NON_DIRECTORY_FILE | windows.FILE_OPEN_REPARSE_POINT | windows.FILE_SYNCHRONOUS_IO_NONALERT
	if err := windows.NtCreateFile(&h, access|windows.SYNCHRONIZE|windows.READ_CONTROL, &attrs, &status,
		nil, windows.FILE_ATTRIBUTE_NORMAL, share, disposition, options, 0, 0); err != nil {
		if nt, ok := err.(windows.NTStatus); ok {
			return nil, nt.Errno()
		}
		return nil, err
	}
	return os.NewFile(uintptr(h), filepath.Join(r.path, name)), nil
}

func (r *CacheRoot) checkCacheHandle(f *os.File) (FileID, error) {
	if err := checkFile(f); err != nil {
		return FileID{}, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return FileID{}, err
	}
	const unsafeAttrs = windows.FILE_ATTRIBUTE_SPARSE_FILE | windows.FILE_ATTRIBUTE_COMPRESSED | windows.FILE_ATTRIBUTE_ENCRYPTED
	if info.NumberOfLinks != 1 || info.FileAttributes&unsafeAttrs != 0 {
		return FileID{}, errCacheObject
	}
	id, err := fileID(f)
	if err == nil && (id == (FileID{}) || id.A != r.id.A) {
		err = errCacheObject
	}
	return id, err
}

// CreateCacheStage creates only the fixed stage name. On an uncertain failure,
// it leaves the object for recovery rather than inferring authority from its name.
func (r *CacheRoot) CreateCacheStage() (*os.File, [80]byte, error) {
	return r.createCacheStage(r.openRelative)
}

func (r *CacheRoot) createCacheStage(openMarker func(string, uint32, uint32) (*os.File, error)) (*os.File, [80]byte, error) {
	var marker [32]byte
	if _, err := rand.Read(marker[:]); err != nil {
		return nil, [80]byte{}, err
	}
	if err := r.CheckBinding(); err != nil {
		return nil, [80]byte{}, err
	}
	f, err := r.openRelative(CacheStageName, windows.FILE_GENERIC_READ|windows.FILE_GENERIC_WRITE|windows.DELETE, windows.FILE_CREATE)
	if err != nil {
		return nil, [80]byte{}, fmt.Errorf("create cache stage: %w", err)
	}
	proof, err := r.markCacheStage(f, marker, openMarker)
	if err != nil {
		f.Close()
		return nil, [80]byte{}, err
	}
	return f, proof, nil
}

func (r *CacheRoot) markCacheStage(f *os.File, marker [32]byte, openMarker func(string, uint32, uint32) (*os.File, error)) ([80]byte, error) {
	id, err := r.checkCacheHandle(f)
	if err != nil {
		return [80]byte{}, fmt.Errorf("check cache stage: %w", err)
	}
	m, err := openMarker(CacheStageName+cacheStream, windows.FILE_GENERIC_READ|windows.FILE_GENERIC_WRITE, windows.FILE_CREATE)
	if err != nil {
		return [80]byte{}, fmt.Errorf("create cache marker: %w", err)
	}
	mid, err := r.checkCacheHandle(m)
	if err != nil {
		m.Close()
		return [80]byte{}, fmt.Errorf("check cache marker handle: %w", err)
	}
	if mid != id {
		err = errCacheObject
	}
	if err == nil {
		_, err = m.Write(marker[:])
	}
	if err == nil {
		err = m.Sync()
	}
	if err := errors.Join(err, m.Close()); err != nil {
		return [80]byte{}, fmt.Errorf("write or flush cache marker: %w", err)
	}
	proof := cacheEvidence(r.id, id, marker)
	if err := r.verifyCacheFile(f, CacheStageName, proof); err != nil {
		return [80]byte{}, fmt.Errorf("verify cache stage: %w", err)
	}
	if err := f.Sync(); err != nil {
		return [80]byte{}, fmt.Errorf("flush cache stage: %w", err)
	}
	if err := r.file.Sync(); err != nil {
		return [80]byte{}, fmt.Errorf("flush cache directory: %w", err)
	}
	return proof, nil
}

// OpenCacheFile opens an existing file only when its identity and marker match proof.
func (r *CacheRoot) OpenCacheFile(name string, proof [80]byte, mutate bool) (*os.File, error) {
	if !cacheName(name) {
		return nil, errCacheObject
	}
	if err := r.CheckBinding(); err != nil {
		return nil, cacheBindingError(err)
	}
	access := uint32(windows.FILE_GENERIC_READ)
	if mutate {
		access |= windows.FILE_GENERIC_WRITE | windows.DELETE
	}
	f, err := r.openRelative(name, access, windows.FILE_OPEN)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && r.CheckBinding() != nil {
			return nil, errCacheObject
		}
		return nil, err
	}
	if err := r.verifyCacheFile(f, name, proof); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (r *CacheRoot) verifyCacheFile(f *os.File, name string, proof [80]byte) error {
	if !cacheName(name) {
		return errCacheObject
	}
	if err := r.CheckBinding(); err != nil {
		return cacheBindingError(err)
	}
	id, err := r.checkCacheHandle(f)
	if err != nil {
		return err
	}
	m, err := r.openRelative(name+cacheStream, windows.FILE_GENERIC_READ, windows.FILE_OPEN)
	if err != nil {
		// An existing object without a marker is not equivalent to absence.
		return errCacheObject
	}
	defer m.Close()
	mid, err := r.checkCacheHandle(m)
	if err != nil || mid != id {
		return errCacheObject
	}
	var data [33]byte
	if n, err := io.ReadFull(m, data[:]); n != 32 || err != io.ErrUnexpectedEOF {
		return errCacheObject
	}
	if proof != cacheEvidence(r.id, id, [32]byte(data[:32])) {
		return errCacheObject
	}
	return nil
}

// CheckCacheFile checks identity, ownership and name binding on the held handle.
func (r *CacheRoot) CheckCacheFile(f *os.File, name string, proof [80]byte) error {
	return r.verifyCacheFile(f, name, proof)
}

// MoveCacheFile publishes by handle without replacing any existing name.
func (r *CacheRoot) MoveCacheFile(f *os.File, from, to string, proof [80]byte) error {
	if !cacheName(to) || from == to {
		return errCacheObject
	}
	if err := r.verifyCacheFile(f, from, proof); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	name := utf16.Encode([]rune(to))
	info := struct {
		Flags  uint32
		Root   windows.Handle
		Length uint32
		Name   [68]uint16
	}{Root: windows.Handle(r.file.Fd()), Length: uint32(len(name) * 2)}
	copy(info.Name[:], name)
	var status windows.IO_STATUS_BLOCK
	if err := windows.NtSetInformationFile(windows.Handle(f.Fd()), &status, (*byte)(unsafe.Pointer(&info)),
		uint32(unsafe.Offsetof(info.Name))+info.Length, windows.FileRenameInformation); err != nil {
		return err
	}
	if err := r.verifyCacheFile(f, to, proof); err != nil {
		return err
	}
	return errors.Join(f.Sync(), r.file.Sync())
}

// RemoveCacheFile consumes the handle when deletion is accepted by the OS.
func (r *CacheRoot) RemoveCacheFile(f *os.File, name string, proof [80]byte) error {
	if err := r.verifyCacheFile(f, name, proof); err != nil {
		return err
	}
	flag := byte(1)
	if err := windows.SetFileInformationByHandle(windows.Handle(f.Fd()), windows.FileDispositionInfo, &flag, 1); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	check, err := r.openRelative(name, windows.FILE_GENERIC_READ, windows.FILE_OPEN)
	if err == nil {
		check.Close()
		return errCacheObject
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return errors.Join(r.file.Sync(), r.CheckBinding())
}

// ReserveCacheFile requests explicit, cluster-rounded NTFS allocation.
func (r *CacheRoot) ReserveCacheFile(f *os.File, proof [80]byte, size int64) error {
	if r.cluster <= 0 || size <= 0 || size > 16<<20 || size%r.cluster != 0 {
		return ErrCacheUnsupported
	}
	if err := r.verifyCacheFile(f, CacheStageName, proof); err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	// FileAllocationInfo truncates the file if its EOF exceeds the new allocation.
	if size < info.Size() {
		return errCacheObject
	}
	if err := windows.SetFileInformationByHandle(windows.Handle(f.Fd()), windows.FileAllocationInfo, (*byte)(unsafe.Pointer(&size)), 8); err != nil {
		return err
	}
	got, err := r.CacheFileAllocation(f)
	if err == nil && got != size {
		err = ErrCacheUnsupported
	}
	return err
}

func (r *CacheRoot) CacheFileAllocation(f *os.File) (int64, error) {
	var info struct {
		Allocated, EOF int64
		Links          uint32
		Delete, Dir    byte
		_              [2]byte
	}
	if err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileStandardInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return 0, err
	}
	if info.Allocated < 0 || info.Links != 1 || info.Delete != 0 || info.Dir != 0 {
		return 0, errCacheObject
	}
	return info.Allocated, nil
}

func openCacheDirectory(path string) (*os.File, FileID, error) {
	h, err := openHandle(path, windows.FILE_GENERIC_READ|windows.FILE_GENERIC_WRITE|windows.READ_CONTROL,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS)
	if err != nil {
		return nil, FileID{}, err
	}
	f := os.NewFile(uintptr(h), path)
	fail := func(err error) (*os.File, FileID, error) { _ = f.Close(); return nil, FileID{}, err }
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fail(err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fail(errLink)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fail(errNotDir)
	}
	// The final-component no-follow flag does not exclude ancestor junctions.
	// Refuse alternate names rather than accepting a redirected absolute path.
	var resolved [32768]uint16
	n, err := windows.GetFinalPathNameByHandle(h, &resolved[0], uint32(len(resolved)), 0)
	if err != nil {
		return fail(err)
	}
	if n == 0 || n >= uint32(len(resolved)) ||
		!strings.EqualFold(strings.TrimPrefix(windows.UTF16ToString(resolved[:n]), `\\?\`), path) {
		return fail(errCacheObject)
	}
	if err := checkSecurity(h, path, true); err != nil {
		return fail(err)
	}
	id, err := fileID(f)
	if err != nil {
		return fail(err)
	}
	return f, id, nil
}

func openCacheRoot(path string) (*CacheRoot, error) {
	f, id, err := openCacheDirectory(path)
	if err != nil {
		return nil, err
	}
	cluster, record, err := cacheGeometry(windows.Handle(f.Fd()))
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	r := &CacheRoot{file: f, path: path, id: id, cluster: cluster, record: record}
	if err := r.CheckBinding(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return r, nil
}

func checkCacheBinding(r *CacheRoot) error {
	current, id, err := openCacheDirectory(r.path)
	if err != nil {
		return err
	}
	defer current.Close()
	if id != r.id {
		return errors.New("cache root binding changed")
	}
	// Check the pinned handle again as its ACL may have changed since admission.
	return checkSecurity(windows.Handle(r.file.Fd()), r.path, true)
}

func cacheGeometry(h windows.Handle) (int64, int64, error) {
	var name [32]uint16
	if err := windows.GetVolumeInformationByHandle(h, nil, 0, nil, nil, nil, &name[0], uint32(len(name))); err != nil {
		return 0, 0, err
	}
	if windows.UTF16ToString(name[:]) != "NTFS" {
		return 0, 0, ErrCacheUnsupported
	}
	var data struct {
		_       [5]int64
		_       uint32
		cluster uint32
		record  uint32
		_       uint32
		_       [5]int64
	}
	var got uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_GET_NTFS_VOLUME_DATA, nil, 0,
		(*byte)(unsafe.Pointer(&data)), uint32(unsafe.Sizeof(data)), &got, nil); err != nil {
		return 0, 0, fmt.Errorf("cache geometry: %w", err)
	}
	if got < uint32(unsafe.Sizeof(data)) || data.cluster == 0 || data.record == 0 {
		return 0, 0, ErrCacheUnsupported
	}
	return int64(data.cluster), int64(data.record), nil
}
