package cache

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"golang.org/x/sys/windows"
)

type streamAllocation struct {
	Allocated   int64
	EndOfFile   int64
	NumberLinks uint32
	Delete      byte
	Directory   byte
	_           [2]byte
}

func measureStream(t *testing.T, f *os.File) streamAllocation {
	t.Helper()
	var info streamAllocation
	if err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileStandardInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		t.Fatal(err)
	}
	if info.Directory != 0 || info.NumberLinks != 1 || info.Delete != 0 || info.Allocated < 0 {
		t.Fatalf("not a live, single-link stream: %+v", info)
	}
	return info
}

func createAllocationFixture(t *testing.T, path string) *os.File {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, share, nil, windows.CREATE_NEW,
		windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), filepath.Base(path))
	t.Cleanup(func() { _ = f.Close() })
	var attrs windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &attrs); err != nil {
		t.Fatal(err)
	}
	const unsupported = windows.FILE_ATTRIBUTE_SPARSE_FILE | windows.FILE_ATTRIBUTE_COMPRESSED | windows.FILE_ATTRIBUTE_ENCRYPTED | windows.FILE_ATTRIBUTE_REPARSE_POINT
	if attrs.FileAttributes&unsupported != 0 {
		t.Fatalf("unsupported fixture attributes: %#x", attrs.FileAttributes)
	}
	return f
}

// ntfsAllocationGeometry reads the cluster and file-record sizes through a handle to the cache directory.
// NTFS answers FSCTL_GET_NTFS_VOLUME_DATA on any open handle on the volume, so no volume device handle
// (which needs administrator rights) is opened.
func ntfsAllocationGeometry(h windows.Handle) (int64, int64, error) {
	var fsName [32]uint16
	if err := windows.GetVolumeInformationByHandle(h, nil, 0, nil, nil, nil, &fsName[0], uint32(len(fsName))); err != nil {
		return 0, 0, err
	}
	if name := windows.UTF16ToString(fsName[:]); name != "NTFS" {
		return 0, 0, fmt.Errorf("unsupported filesystem %q", name)
	}
	var data struct {
		_          [5]int64
		_          uint32
		Cluster    uint32
		FileRecord uint32
		_          uint32
		_          [5]int64
	}
	var got uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_GET_NTFS_VOLUME_DATA, nil, 0, (*byte)(unsafe.Pointer(&data)), uint32(unsafe.Sizeof(data)), &got, nil); err != nil {
		return 0, 0, fmt.Errorf("FSCTL_GET_NTFS_VOLUME_DATA: %w", err)
	}
	if got < uint32(unsafe.Sizeof(data)) || data.Cluster == 0 || data.FileRecord == 0 {
		return 0, 0, fmt.Errorf("invalid NTFS geometry: bytes=%d cluster=%d record=%d", got, data.Cluster, data.FileRecord)
	}
	return int64(data.Cluster), int64(data.FileRecord), nil
}

