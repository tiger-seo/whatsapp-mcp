//go:build linux || darwin

package privateprobe

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const unixCrashEnv = "WA_CACHE_UNIX_CRASH_CHILD"

type unixCrashCheckpoint struct {
	Dev    uint64
	Ino    uint64
	Marker [32]byte
}

func TestUnixNamespaceProcessCrash(t *testing.T) {
	for _, step := range []string{"create", "marker", "rename", "remove"} {
		t.Run(step, func(t *testing.T) {
			dir := privateProbeRoot(t)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, exe, "-test.run=^TestUnixNamespaceProcessCrashChild$")
			child.Env = append(os.Environ(), unixCrashEnv+"="+step)
			child.Dir, child.Stderr = dir, os.Stderr
			pipe, err := child.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer pipe.Close()
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			var cp unixCrashCheckpoint
			var output bytes.Buffer
			decodeErr := json.NewDecoder(io.TeeReader(io.LimitReader(pipe, 4096), &output)).Decode(&cp)
			killErr, waitErr := child.Process.Kill(), child.Wait()
			if decodeErr != nil || killErr != nil || waitErr == nil || ctx.Err() != nil {
				t.Fatalf("checkpoint/kill/wait: %v / %v / %v (context %v), output %s", decodeErr, killErr, waitErr, ctx.Err(), output.Bytes())
			}
			status, ok := child.ProcessState.Sys().(syscall.WaitStatus)
			if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
				t.Fatalf("child was not killed: %v", waitErr)
			}
			root, _, err := probeOpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(root)
			name := "stage"
			if step == "rename" || step == "remove" {
				name = "final"
				var st unix.Stat_t
				if err := unix.Fstatat(root, "stage", &st, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, unix.ENOENT) {
					t.Fatalf("stage still exists: %v", err)
				}
			}
			fd, err := unix.Openat(root, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
			if step == "remove" {
				if !errors.Is(err, unix.ENOENT) {
					if err == nil {
						unix.Close(fd)
					}
					t.Fatalf("removed object exists: %v", err)
				}
				t.Logf("%s persisted after SIGKILL", step)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			file := os.NewFile(uintptr(fd), name)
			defer file.Close()
			st, err := probePrivateStat(fd, false)
			if err != nil || uint64(st.Dev) != cp.Dev || st.Ino != cp.Ino {
				t.Fatalf("identity/privacy after kill: %v", err)
			}
			got, err := io.ReadAll(file)
			if err != nil || string(got) != "owned" {
				t.Fatalf("content after kill: %q %v", got, err)
			}
			marker := make([]byte, 33)
			n, err := unix.Fgetxattr(fd, unixProbeMarker, marker)
			if step == "create" {
				if err == nil {
					t.Fatal("unexpected marker")
				}
			} else if err != nil || !bytes.Equal(marker[:n], cp.Marker[:]) {
				t.Fatalf("marker after kill: %v", err)
			}
			t.Logf("%s persisted after SIGKILL", step)
		})
	}
}

func TestUnixNamespaceProcessCrashChild(t *testing.T) {
	step := os.Getenv(unixCrashEnv)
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
	root, rootID, err := probeOpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(root)
	fd, err := unix.Openat(root, "stage", unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(fd), "stage")
	defer file.Close()
	if _, err := file.WriteString("owned"); err != nil {
		t.Fatal(err)
	}
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
	id, err := probePrivateStat(fd, false)
	if err != nil {
		t.Fatal(err)
	}
	cp := unixCrashCheckpoint{Dev: uint64(id.Dev), Ino: id.Ino}
	if step != "create" {
		if _, err := rand.Read(cp.Marker[:]); err != nil {
			t.Fatal(err)
		}
		if err := unix.Fsetxattr(fd, unixProbeMarker, cp.Marker[:], unix.XATTR_CREATE); err != nil {
			t.Fatal(err)
		}
		if err := file.Sync(); err != nil {
			t.Fatal(err)
		}
	}
	if step == "rename" || step == "remove" {
		if err := probeRenameNoReplace(root, "stage", "final"); err != nil {
			t.Fatal(err)
		}
	}
	if step == "remove" {
		if err := probeRemoveOwned(root, dir, rootID, id, "final", cp.Marker[:]); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Fsync(root); err != nil {
		t.Fatalf("directory sync required: %v", err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(cp); err != nil {
		t.Fatal(err)
	}
	<-time.After(time.Minute)
	t.Fatal("parent did not kill the child")
}
