package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

type downloadStdioOwner struct {
	*scriptedOwner
	started atomic.Int32
}

func (o *downloadStdioOwner) AcquireDownload(ctx context.Context) (downloadapi.Lease, error) {
	o.started.Add(1)
	return downloadStdioLease{ctx}, nil
}

type downloadStdioLease struct{ ctx context.Context }

func (l downloadStdioLease) Context() context.Context { return l.ctx }
func (downloadStdioLease) Release()                   {}
func (l downloadStdioLease) Download(src downloadapi.Source, stage downloadapi.Stage) error {
	switch src.DirectPath {
	case "/expired":
		return downloadapi.AttachmentUnavailable
	case "/offline":
		return downloadapi.ConnectionUnavailable
	}
	if err := stage.Reset(); err != nil {
		return err
	}
	data := []byte("synthetic attachment: " + src.MediaType)
	if _, err := stage.Write(data); err != nil {
		return err
	}
	if src.DirectPath == "/interrupted" {
		return downloadapi.Cancelled
	}
	return stage.Truncate(int64(len(data)))
}

func nativeDownloadPeer(t *testing.T) *stdioPeer {
	t.Helper()
	in, input, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = input.Close() })
	output, out, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	s := &cooperativeStreams{input: input, output: output, stdin: in, stdout: out}
	t.Cleanup(s.close)
	return newStdioPeerWith(s)
}