func TestWindowsEnforcedAllocation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := private.CheckDir(dir); err != nil {
		t.Fatal(err)
	}
	stageName := filepath.Join(dir, "stage")
	oldName := filepath.Join(dir, "final")
	rollbackName := filepath.Join(dir, "rollback")
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	db := open(t, filepath.Join(dir, "quota.db"))
	defer db.Close()
	cluster, record, err := ntfsAllocationGeometry(windows.Handle(root.Fd()))
	if err != nil {
		if _, err := os.Stat(stageName); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("geometry refusal left a stage: %v", err)
		}
		if n, l, a := totals(t, db); n != 0 || l != 0 || a != 0 {
			t.Fatalf("geometry refusal left charges: %d/%d/%d", n, l, a)
		}
		t.Fatalf("no native allocation bound: %v; refused before reservation and stage creation", err)
	}
	const plainMax = 15 << 20
	const suffix = ":whatsapp-mcp-probe"
	round := func(n int64) int64 { return ((n + cluster - 1) / cluster) * cluster }
	stageLimit, oldLimit := round(maxFile), round(plainMax)
	// Charge 64 KiB per object for short directory index entries and index growth during the two moves.
	// This is a reservation margin, not a measurement of volume-wide NTFS bookkeeping.
	const directoryMargin = 64 << 10
	charge := func(n int64) int64 { return n + record + directoryMargin }
	t.Logf("fs=NTFS cluster=%d record=%d directory-margin=%d stage-reservation=%d rollback-reservation=%d total-charge=%d",
		cluster, record, directoryMargin, stageLimit, oldLimit, charge(stageLimit)+charge(oldLimit))
	if err := reserve(db, "old", plainMax, charge(oldLimit), true); err != nil {
		t.Fatal(err)
	}
	if err := reserve(db, "stage", plainMax, charge(stageLimit), true); err != nil {
		t.Fatal(err)
	}
	defer func() {
		exec(t, db, `DELETE FROM objects`)
		if n, l, a := totals(t, db); n != 0 || l != 0 || a != 0 {
			t.Errorf("reservation cleanup: %d/%d/%d", n, l, a)
		}
	}()
	if n, l, a := totals(t, db); n != 2 || l != 2*plainMax || a != charge(stageLimit)+charge(oldLimit) || a > allocCap {
		t.Fatalf("wrong reservation accounting: %d/%d/%d", n, l, a)
	}
	if err := reserve(db, "over", 1, allocCap-charge(stageLimit)-charge(oldLimit)+1, true); !errors.Is(err, denied) {
		t.Fatalf("over-cap reservation was not denied: %v", err)
	}
	if _, err := os.Stat(stageName); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("over-cap attempt created stage: %v", err)
	}
	stage := createAllocationFixture(t, stageName)
	old := createAllocationFixture(t, oldName)
	defer func() {
		_ = stage.Close()
		_ = old.Close()
		for _, p := range []string{stageName, oldName, rollbackName} {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("failed to remove %s while cleaning prior to charge release: %v", filepath.Base(p), err)
			}
		}
	}()
	for _, item := range []struct {
		file *os.File
		size int64
	}{{stage, stageLimit}, {old, oldLimit}} {
		if err := windows.SetFileInformationByHandle(windows.Handle(item.file.Fd()), windows.FileAllocationInfo,
			(*byte)(unsafe.Pointer(&item.size)), 8); err != nil {
			t.Fatalf("setting %d-byte reservation for %s: %v", item.size, item.file.Name(), err)
		}
		if got := measureStream(t, item.file); got.Allocated != item.size || got.EndOfFile != 0 {
			t.Fatalf("reservation did not take effect: want allocation=%d EOF=0, got allocation=%d EOF=%d", item.size, got.Allocated, got.EndOfFile)
		}
	}
	var marker [32]byte
	if _, err := rand.Read(marker[:]); err != nil {
		t.Fatal(err)
	}
	stageMarker := createAllocationFixture(t, stageName+suffix)
	oldMarker := createAllocationFixture(t, oldName+suffix)
	for _, f := range []*os.File{stageMarker, oldMarker} {
		if _, err := f.Write(marker[:]); err != nil {
			t.Fatal(err)
		}
		if err := f.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	var stagePeak, oldPeak, samples int64
	check := func(f *os.File, limit int64) int64 {
		got := measureStream(t, f).Allocated
		if got > limit {
			t.Fatalf("aborted fill at sample %d: %s allocation=%d exceeds reservation=%d by %d bytes", samples, f.Name(), got, limit, got-limit)
		}
		return got
	}
	sample := func() {
		samples++
		stagePeak = max(stagePeak, check(stage, stageLimit))
		oldPeak = max(oldPeak, check(old, oldLimit))
	}
	sample()
	var chunk [32 << 10]byte
	if _, err := rand.Read(chunk[:]); err != nil {
		t.Fatal(err)
	}
	write := func(f *os.File, size int64) {
		for range size / int64(len(chunk)) {
			if _, err := f.Write(chunk[:]); err != nil {
				t.Fatal(err)
			}
			sample()
		}
		if err := f.Sync(); err != nil {
			t.Fatal(err)
		}
		sample()
	}
	move := func(from, to string) {
		t.Helper()
		src, err := windows.UTF16PtrFromString(from)
		if err != nil {
			t.Fatal(err)
		}
		dst, err := windows.UTF16PtrFromString(to)
		if err != nil {
			t.Fatal(err)
		}
		if err := windows.MoveFile(src, dst); err != nil {
			t.Fatal(err)
		}
		sample()
	}
	write(old, plainMax)
	write(stage, maxFile)
	if _, err := stage.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	write(stage, plainMax)
	if err := stage.Truncate(plainMax); err != nil {
		t.Fatal(err)
	}
	sample()
	move(oldName, rollbackName)
	move(stageName, oldName)
	for _, item := range []struct {
		name string
		file *os.File
	}{{rollbackName, old}, {oldName, stage}} {
		id, err := private.FileIDOf(item.file)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := private.CheckFile(item.name); err != nil || got != id {
			t.Fatalf("renamed fixture no longer binds to measured handle: %v, %v", got, err)
		}
		got, err := os.ReadFile(item.name + suffix)
		if err != nil || string(got) != string(marker[:]) {
			t.Fatalf("ownership stream did not follow measured object: %v", err)
		}
	}
	sample()
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(rollbackName); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(rollbackName); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("removed rollback still resolves: %v", err)
	}
	check(stage, stageLimit)
	t.Logf("samples=%d stage-peak=%d rollback-peak=%d; over-cap denied before stage creation", samples, stagePeak, oldPeak)
}

