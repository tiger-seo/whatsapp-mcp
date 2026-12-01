package privateprobe

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"golang.org/x/sys/windows"
)

func makeJunction(path, target string) error {
	if err := os.Mkdir(path, 0700); err != nil {
		return err
	}
	path16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	target16, err := windows.UTF16FromString(`\??\` + target)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(path16, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	buf := make([]byte, 16, 16+2*len(target16)+2)
	binary.LittleEndian.PutUint32(buf, windows.IO_REPARSE_TAG_MOUNT_POINT)
	binary.LittleEndian.PutUint16(buf[4:], uint16(10+2*len(target16)))
	binary.LittleEndian.PutUint16(buf[10:], uint16(2*(len(target16)-1)))
	binary.LittleEndian.PutUint16(buf[12:], uint16(2*len(target16)))
	for _, ch := range target16 {
		buf = binary.LittleEndian.AppendUint16(buf, ch)
	}
	buf = append(buf, 0, 0)
	var returned uint32
	return windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &buf[0], uint32(len(buf)), nil, 0, &returned, nil)
}

func TestWindowsPrivateAliasRefusal(t *testing.T) {
	dir := privateProbeRoot(t)
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		make func(string) error
		want string
	}{
		{"hardlink", func(p string) error { return os.Link(target, p) }, "more than one hard link"},
		{"symlink", func(p string) error { return os.Symlink(target, p) }, "reparse point"},
		{"junction", func(p string) error { return makeJunction(p, dir) }, "reparse point"},
		{"directory", func(p string) error { return os.Mkdir(p, 0700) }, "not a regular file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alias := filepath.Join(dir, tc.name)
			if err := tc.make(alias); errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) && tc.name == "symlink" {
				t.Skipf("cannot create synthetic symbolic link: %v", err)
			} else if err != nil {
				t.Fatal(err)
			}
			defer os.Remove(alias)
			if _, err := private.CheckFile(alias); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wrong alias refusal: %v", err)
			}
			if tc.name == "junction" {
				if err := private.CheckDir(alias); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("wrong root reparse refusal: %v", err)
				}
			}
			if got, err := os.ReadFile(target); err != nil || string(got) != "unchanged" {
				t.Fatalf("refusal touched target: %q %v", got, err)
			}
		})
	}
}

func TestWindowsUnsafeACLRefusal(t *testing.T) {
	path := filepath.Join(privateProbeRoot(t), "space in name")
	if err := os.WriteFile(path, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, err := private.CheckFile(path)
		var refusal *private.Error
		if !errors.As(err, &refusal) || !strings.Contains(refusal.Fix, `icacls "`+path+`" /inheritance:r`) || !strings.Contains(refusal.Fix, `/remove:g *S-1-1-0`) {
			t.Fatalf("missing actionable ACL refusal: %v", err)
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "unchanged" {
		t.Fatalf("ACL refusal touched target: %q %v", got, err)
	}
}

func TestWindowsOwnershipRefusal(t *testing.T) {
	parent := privateProbeRoot(t)
	dir := filepath.Join(parent, "root")
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	rootID, err := private.FileIDOf(root)
	root.Close()
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "entry")
	if err := os.WriteFile(name, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	id, err := private.CheckFile(name)
	if err != nil {
		t.Fatal(err)
	}
	const marker = ":synthetic-owner"
	remove := func() error {
		if err := private.CheckDir(dir); err != nil {
			return err
		}
		current, err := os.Open(dir)
		if err != nil {
			return err
		}
		defer current.Close()
		if have, err := private.FileIDOf(current); err != nil || have != rootID {
			return errors.New("root binding changed")
		}
		if have, err := private.CheckFile(name); err != nil || have != id {
			return errors.New("object binding changed")
		}
		if have, err := os.ReadFile(name + marker); err != nil || string(have) != "expected" {
			return errors.New("ownership proof missing or mismatched")
		}
		return os.Remove(name)
	}
	for _, value := range []string{"", "other"} {
		if value != "" {
			if err := os.WriteFile(name+marker, []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := remove(); err == nil || err.Error() != "ownership proof missing or mismatched" {
			t.Fatalf("expected marker refusal: %v", err)
		}
		if got, err := os.ReadFile(name); err != nil || string(got) != "unchanged" {
			t.Fatalf("marker refusal touched target: %q %v", got, err)
		}
	}
	oldRoot := filepath.Join(parent, "old-root")
	if err := os.Rename(dir, oldRoot); err != nil {
		t.Fatal(err)
	}
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := remove(); err == nil || err.Error() != "root binding changed" {
		t.Fatalf("expected root substitution refusal: %v", err)
	}
	for path, want := range map[string]string{name: "replacement", filepath.Join(oldRoot, "entry"): "unchanged"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("root refusal touched a target: %q %v", got, err)
		}
	}
}
