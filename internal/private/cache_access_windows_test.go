package private

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestCacheWindowsDeniesUnrelatedIdentity(t *testing.T) {
	user, password := os.Getenv("WA_CACHE_TEST_USER"), os.Getenv("WA_CACHE_TEST_PASSWORD")
	if user == "" && password == "" {
		t.Skip("requires an unrelated standard account on a disposable runner")
	}
	if user == "" || password == "" {
		t.Fatal("incomplete standard account fixture")
	}
	parent := t.TempDir()
	grantUsers(t, parent, "RX")
	control := filepath.Join(parent, "control")
	if err := os.WriteFile(control, []byte("control"), 0600); err != nil {
		t.Fatal(err)
	}
	grantUsers(t, control, "M")
	path := filepath.Join(parent, "downloads")
	if err := MkdirAll(path); err != nil {
		t.Fatal(err)
	}
	root, err := OpenCacheRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	stage, _, err := root.CreateCacheStage()
	if err != nil {
		t.Fatal(err)
	}
	const payload = "synthetic attachment"
	_, writeErr := stage.WriteString(payload)
	if closeErr := stage.Close(); writeErr != nil || closeErr != nil {
		t.Fatalf("write fixture: %v, %v", writeErr, closeErr)
	}

	advapi := windows.NewLazySystemDLL("advapi32.dll")
	name := windows.StringToUTF16Ptr(user)
	domain := windows.StringToUTF16Ptr(".")
	secret := windows.StringToUTF16Ptr(password)
	var token windows.Token
	const interactiveLogon, defaultProvider = 2, 0
	ok, _, err := advapi.NewProc("LogonUserW").Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(domain)), uintptr(unsafe.Pointer(secret)), interactiveLogon, defaultProvider, uintptr(unsafe.Pointer(&token)))
	if ok == 0 {
		t.Fatalf("fixture logon: %v", err)
	}
	defer token.Close()
	fixtureUser, err := token.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	owner, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if fixtureUser.User.Sid.Equals(owner.User.Sid) {
		t.Fatal("fixture account is the cache owner")
	}

	stagePath := filepath.Join(path, CacheStageName)
	newPath := filepath.Join(path, "unexpected")
	open := func(path string, access, disposition uint32) error {
		h, err := windows.CreateFile(windows.StringToUTF16Ptr(path), access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, disposition, 0, 0)
		if err == nil {
			return windows.CloseHandle(h)
		}
		return err
	}
	var controlErr, readErr, appendErr, createErr error
	func() {
		runtime.LockOSThread()
		ok, _, err := advapi.NewProc("ImpersonateLoggedOnUser").Call(uintptr(token))
		if ok == 0 {
			runtime.UnlockOSThread()
			t.Fatalf("fixture impersonation: %v", err)
		}
		defer func() {
			if err := windows.RevertToSelf(); err != nil {
				// Go retires the still-locked thread when this goroutine exits.
				t.Fatalf("restore owner identity: %v", err)
			}
			runtime.UnlockOSThread()
		}()
		controlErr = open(control, windows.GENERIC_READ|windows.FILE_APPEND_DATA, windows.OPEN_EXISTING)
		readErr = open(stagePath, windows.GENERIC_READ, windows.OPEN_EXISTING)
		appendErr = open(stagePath, windows.FILE_APPEND_DATA, windows.OPEN_EXISTING)
		createErr = open(newPath, windows.GENERIC_WRITE, windows.CREATE_NEW)
	}()
	if controlErr != nil {
		t.Fatalf("public control inaccessible to fixture account: %v", controlErr)
	}
	if !errors.Is(readErr, windows.ERROR_ACCESS_DENIED) || !errors.Is(appendErr, windows.ERROR_ACCESS_DENIED) || !errors.Is(createErr, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("want access denied: read=%v append=%v create=%v", readErr, appendErr, createErr)
	}
	if data, err := os.ReadFile(stagePath); err != nil || string(data) != payload {
		t.Fatalf("owned stage changed: %q, %v", data, err)
	}
	if _, err := os.Lstat(newPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unrelated account changed the cache namespace: %v", err)
	}
}
