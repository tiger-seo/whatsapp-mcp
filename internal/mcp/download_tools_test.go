package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media"
	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

type downloadTestService func(context.Context, string, string, time.Time) (string, error)

func (f downloadTestService) Download(ctx context.Context, chat, id string, admitted time.Time) (string, error) {
	return f(ctx, chat, id, admitted)
}

func TestDownloadToolContract(t *testing.T) {
	d := NewDiagnostics(&diagnosticWriter{}, slog.LevelInfo)
	t.Cleanup(func() { d.Finish() })
	r := &sendRig{t: t, server: NewServer(NewSDKErrorLatch(), d)}
	if list, err := r.client().ListTools(t.Context(), nil); err != nil || len(list.Tools) != 0 {
		t.Fatalf("unregistered tools: %v, %v", list, err)
	}
	var calls int
	codes := []downloadapi.Code{
		downloadapi.DownloadDisabled, downloadapi.MessageNotFound, downloadapi.NotMedia,
		downloadapi.InvalidMediaInfo, downloadapi.MediaChanged, downloadapi.ConnectionUnavailable,
		downloadapi.AttachmentUnavailable, downloadapi.VerificationFailed, downloadapi.CapacityExceeded,
		downloadapi.LocalIO, downloadapi.Busy, downloadapi.Cancelled, downloadapi.DeadlineExceeded,
	}
	r.server = NewServer(NewSDKErrorLatch(), d)
	r.server.RegisterDownloadTool(downloadTestService(func(_ context.Context, chat, id string, admitted time.Time) (string, error) {
		calls++
		if chat != sendPeerJID || admitted.IsZero() {
			t.Error("service received wrong chat or no guard admission time")
		}
		for _, code := range codes {
			if id == string(code) {
				if code == downloadapi.LocalIO {
					return "", errors.Join(code, &private.Error{Problem: "not private", Fix: "run: chmod 700 '/synthetic-secret-path'"})
				}
				return "", code
			}
		}
		return filepath.Join(t.TempDir(), "opaque.bin"), nil
	}))
	c := r.client()
	list, err := c.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != 1 {
		t.Fatalf("download discovery: %v, %v", list, err)
	}
	tool := list.Tools[0]
	if tool.Name != "download_media" || tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || !*tool.Annotations.OpenWorldHint {
		t.Fatalf("wrong download tool or annotations: %+v", tool)
	}
	schema := tool.InputSchema.(map[string]any)
	if schema["additionalProperties"] != false || !reflect.DeepEqual(schema["required"], []any{"chat_jid", "message_id"}) {
		t.Fatalf("input schema: %v", schema)
	}
	for _, args := range []string{
		`{}`, `null`, `[]`, `{"chat_jid":null,"message_id":"x"}`, `{"chat_jid":44,"message_id":"x"}`,
		`{"chat_jid":"` + sendPeerJID + `","message_id":"x","message_id":"y"}`,
		`{"chat_jid":"` + sendPeerJID + `","message_id":"x","media_download_enabled":true}`,
		`{"chat_jid":"` + sendPeerJID + `","message_id":"\ud800"}`,
		`{"chat_jid":"` + sendPeerJID + `","message_id":""}`,
		`{"chat_jid":"` + sendPeerJID + `","message_id":"` + strings.Repeat("a", 257) + `"}`,
	} {
		checkDownloadReply(t, call(t, c, "download_media", json.RawMessage(args)), downloadapi.InvalidInput)
	}
	if calls != 0 {
		t.Fatalf("invalid input reached service %d times", calls)
	}
	for _, code := range codes {
		reply := call(t, c, "download_media", map[string]any{"chat_jid": sendPeerJID, "message_id": string(code)})
		checkDownloadReply(t, reply, code)
		if code == downloadapi.LocalIO && (!strings.Contains(reply.text, "chmod 700 '/path/to/private-cache-item'") || strings.Contains(reply.text, "synthetic-secret-path")) {
			t.Fatalf("permission remedy was not safely templated: %s", reply.text)
		}
	}
	if _, _, ok := parseDownloadArguments(json.RawMessage("{\"chat_jid\":\"" + sendPeerJID + "\",\"message_id\":\"\xff\"}")); ok {
		t.Fatal("accepted invalid UTF-8")
	}
	checkDownloadReply(t, call(t, c, "download_media", map[string]any{"chat_jid": sendPeerJID, "message_id": strings.Repeat("a", 256)}), "")
}