func TestDownloadStdioNativePipes(t *testing.T) {
	const chat = "491511000001@s.whatsapp.net"
	fixtures := []string{"image", "video", "audio", "document", "expired", "offline", "interrupted"}
	dir := privateDir(t)
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	// A native acceptance case needs a filesystem admitted by the cache.
	probe, err := private.OpenCacheRoot(dir)
	if errors.Is(err, private.ErrCacheUnsupported) {
		t.Skip("test filesystem not admitted")
	}
	if err != nil {
		t.Fatal(err)
	}
	_ = probe.Close()
	ctx := t.Context()
	st, err := store.Open(ctx, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range fixtures {
		kind := id
		if i >= 4 {
			kind = "image"
		}
		data := "synthetic attachment: " + kind
		n, hash := int64(len(data)), sha256.Sum256([]byte(data))
		if err := st.StoreMessage(ctx, store.Message{ChatJID: chat, SenderJID: chat, ID: id, Time: time.Now(), MediaType: kind,
			Media: store.MediaMeta{DirectPath: "/" + id, FileLength: &n, FileSHA256: hash[:], FileEncSHA256: hash[:], MediaKey: hash[:]}}); err != nil {
			_ = st.Close(ctx)
			t.Fatal(err)
		}
	}
	if err := st.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			original := newOwner
			t.Cleanup(func() { newOwner = original })
			owner := &downloadStdioOwner{scriptedOwner: newScriptedOwner()}
			newOwner = func(ownerDeps) (*ownerHandle, error) { return &ownerHandle{owner: owner}, nil }
			p := nativeDownloadPeer(t)
			var stderr bytes.Buffer
			done := make(chan int, 1)
			go func() {
				done <- run([]string{"stdio", "--data-dir", dir, fmt.Sprintf("--media-download-enabled=%t", enabled)}, p.stdin, p.stdout, &stderr, nil)
			}()
			defer func() {
				_ = p.input.Close()
				if code := awaitStdio(t, done, "stdio exit"); code != exitOK {
					t.Errorf("exit %d: %s", code, stderr.String())
				}
				_ = p.stdout.Close()
				for extra := range p.frames {
					t.Errorf("unexpected stdout: %q", extra)
				}
				if strings.Contains(stderr.String(), chat) || strings.Contains(stderr.String(), "synthetic attachment:") {
					t.Error("download diagnostics disclosed private data")
				}
			}()
			p.initialize(t)
			p.send(t, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
			if !bytes.Contains(p.reply(t, 2), []byte(`"name":"download_media"`)) {
				t.Fatal("embedded stdio did not advertise download_media")
			}
			for i, fixture := range fixtures {
				type callResult struct {
					IsError           bool
					StructuredContent struct {
						Path  string `json:"file_path"`
						Error struct{ Code downloadapi.Code }
					}
				}
				var result callResult
				for attempt := range 30 {
					id := 100 + i*30 + attempt
					p.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"download_media","arguments":{"chat_jid":%q,"message_id":%q}}}`, id, chat, fixture))
					result = callResult{}
					if err := json.Unmarshal(p.reply(t, id), &result); err != nil {
						t.Fatal(err)
					}
					if result.StructuredContent.Error.Code != downloadapi.Busy {
						break
					}
					time.Sleep(time.Millisecond)
				}
				want := map[string]downloadapi.Code{"offline": downloadapi.ConnectionUnavailable, "expired": downloadapi.AttachmentUnavailable, "interrupted": downloadapi.Cancelled}[fixture]
				if !enabled {
					want = downloadapi.DownloadDisabled
				}
				got := result.StructuredContent
				if got.Error.Code != want || result.IsError != (want != "") {
					t.Fatalf("%s: %+v, wanted %q", fixture, result, want)
				}
				if want != "" {
					if got.Path != "" {
						t.Fatal("failure returned a path")
					}
					continue
				}
				if !filepath.IsAbs(got.Path) || !strings.EqualFold(filepath.Dir(got.Path), filepath.Join(dir, "downloads")) {
					t.Fatalf("not a cache path: %q", got.Path)
				}
				f, err := private.OpenFile(got.Path, os.O_RDONLY)
				if err != nil {
					t.Fatal(err)
				}
				_ = f.Close()
				if data, err := os.ReadFile(got.Path); err != nil || string(data) != "synthetic attachment: "+fixture {
					t.Fatalf("%s data = %q, %v", fixture, data, err)
				}
			}
			wantAdmissions := int32(0)
			if enabled {
				wantAdmissions = int32(len(fixtures))
				entries, err := os.ReadDir(filepath.Join(dir, "downloads"))
				if err != nil || len(entries) != 4 {
					t.Fatalf("expected only the four complete entries: %v, %v", entries, err)
				}
			}
			if owner.started.Load() != wantAdmissions || owner.requestN.Load() != 0 {
				t.Fatal("unexpected download admissions or pairing workflow")
			}
		})
	}
}

func TestDownloadNeverRunsFromStandardInputOfServeOrConnect(t *testing.T) {
	previous := newOwner
	t.Cleanup(func() { newOwner = previous })
	owner := &downloadStdioOwner{scriptedOwner: newScriptedOwner()}
	owner.terminal = make(chan struct{})
	owner.startHook = func() { close(owner.terminal) }
	newOwner = func(ownerDeps) (*ownerHandle, error) { return &ownerHandle{owner: owner}, nil }
	dir := privateDir(t)
	var out, stderr bytes.Buffer
	// serve offers its tools over HTTP only: it neither reads standard input nor answers on standard output.
	list := `{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"
	args := withListen(t, "serve", "serve", "--data-dir", dir, "--media-download-enabled=true")
	_ = run(args, strings.NewReader(list), &out, &stderr, nil)
	if !owner.scriptedOwner.started.Load() || owner.requestN.Load() != 0 || out.Len() != 0 {
		t.Fatalf("unexpected serve behavior: %s\n%s", out.String(), stderr.String())
	}
	dir = privateDir(t)
	// Proxy is not implemented yet: refusing the flag must not fall back to embedded stdio.
	newOwner = func(ownerDeps) (*ownerHandle, error) {
		t.Fatal("--connect fell back to embedded stdio")
		return nil, nil
	}
	if code := run([]string{"stdio", "--data-dir", dir, "--connect", "http://127.0.0.1:1"}, strings.NewReader(list), io.Discard, io.Discard, nil); code != exitUsage {
		t.Fatalf("unsupported --connect exit = %d", code)
	}
	wantAbsent(t, filepath.Join(dir, "downloads"))
}
