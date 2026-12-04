//go:build linux || darwin

package cache

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

const allocationMarker = "user.whatsapp-mcp-probe"

const allocationChunk = 32 << 10

var allocationExcess = errors.New("native allocation exceeds reservation")

func allocationSample(fd int, block, limit int64, links uint64) (unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return st, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&077 != 0 || st.Uid != uint32(os.Geteuid()) || uint64(st.Nlink) != links || st.Blocks < 0 || st.Blocks > (1<<63-1)/512 {
		return st, fmt.Errorf("ambiguous allocation object: mode=%#o uid=%d links=%d blocks=%d", st.Mode, st.Uid, st.Nlink, st.Blocks)
	}
	if err := checkAllocationFlags(fd, st); err != nil {
		return st, err
	}
	got := st.Blocks * 512
	if got > limit {
		return st, fmt.Errorf("%w: allocated=%d reservation=%d excess=%d", allocationExcess, got, limit, got-limit)
	}
	if st.Size < 0 || got < ((st.Size+block-1)/block)*block {
		return st, fmt.Errorf("allocation underreports logical coverage: allocated=%d logical=%d block=%d", got, st.Size, block)
	}
	return st, nil
}

func allocationRoot(t *testing.T) (string, int, int64) {
	t.Helper()
	dir := fixtureRoot(t)
	fd, err := unix.Open(dir, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	name, block, err := allocationBlockSize(fd)
	if err != nil || block < 512 || block > allocationChunk || block&(block-1) != 0 {
		if err := unix.Faccessat(fd, "stage", unix.F_OK, 0); !errors.Is(err, unix.ENOENT) {
			t.Fatalf("geometry refusal left a stage: %v", err)
		}
		t.Fatalf("no native allocation bound: %s block=%d error=%v; refused before reservation and stage creation", name, block, err)
	}
	t.Logf("filesystem=%s block=%d", name, block)
	return dir, fd, block
}

func createReserved(t *testing.T, root int, name string, block, limit int64) *os.File {
	t.Helper()
	// Only newborn, exclusive inodes are eligible. Never import or clone an
	// existing inode: st_blocks alone cannot distinguish shared APFS extents.
	fd, err := unix.Openat(root, name, unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), name)
	t.Cleanup(func() { _ = f.Close() })
	if st, err := allocationSample(fd, block, 0, 1); err != nil || st.Size != 0 {
		t.Fatalf("not a fresh empty inode: size=%d: %v", st.Size, err)
	}
	if err := preallocate(fd, limit); err != nil {
		t.Fatalf("preallocate %s (%d bytes): %v", name, limit, err)
	}
	if st, err := allocationSample(fd, block, limit, 1); err != nil || st.Blocks*512 != limit || st.Size != limit {
		t.Fatalf("reservation not in effect: %s allocation=%d size=%d want=%d: %v", name, st.Blocks*512, st.Size, limit, err)
	}
	return f
}