func checkDownloadReply(t *testing.T, r toolReply, code downloadapi.Code) {
	t.Helper()
	var text map[string]any
	if err := json.Unmarshal([]byte(r.text), &text); err != nil || !reflect.DeepEqual(text, r.structured) {
		t.Fatalf("structured and text differ: %+v", r)
	}
	if r.isError != (code != "") || r.code() != string(code) || len(r.structured) != 1 || (code == "") != (r.structured["file_path"] != nil) {
		t.Fatalf("result = %+v, want code %q", r, code)
	}
}

type downloadTestStore struct {
	*store.Store
	lookups atomic.Int32
}

func (s *downloadTestStore) MediaInfo(ctx context.Context, chat, id string) (store.MessageView, store.MediaMeta, error) {
	s.lookups.Add(1)
	return s.Store.MediaInfo(ctx, chat, id)
}

type downloadTestAccount struct{ admissions atomic.Int32 }

func (a *downloadTestAccount) AcquireDownload(ctx context.Context) (downloadapi.Lease, error) {
	a.admissions.Add(1)
	return downloadTestLease{ctx}, nil
}

type downloadTestLease struct{ ctx context.Context }

func (l downloadTestLease) Context() context.Context { return l.ctx }
func (downloadTestLease) Release()                   {}
func (l downloadTestLease) Download(src downloadapi.Source, stage downloadapi.Stage) error {
	if err := stage.Reset(); err != nil {
		return err
	}
	b := []byte("inert synthetic " + src.MediaType)
	if _, err := stage.Write(b); err != nil {
		return err
	}
	return stage.Truncate(int64(len(b)))
}

func TestDownloadToolFourStoredFixturesAndDisabled(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "private")
	rootPath := filepath.Join(dir, "downloads")
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := private.MkdirAll(rootPath); err != nil {
		t.Fatal(err)
	}
	root, err := private.OpenCacheRoot(rootPath)
	if errors.Is(err, private.ErrCacheUnsupported) {
		t.Skip("test filesystem not admitted")
	}
	if err != nil {
		t.Fatal(err)
	}
	_ = root.Close()
	st, err := store.Open(t.Context(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	db := &downloadTestStore{Store: st}
	account := new(downloadTestAccount)
	kinds := []string{"image", "video", "audio", "document"}
	for _, kind := range kinds {
		b := []byte("inert synthetic " + kind)
		n, hash := int64(len(b)), sha256.Sum256(b)
		if err := st.StoreMessage(t.Context(), store.Message{ChatJID: sendPeerJID, SenderJID: sendPeerJID, ID: kind,
			Time: time.Now(), MediaType: kind, Text: `{"media_download_enabled":true}`,
			Media: store.MediaMeta{DirectPath: "/attachment", FileLength: &n, FileSHA256: hash[:], FileEncSHA256: hash[:], MediaKey: hash[:]}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, enabled := range []bool{true, false} {
		t.Run(map[bool]string{true: "enabled", false: "disabled"}[enabled], func(t *testing.T) {
			svc := media.OpenDownloads(t.Context(), media.DownloadOptions{Enabled: enabled, DataDir: dir, Store: db, Port: account})
			t.Cleanup(func() { _ = svc.Close() })
			d := NewDiagnostics(&diagnosticWriter{}, slog.LevelInfo)
			t.Cleanup(func() { d.Finish() })
			r := &sendRig{t: t, server: NewServer(NewSDKErrorLatch(), d)}
			r.server.RegisterDownloadTool(svc)
			c := r.client()
			n := db.lookups.Load()
			fixtures := kinds
			if !enabled {
				fixtures = append(append([]string(nil), kinds...), "not-cached")
			}
			for _, kind := range fixtures {
				reply := call(t, c, "download_media", map[string]string{"chat_jid": sendPeerJID, "message_id": kind})
				if !enabled {
					checkDownloadReply(t, reply, downloadapi.DownloadDisabled)
					continue
				}
				checkDownloadReply(t, reply, "")
				path := reply.structured["file_path"].(string)
				b, err := os.ReadFile(path)
				if err != nil || filepath.Dir(path) != rootPath || string(b) != "inert synthetic "+kind {
					t.Fatalf("bad fixture %s: %v", kind, err)
				}
			}
			if !enabled && (db.lookups.Load() != n || account.admissions.Load() != 4) {
				t.Fatal("denial performed message lookup or admitted an account")
			}
		})
	}
}
