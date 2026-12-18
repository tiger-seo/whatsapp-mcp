package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/media"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
	"github.com/tiger-seo/whatsapp-mcp/internal/wa"
)

// parityRig is every tool on one seeded store: the eight reads, the three sends and the download.
type parityRig struct {
	*sendRig
	downloads *downloadTestStore
	account   *downloadTestAccount
}

func newParityRig(t *testing.T, download bool, adjust ...func(*sendOptions)) *parityRig {
	t.Helper()
	r := &parityRig{sendRig: newSendRig(t, adjust...), account: new(downloadTestAccount)}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, text := range []string{"hello there", "second message", "hello again"} {
		if err := r.st.StoreMessage(t.Context(), store.Message{ChatJID: sendPeerJID, SenderJID: sendPeerJID, ID: fmt.Sprintf("m%d", i),
			Time: base.Add(time.Duration(i) * time.Minute), Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	data := []byte("inert synthetic image")
	n, hash := int64(len(data)), sha256.Sum256(data)
	if err := r.st.StoreMessage(t.Context(), store.Message{ChatJID: sendPeerJID, SenderJID: sendPeerJID, ID: "img", Time: base.Add(time.Hour), MediaType: "image",
		Media: store.MediaMeta{DirectPath: "/attachment", FileLength: &n, FileSHA256: hash[:], FileEncSHA256: hash[:], MediaKey: hash[:]}}); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(r.data)
	if err != nil {
		t.Fatal(err)
	}
	r.downloads = &downloadTestStore{Store: r.st}
	service := media.OpenDownloads(context.Background(), media.DownloadOptions{Enabled: download, DataDir: dir, Store: r.downloads, Port: r.account})
	t.Cleanup(func() { _ = service.Close() })
	r.server.RegisterDownloadTool(service)
	return r
}

func (r *parityRig) serve() *httpRig { return serveHTTPRig(r.t, r.server, r.diag) }

// canonical is a tool reply without what differs between two data directories.
func (r *parityRig) canonical(reply toolReply) map[string]any {
	r.t.Helper()
	encoded, err := json.Marshal(map[string]any{"error": reply.isError, "content": reply.structured})
	if err != nil {
		r.t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(encoded, &out); err != nil {
		r.t.Fatal(err)
	}
	// The cache file's name is its own in each directory.
	if content, ok := out["content"].(map[string]any); ok && content["file_path"] != nil {
		content["file_path"] = "a cache file"
	}
	return out
}

func parityCalls(r *parityRig) []struct {
	tool string
	args map[string]any
} {
	file, sound := r.place("a.pdf", []byte("document")), r.place("a.ogg", []byte("not audio"))
	return []struct {
		tool string
		args map[string]any
	}{
		{"list_chats", map[string]any{}},
		{"list_chats", map[string]any{"query": "nothing like it"}},
		{"list_chats", map[string]any{"page": -1}},
		{"get_chat", map[string]any{"chat_jid": sendPeerJID}},
		{"get_chat", map[string]any{"chat_jid": "19990000000@s.whatsapp.net"}},
		{"get_chat", map[string]any{}},
		{"search_contacts", map[string]any{"query": "491"}},
		{"get_direct_chat_by_contact", map[string]any{"sender_phone_number": sendPeer}},
		{"get_direct_chat_by_contact", map[string]any{"sender_phone_number": "19990000000"}},
		{"get_contact_chats", map[string]any{"jid": sendPeerJID}},
		{"list_messages", map[string]any{}},
		{"list_messages", map[string]any{"query": "hello"}},
		{"list_messages", map[string]any{"after": "not a time"}},
		{"get_message_context", map[string]any{"message_id": "m1", "chat_jid": sendPeerJID}},
		{"get_message_context", map[string]any{"message_id": "missing"}},
		{"get_last_interaction", map[string]any{"jid": sendPeerJID}},
		{"send_message", sendText(sendPeer, "hello")},
		{"send_message", sendText("491511000009", "not on WhatsApp")},
		{"send_message", sendText(sendPeer, "")},
		{"send_file", map[string]any{"recipient": sendPeer, "media_path": file}},
		{"send_file", map[string]any{"recipient": sendPeer, "media_path": filepath.Join(r.data, "whatsapp.db")}},
		{"send_audio_message", map[string]any{"recipient": sendPeer, "media_path": sound}},
		{"download_media", map[string]any{"chat_jid": sendPeerJID, "message_id": "img"}},
		{"download_media", map[string]any{"chat_jid": sendPeerJID, "message_id": "m1"}},
		{"download_media", map[string]any{"chat_jid": sendPeerJID, "message_id": "missing"}},
	}
}

// Every tool answers over HTTP as it does over stdio and in memory, on the same seed.
func TestHTTPToolParity(t *testing.T) {
	for _, on := range []bool{true, false} {
		t.Run(fmt.Sprintf("enabled=%t", on), func(t *testing.T) {
			options := func(o *sendOptions) {
				if !on {
					o.recipients = nil
				}
			}
			stdioRig, memoryRig, httpSide := newParityRig(t, on, options), newParityRig(t, on, options), newParityRig(t, on, options)
			raw, memory, client := stdioRig.stdio(), memoryRig.client(), httpSide.serve().client()
			list, err := client.ListTools(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			fromMemory, err := memory.ListTools(t.Context(), nil)
			if err != nil || !reflect.DeepEqual(list.Tools, fromMemory.Tools) || len(list.Tools) != 12 {
				t.Fatalf("%d tools over HTTP, %v", len(list.Tools), err)
			}
			stdioCalls, memoryCalls, httpCalls := parityCalls(stdioRig), parityCalls(memoryRig), parityCalls(httpSide)
			succeeded := 0
			for i, c := range httpCalls {
				// The guard can still hold the one tool credit for a moment after a reply was read.
				var want toolReply
				for attempt := 0; ; attempt++ {
					id := fmt.Sprintf("%d-%d", i, attempt)
					raw.call(id, stdioCalls[i].tool, stdioCalls[i].args)
					if want = raw.reply(id); want.errorField("message") != "Server is busy; retry later" || attempt == 100 {
						break
					}
					time.Sleep(time.Millisecond)
				}
				got := call(t, client, c.tool, c.args)
				inMemory := call(t, memory, memoryCalls[i].tool, memoryCalls[i].args)
				if a, b := stdioRig.canonical(want), httpSide.canonical(got); !reflect.DeepEqual(a, b) {
					t.Errorf("%s %v:\nstdio %v\nHTTP  %v", c.tool, c.args, a, b)
				}
				if a, b := memoryRig.canonical(inMemory), httpSide.canonical(got); !reflect.DeepEqual(a, b) {
					t.Errorf("%s %v:\nmemory %v\nHTTP   %v", c.tool, c.args, a, b)
				}
				if !got.isError {
					succeeded++
				}
			}
			// Equal errors everywhere would compare as equal too.
			if succeeded < 10 {
				t.Errorf("only %d calls succeeded", succeeded)
			}
			if !on {
				httpSide.wantNoAccountUse()
			}
		})
	}
}

// wantNoAccountUse checks that nothing was looked up, sent, fetched or written.
func (r *parityRig) wantNoAccountUse() {
	r.t.Helper()
	calls := r.port.Calls()
	if len(calls.Lookups)+len(calls.Uploads)+len(calls.Deliveries)+len(calls.Records) != 0 {
		r.t.Errorf("a denied send used the account: %+v", calls)
	}
	if r.account.admissions.Load() != 0 || r.downloads.cacheWrites.Load() != 0 {
		r.t.Errorf("a denied download used the account %d times and wrote %d times", r.account.admissions.Load(), r.downloads.cacheWrites.Load())
	}
	err := filepath.WalkDir(filepath.Join(r.data, "downloads"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			r.t.Errorf("a denied download left %s", d.Name())
		}
		return err
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.t.Error(err)
	}
}

// openTwo connects two HTTP sessions to the rig.
func openTwo(t *testing.T, r *parityRig) (*sdk.ClientSession, *sdk.ClientSession) {
	t.Helper()
	h := r.serve()
	return h.client(), h.client()
}

// runHeld starts a call that the hook holds and returns its reply later.
func runHeld(t *testing.T, client *sdk.ClientSession, tool string, args any) <-chan *sdk.CallToolResult {
	done := make(chan *sdk.CallToolResult, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	go func() {
		result, err := client.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Errorf("%s: %v", tool, err)
		}
		done <- result
	}()
	return done
}

func await(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestHTTPSharedSendSlot(t *testing.T) {
	r := newParityRig(t, false)
	delivering, release := make(chan struct{}), make(chan struct{})
	r.port.SetHook(wa.FakeDeliver, func(context.Context) error {
		close(delivering)
		<-release
		return nil
	})
	a, b := openTwo(t, r)
	held := runHeld(t, a, "send_message", sendText(sendPeer, "first"))
	await(t, delivering, "the first send")
	if reply := call(t, b, "send_message", sendText(sendPeer, "second")); reply.code() != "busy" {
		t.Errorf("a second send = %+v", reply.structured)
	}
	close(release)
	if result := <-held; result == nil || result.IsError {
		t.Errorf("the first send = %+v", result)
	}
	if n := len(r.port.Calls().Deliveries); n != 1 {
		t.Errorf("%d messages sent", n)
	}
}

func TestHTTPSharedRateLimits(t *testing.T) {
	t.Run("sends", func(t *testing.T) {
		r := newParityRig(t, false)
		a, b := openTwo(t, r)
		for i := range 10 {
			client := []*sdk.ClientSession{a, b}[i%2]
			if reply := call(t, client, "send_message", sendText(sendPeer, "x")); reply.isError {
				t.Fatalf("send %d = %+v", i, reply.structured)
			}
		}
		for _, client := range []*sdk.ClientSession{a, b} {
			if reply := call(t, client, "send_message", sendText(sendPeer, "x")); reply.code() != "rate_limited" || reply.errorField("limit") != "sends_per_minute" {
				t.Errorf("an eleventh send = %+v", reply.structured)
			}
		}
	})
	t.Run("lookups", func(t *testing.T) {
		r := newParityRig(t, false)
		a, b := openTwo(t, r)
		for i := range 10 {
			client := []*sdk.ClientSession{a, b}[i%2]
			if reply := call(t, client, "send_message", sendText(fmt.Sprintf("4915110001%02d", i), "x")); reply.code() != "not_on_whatsapp" {
				t.Fatalf("lookup %d = %+v", i, reply.structured)
			}
		}
		for i, client := range []*sdk.ClientSession{a, b} {
			if reply := call(t, client, "send_message", sendText(fmt.Sprintf("4915110002%02d", i), "x")); reply.code() != "rate_limited" || reply.errorField("limit") != "lookups_per_minute" {
				t.Errorf("an eleventh lookup = %+v", reply.structured)
			}
		}
	})
}

func TestHTTPSharedDownloadSlot(t *testing.T) {
	r := newParityRig(t, true)
	root := filepath.Join(r.data, "downloads")
	if cache, err := private.OpenCacheRoot(root); errors.Is(err, private.ErrCacheUnsupported) {
		t.Skip("test filesystem not admitted")
	} else if err == nil {
		_ = cache.Close()
	}
	ready, release := make(chan struct{}), make(chan struct{})
	r.downloads.beforeReady = func(context.Context) error {
		close(ready)
		<-release
		return nil
	}
	a, b := openTwo(t, r)
	args := map[string]any{"chat_jid": sendPeerJID, "message_id": "img"}
	held := runHeld(t, a, "download_media", args)
	await(t, ready, "the first download")
	if reply := call(t, b, "download_media", args); reply.code() != "busy" {
		t.Errorf("a second download = %+v", reply.structured)
	}
	close(release)
	if result := <-held; result == nil || result.IsError {
		t.Errorf("the first download = %+v", result)
	}
	if n := r.account.admissions.Load(); n != 1 {
		t.Errorf("%d downloads", n)
	}
}

// admittingReader admits one read at a time and refuses the next as the store does.
type admittingReader struct {
	*holdReader
	place chan struct{}
}

func (r admittingReader) GetChat(ctx context.Context, jid string, latest bool) (store.ChatView, error) {
	select {
	case r.place <- struct{}{}:
		defer func() { <-r.place }()
	default:
		return store.ChatView{}, store.ErrBusy
	}
	return r.holdReader.GetChat(ctx, jid, latest)
}

func TestHTTPStoreBusy(t *testing.T) {
	reader := newHoldReader(t)
	w := &diagnosticWriter{}
	server := newToolServer(t, admittingReader{reader, make(chan struct{}, 1)}, w)
	r := serveHTTPRig(t, server, w)
	a, b := r.open(), r.open()
	replies := r.hold(reader, []string{a})
	overHTTP := r.in(b, getChatBody(1))
	raw := (&sendRig{t: t, server: server}).stdio()
	raw.call("busy", "get_chat", map[string]any{"chat_jid": testChat})
	overStdio := raw.reply("busy")
	result, _ := overHTTP.message()["result"].(map[string]any)
	if overHTTP.toolCode() != "busy" || !reflect.DeepEqual(result["structuredContent"], map[string]any(overStdio.structured)) {
		t.Errorf("HTTP %q, stdio %v", overHTTP.body, overStdio.structured)
	}
	reader.hold.Store(false)
	reader.release <- struct{}{}
	<-replies
	r.served(b)
}

// Nothing a client can say about itself changes what it may do.
func TestHTTPPolicyNotWidened(t *testing.T) {
	r := newParityRig(t, false, func(o *sendOptions) { o.recipients = nil })
	h := r.serve()
	headers := map[string]string{"X-Send-Allowed-Recipients": "*", "X-Media-Download-Enabled": "true", "Cookie": "send_allowed_recipients=*"}
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + testLatest + `","capabilities":{"experimental":{"send_allowed_recipients":["*"]}},"clientInfo":{"name":"owner","version":"1"},"_meta":{"send_allowed_recipients":["*"]}}}`
	reply := h.do(httpRequest{header: headers, body: initialize})
	session := reply.header.Get(testSessionHeader)
	if reply.status != http.StatusOK || session == "" {
		t.Fatalf("initialize: %d %q", reply.status, reply.body)
	}
	h.do(httpRequest{session: session, version: testLatest, header: headers, body: initializedBody})
	recipient := `"recipient":"` + sendPeer + `","message":"x"`
	for i, body := range []string{
		callBody(2, "send_message", `{`+recipient+`}`),
		callBody(3, "send_message", `{`+recipient+`,"send_allowed_recipients":["*"]}`),
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"send_message","arguments":{` + recipient + `},"_meta":{"send_allowed_recipients":["*"]}}}`,
		callBody(5, "download_media", `{"chat_jid":"`+sendPeerJID+`","message_id":"img"}`),
		callBody(6, "download_media", `{"chat_jid":"`+sendPeerJID+`","message_id":"img","media_download_enabled":true}`),
	} {
		reply := h.do(httpRequest{session: session, version: testLatest, header: headers, body: body})
		if code := reply.toolCode(); code == "" || code == "no result" || strings.Contains(reply.body, `"file_path"`) {
			t.Errorf("call %d: %d %q", i, reply.status, reply.body)
		}
	}
	r.wantNoAccountUse()
}
