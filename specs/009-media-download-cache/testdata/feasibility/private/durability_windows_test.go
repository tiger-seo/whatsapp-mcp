package privateprobe

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"golang.org/x/sys/windows"
)

const (
	durabilityChildEnv = "WA_CACHE_DURABILITY_CHILD"
	durabilityMarker   = ":whatsapp-mcp-probe"
)

type durabilityCheckpoint struct {
	Filesystem string
	ID         private.FileID
	Marker     [32]byte
	FlushError string
}

func TestWindowsNamespaceProcessCrash(t *testing.T) {
	for _, step := range []string{"create", "marker", "rename", "remove"} {
		t.Run(step, func(t *testing.T) {
			dir := privateProbeRoot(t)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, exe, "-test.run=^TestWindowsNamespaceProcessCrashChild$")
			child.Env = append(os.Environ(), durabilityChildEnv+"="+step)
			child.Dir = dir
			child.Stderr = os.Stderr
			pipe, err := child.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer pipe.Close()
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			var cp durabilityCheckpoint
			var output bytes.Buffer
			decodeErr := json.NewDecoder(io.TeeReader(io.LimitReader(pipe, 4096), &output)).Decode(&cp)
			killErr := child.Process.Kill()
			waitErr := child.Wait()
			if decodeErr != nil || killErr != nil || waitErr == nil || ctx.Err() != nil {
				t.Fatalf("checkpoint/kill/wait: %v / %v / %v (context: %v); child output: %s", decodeErr, killErr, waitErr, ctx.Err(), output.Bytes())
			}
			name := "stage"
			if step == "rename" || step == "remove" {
				name = "final"
				assertAbsentAfterCrash(t, filepath.Join(dir, "stage"))
			}
			path := filepath.Join(dir, name)
			if step == "remove" {
				assertAbsentAfterCrash(t, path)
				assertAbsentAfterCrash(t, path+durabilityMarker)
			} else {
				if got, err := private.CheckFile(path); err != nil || got != cp.ID {
					t.Fatalf("object identity after child kill: %v, %v; want %v", got, err, cp.ID)
				}
				if got, err := os.ReadFile(path); err != nil || string(got) != "owned" {
					t.Fatalf("object contents after child kill: %q, %v", got, err)
				}
				if step == "create" {
					assertAbsentAfterCrash(t, path+durabilityMarker)
				} else if got, err := os.ReadFile(path + durabilityMarker); err != nil || string(got) != string(cp.Marker[:]) {
					t.Fatalf("marker did not survive on the same object: %v", err)
				}
			}
			t.Logf("filesystem=%s: %s persisted after forced child termination (exit %d)", cp.Filesystem, step, child.ProcessState.ExitCode())
			if cp.FlushError != "" {
				t.Fatalf("cannot certify namespace durability: FlushFileBuffers on the pinned writable directory handle: %s", cp.FlushError)
			}
		})
	}
}

func assertAbsentAfterCrash(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Stat(name); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected %q to be absent after child kill: %v", filepath.Base(name), err)
	}
}

func TestWindowsNamespaceProcessCrashChild(t *testing.T) {
	step := os.Getenv(durabilityChildEnv)
	if step == "" {
		return
	}
	if step != "create" && step != "marker" && step != "rename" && step != "remove" {
		t.Fatal("invalid checkpoint")
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := private.CheckDir(dir); err != nil {
		t.Fatal(err)
	}
	rootName, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	root, err := windows.CreateFile(rootName, windows.FILE_GENERIC_READ|windows.FILE_GENERIC_WRITE, share, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(root)
	var cp durabilityCheckpoint
	var filesystem [32]uint16
	if err := windows.GetVolumeInformationByHandle(root, nil, 0, nil, nil, nil, &filesystem[0], uint32(len(filesystem))); err != nil {
		t.Fatal(err)
	}
	cp.Filesystem = windows.UTF16ToString(filesystem[:])
	name, err := windows.NewNTUnicodeString("stage")
	if err != nil {
		t.Fatal(err)
	}
	attrs := windows.OBJECT_ATTRIBUTES{RootDirectory: root, ObjectName: name}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var status windows.IO_STATUS_BLOCK
	var handle windows.Handle
	if err := windows.NtCreateFile(&handle, windows.FILE_GENERIC_READ|windows.FILE_GENERIC_WRITE|windows.DELETE, &attrs, &status,
		nil, windows.FILE_ATTRIBUTE_NORMAL, share, windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0); err != nil {
		t.Fatal(err)
	}
	stage := os.NewFile(uintptr(handle), "stage")
	defer stage.Close()
	if _, err := stage.WriteString("owned"); err != nil {
		t.Fatal(err)
	}
	if err := stage.Sync(); err != nil {
		t.Fatal(err)
	}
	cp.ID, err = private.FileIDOf(stage)
	if err != nil {
		t.Fatal(err)
	}
	if step != "create" {
		if _, err := rand.Read(cp.Marker[:]); err != nil {
			t.Fatal(err)
		}
		markerName, err := windows.UTF16PtrFromString(filepath.Join(dir, "stage") + durabilityMarker)
		if err != nil {
			t.Fatal(err)
		}
		markerHandle, err := windows.CreateFile(markerName, windows.GENERIC_WRITE, share, nil, windows.CREATE_NEW, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			t.Fatal(err)
		}
		mark := os.NewFile(uintptr(markerHandle), "marker")
		defer mark.Close()
		if _, err := mark.Write(cp.Marker[:]); err != nil {
			t.Fatal(err)
		}
		if err := mark.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := mark.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if step == "rename" || step == "remove" {
		info := struct {
			Flags      uint32
			Root       windows.Handle
			NameLength uint32
			Name       [5]uint16
		}{Root: root, NameLength: 10, Name: [5]uint16{'f', 'i', 'n', 'a', 'l'}}
		length := uint32(unsafe.Offsetof(info.Name) + unsafe.Sizeof(info.Name))
		if err := windows.NtSetInformationFile(handle, &status, (*byte)(unsafe.Pointer(&info)), length, windows.FileRenameInformation); err != nil {
			t.Fatal(err)
		}
	}
	if step == "remove" {
		deleteFile := byte(1)
		if err := windows.SetFileInformationByHandle(handle, windows.FileDispositionInfo, &deleteFile, 1); err != nil {
			t.Fatal(err)
		}
		if err := stage.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := windows.FlushFileBuffers(root); err != nil {
		cp.FlushError = err.Error()
	}
	if err := json.NewEncoder(os.Stdout).Encode(cp); err != nil {
		t.Fatal(err)
	}
	// The parent kills the process before the child can unwind.
	<-time.After(time.Minute)
	t.Fatal("parent did not kill the child")
}
