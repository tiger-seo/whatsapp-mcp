package private

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestCacheWindowsCreatedACL(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	grantUsers(t, parent, "(OI)(CI)R")
	path := filepath.Join(parent, "cache")
	if err := MkdirAll(path); err != nil {
		t.Fatal(err)
	}
	r, err := OpenCacheRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	f, _, err := r.CreateCacheStage()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	trusted, err := trustedOnce()
	if err != nil {
		t.Fatal(err)
	}
	for _, object := range []struct {
		name      string
		handle    windows.Handle
		directory bool
	}{
		{"root", windows.Handle(r.file.Fd()), true},
		{"stage", windows.Handle(f.Fd()), false},
	} {
		t.Run(object.name, func(t *testing.T) {
			sd, err := windows.GetSecurityInfo(object.handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
			if err != nil {
				t.Fatal(err)
			}
			owner, _, err := sd.Owner()
			// Elevated tokens can default to the built-in Administrators group.
			if err != nil || owner == nil || (!owner.Equals(trusted.user) && !owner.Equals(trusted.admins)) {
				t.Fatalf("unexpected owner: %v, %v", owner, err)
			}
			control, _, err := sd.Control()
			if err != nil || object.directory && control&windows.SE_DACL_PROTECTED == 0 {
				t.Fatalf("unprotected root ACL: %v", err)
			}
			acl, _, err := sd.DACL()
			if err != nil || acl == nil {
				t.Fatalf("missing DACL: %v", err)
			}
			seen := [3]bool{}
			for i := uint32(0); i < uint32(acl.AceCount); i++ {
				var ace *windows.ACCESS_ALLOWED_ACE
				if err := windows.GetAce(acl, i, &ace); err != nil {
					t.Fatal(err)
				}
				if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
					t.Fatalf("unexpected ACE type %d", ace.Header.AceType)
				}
				sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
				matched := false
				for j, expected := range []*windows.SID{trusted.user, trusted.system, trusted.admins} {
					if sid.Equals(expected) {
						seen[j], matched = true, true
					}
				}
				if !matched {
					t.Fatalf("unexpected allowed SID %s", sid)
				}
				if !object.directory && ace.Header.AceFlags&windows.INHERITED_ACE == 0 {
					t.Fatal("stage ACE did not inherit from the private root")
				}
			}
			if seen != [3]bool{true, true, true} {
				t.Fatalf("missing trusted ACEs: %v", seen)
			}
		})
	}
}