// TestWindowsAllocationOverrunAborts gives a stage a smaller reservation than the bytes written to it. The
// per-write allocation check must see the excess, and aborting the fill must leave no stage and no charge.
func TestWindowsAllocationOverrunAborts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	cluster, record, err := ntfsAllocationGeometry(windows.Handle(root.Fd()))
	if err != nil {
		t.Fatalf("no native allocation bound: %v", err)
	}
	db := open(t, filepath.Join(dir, "quota.db"))
	defer db.Close()

	const reserved = 1 << 20
	if reserved%cluster != 0 {
		t.Fatalf("fixture needs a cluster-aligned reservation: cluster=%d", cluster)
	}
	if err := reserve(db, "overrun", reserved, reserved+record+64<<10, true); err != nil {
		t.Fatal(err)
	}
	stageName := filepath.Join(dir, "stage")
	stage := createAllocationFixture(t, stageName)
	size := int64(reserved)
	if err := windows.SetFileInformationByHandle(windows.Handle(stage.Fd()), windows.FileAllocationInfo,
		(*byte)(unsafe.Pointer(&size)), 8); err != nil {
		t.Fatal(err)
	}

	var chunk [32 << 10]byte
	if _, err := rand.Read(chunk[:]); err != nil {
		t.Fatal(err)
	}
	var written, detectedAt, excess int64
	for written < 2*reserved {
		if _, err := stage.Write(chunk[:]); err != nil {
			t.Fatal(err)
		}
		written += int64(len(chunk))
		if got := measureStream(t, stage).Allocated; got > reserved {
			detectedAt, excess = written, got-reserved
			break
		}
	}
	if detectedAt == 0 {
		t.Fatalf("wrote %d bytes into a %d-byte reservation without the allocation check seeing an excess", written, reserved)
	}
	if detectedAt > reserved+int64(len(chunk)) {
		t.Fatalf("excess detected only after %d bytes, more than one chunk past the %d-byte reservation", detectedAt, reserved)
	}

	// Abort: close and remove the stage, then release its charge.
	if err := stage.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(stageName); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `DELETE FROM objects WHERE id = ?`, "overrun")
	if _, err := os.Stat(stageName); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("aborted fill left its stage: %v", err)
	}
	if n, l, a := totals(t, db); n != 0 || l != 0 || a != 0 {
		t.Fatalf("aborted fill left charges: %d/%d/%d", n, l, a)
	}
	t.Logf("cluster=%d record=%d reservation=%d: excess of %d bytes seen after %d bytes written; fill aborted with no stage and no charge",
		cluster, record, reserved, excess, detectedAt)
}