func TestUnixEnforcedAllocation(t *testing.T) {
	dir, root, block := allocationRoot(t)
	db := open(t, filepath.Join(dir, "quota.db"))
	defer db.Close()
	const plainMax = 15 << 20
	// Provisional charge for marker/inode and namespace metadata. The file
	// samples cannot verify metadata not included in st_blocks.
	charge := func(n int64) int64 { return n + block + 64<<10 }
	total := charge(maxFile) + charge(plainMax)
	for name, limit := range map[string]int64{"old": plainMax, "stage": maxFile} {
		if err := reserve(db, name, plainMax, charge(limit), true); err != nil {
			t.Fatal(err)
		}
	}
	if n, l, a := totals(t, db); n != 2 || l != 2*plainMax || a != total || a > allocCap {
		t.Fatalf("wrong reservation accounting: %d/%d/%d", n, l, a)
	}
	if err := reserve(db, "over", 1, allocCap-total+1, true); !errors.Is(err, denied) {
		t.Fatalf("over-cap reservation not denied: %v", err)
	}
	if err := unix.Faccessat(root, "stage", unix.F_OK, 0); !errors.Is(err, unix.ENOENT) {
		t.Fatalf("over-cap attempt created stage: %v", err)
	}
	stage := createReserved(t, root, "stage", block, maxFile)
	old := createReserved(t, root, "final", block, plainMax)
	defer func() {
		_ = stage.Close()
		_ = old.Close()
		for _, name := range []string{"stage", "final", "rollback"} {
			if err := unix.Unlinkat(root, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
				t.Errorf("cannot release charge: removing %s: %v", name, err)
				return
			}
		}
		exec(t, db, `DELETE FROM objects`)
		if n, l, a := totals(t, db); n != 0 || l != 0 || a != 0 {
			t.Errorf("cleanup left charges: %d/%d/%d", n, l, a)
		}
	}()
	var samples, stagePeak, oldPeak int64
	sample := func(label string, oldLinks uint64) {
		t.Helper()
		samples++
		for _, item := range []struct {
			f     *os.File
			limit int64
			links uint64
			peak  *int64
		}{{stage, maxFile, 1, &stagePeak}, {old, plainMax, oldLinks, &oldPeak}} {
			st, err := allocationSample(int(item.f.Fd()), block, item.limit, item.links)
			if err != nil {
				t.Fatalf("aborted at %s sample %d (%s): %v", label, samples, item.f.Name(), err)
			}
			*item.peak = max(*item.peak, st.Blocks*512)
		}
	}
	marker := make([]byte, 32)
	if _, err := rand.Read(marker); err != nil {
		t.Fatal(err)
	}
	for _, f := range []*os.File{stage, old} {
		if err := unix.Fsetxattr(int(f.Fd()), allocationMarker, marker, 0); err != nil {
			t.Fatal(err)
		}
		sample("marker", 1)
	}
	chunk := make([]byte, allocationChunk)
	write := func(f *os.File, size int64, label string) {
		t.Helper()
		for off := int64(0); off < size; off += int64(len(chunk)) {
			if _, err := rand.Read(chunk); err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteAt(chunk, off); err != nil {
				t.Fatal(err)
			}
			sample(label, 1)
		}
		if err := f.Sync(); err != nil {
			t.Fatal(err)
		}
		sample("sync "+label, 1)
	}
	write(old, plainMax, "old write")
	write(stage, maxFile, "stage write")
	requireDense(t, stage, maxFile)
	write(stage, plainMax, "stage overwrite")
	if err := stage.Truncate(plainMax); err != nil {
		t.Fatal(err)
	}
	sample("truncate", 1)
	for _, move := range [][2]string{{"final", "rollback"}, {"stage", "final"}} {
		if err := noReplace(root, move[0], move[1]); err != nil {
			t.Fatal(err)
		}
		sample("rename to "+move[1], 1)
	}
	for name, f := range map[string]*os.File{"rollback": old, "final": stage} {
		requireDense(t, f, plainMax)
		var bound, pinned unix.Stat_t
		if err := unix.Fstatat(root, name, &bound, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			t.Fatal(err)
		}
		if err := unix.Fstat(int(f.Fd()), &pinned); err != nil || bound.Dev != pinned.Dev || bound.Ino != pinned.Ino {
			t.Fatalf("%s no longer identifies measured object: %v", name, err)
		}
		got := make([]byte, len(marker))
		if n, err := unix.Fgetxattr(int(f.Fd()), allocationMarker, got); err != nil || n != len(marker) || !bytes.Equal(got, marker) {
			t.Fatalf("%s no longer has its marker: %v", name, err)
		}
	}
	if err := unix.Unlinkat(root, "rollback", 0); err != nil {
		t.Fatal(err)
	}
	sample("unlink rollback (descriptor still open)", 0)
	if err := unix.Faccessat(root, "rollback", unix.F_OK, 0); !errors.Is(err, unix.ENOENT) {
		t.Fatalf("rollback still resolves: %v", err)
	}
	t.Logf("samples=%d stage-peak=%d rollback-peak=%d total-charge=%d; over-cap refused before creation", samples, stagePeak, oldPeak, total)
}

func requireDense(t *testing.T, f *os.File, size int64) {
	t.Helper()
	if hole, err := unix.Seek(int(f.Fd()), 0, unix.SEEK_HOLE); err != nil || hole != size {
		t.Fatalf("%s: cannot prove dense data through %d: first hole=%d: %v", f.Name(), size, hole, err)
	}
}

func TestUnixAllocationOverrunAborts(t *testing.T) {
	dir, root, block := allocationRoot(t)
	db := open(t, filepath.Join(dir, "quota.db"))
	defer db.Close()
	const limit = 1 << 20
	if err := reserve(db, "overrun", limit, limit+block+64<<10, true); err != nil {
		t.Fatal(err)
	}
	f := createReserved(t, root, "stage", block, limit)
	chunk := make([]byte, allocationChunk)
	for off := int64(0); off < 2*limit; off += int64(len(chunk)) {
		if _, err := rand.Read(chunk); err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt(chunk, off); err != nil {
			t.Fatal(err)
		}
		_, err := allocationSample(int(f.Fd()), block, limit, 1)
		if err == nil {
			continue
		}
		if end := off + int64(len(chunk)); !errors.Is(err, allocationExcess) || end != limit+allocationChunk {
			t.Fatalf("unexpected result after %d bytes: %v", end, err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if err := unix.Unlinkat(root, "stage", 0); err != nil {
			t.Fatal(err)
		}
		exec(t, db, `DELETE FROM objects WHERE id='overrun'`)
		if err := unix.Faccessat(root, "stage", unix.F_OK, 0); !errors.Is(err, unix.ENOENT) {
			t.Fatalf("aborted fill left its stage: %v", err)
		}
		if n, l, a := totals(t, db); n != 0 || l != 0 || a != 0 {
			t.Fatalf("aborted fill left charges: %d/%d/%d", n, l, a)
		}
		t.Logf("aborted after %d bytes with no stage or charge: %v", off+int64(len(chunk)), err)
		return
	}
	t.Fatal("allocation overrun went undetected")
}
