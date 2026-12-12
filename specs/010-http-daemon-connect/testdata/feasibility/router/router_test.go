// Package router_test probes the planned session router: the SDK's exported per-session streamable transport,
// connected through the guarded Server.Connect. It is a scratch harness, not production code.
package router_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

const (
	chatA    = "15550000001@s.whatsapp.net"
	sessionH = "Mcp-Session-Id"
	versionH = "Mcp-Protocol-Version"
)

var statefulVersions = []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"}

// reader is the synthetic tool backend. With hold set, GetChat blocks until release or cancellation.
type reader struct {
	calls, cancelled atomic.Int64
	hold             atomic.Bool
	// lag delays the return of a cancelled call, so the client's HTTP request is surely gone by then.
	lag     atomic.Int64
	started chan struct{}
	release chan struct{}
}

func newReader() *reader {
	return &reader{started: make(chan struct{}, 16), release: make(chan struct{}, 16)}
}

func (r *reader) GetChat(ctx context.Context, jid string, _ bool) (store.ChatView, error) {
	r.calls.Add(1)
	if r.hold.Load() {
		r.started <- struct{}{}
		select {
		case <-r.release:
		case <-ctx.Done():
			r.cancelled.Add(1)
			time.Sleep(time.Duration(r.lag.Load()))
			return store.ChatView{}, ctx.Err()
		}
	}
	return store.ChatView{JID: jid, Name: "Synthetic chat"}, nil
}
func (r *reader) ListChats(context.Context, string, store.ChatSort, bool, store.Page) ([]store.ChatView, error) {
	return nil, nil
}
func (r *reader) SearchContacts(context.Context, string, store.Page) ([]store.Contact, error) {
	return nil, nil
}
func (r *reader) DirectChat(context.Context, string) (store.ChatView, error) {
	return store.ChatView{JID: chatA}, nil
}
func (r *reader) ContactChats(context.Context, string, store.Page) ([]store.ChatView, error) {
	return nil, nil
}

// bounded sits between the guard and the SDK transport. The production size check also runs an unexported
// preflight; only the size rule is copied here.
type bounded struct {
	inner *sdk.StreamableServerTransport
	limit *atomic.Int64
	errs  chan<- string
}

func (b bounded) Connect(ctx context.Context) (sdk.Connection, error) {
	c, err := b.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &boundedConn{Connection: c, limit: b.limit, errs: b.errs}, nil
}

type boundedConn struct {
	sdk.Connection
	limit *atomic.Int64
	errs  chan<- string
}

func (c *boundedConn) Write(ctx context.Context, m jsonrpc.Message) error {
	data, err := jsonrpc.EncodeMessage(m)
	if err != nil {
		return err
	}
	if int64(len(data)) >= c.limit.Load() {
		return errors.New("over-size reply")
	}
	// A reply the transport cannot deliver is discarded, so the guard frees its credit and keeps the session.
	if err := c.Connection.Write(ctx, m); err != nil {
		select {
		case c.errs <- err.Error():
		default:
		}
	}
	return nil
}

type session struct {
	transport *sdk.StreamableServerTransport
	ss        *mcp.ServerSession
	limit     atomic.Int64
}

type exchange struct {
	verb, rpc, version string
	status             int
}

type router struct {
	server *mcp.Server
	// passVersion skips the router's own protocol version check.
	passVersion bool
	writeErrs   chan string

	mu       sync.Mutex
	sessions map[string]*session
	log      []exchange
	ended    sync.WaitGroup
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}
func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (r *router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	sw := &statusWriter{ResponseWriter: w}
	var body []byte
	if req.Method == http.MethodPost {
		var err error
		if body, err = io.ReadAll(http.MaxBytesReader(w, req.Body, 512<<10)); err != nil {
			http.Error(sw, "body", http.StatusRequestEntityTooLarge)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	var msg struct {
		Method string `json:"method"`
	}
	_ = json.Unmarshal(body, &msg)
	// Recorded when the request arrives; the status is filled in when it ends.
	r.mu.Lock()
	i := len(r.log)
	r.log = append(r.log, exchange{verb: req.Method, rpc: msg.Method, version: req.Header.Get(versionH)})
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.log[i].status = sw.status
		r.mu.Unlock()
	}()

	if req.Method != http.MethodPost && req.Method != http.MethodDelete {
		sw.Header().Set("Allow", "POST, DELETE")
		http.Error(sw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if v := req.Header.Get(versionH); req.Method == http.MethodPost && !r.passVersion && v != "" && !slices.Contains(statefulVersions, v) {
		http.Error(sw, "unsupported protocol version", http.StatusBadRequest)
		return
	}
	id := req.Header.Get(sessionH)
	if id == "" {
		if req.Method != http.MethodPost || msg.Method != "initialize" {
			http.Error(sw, "bad request", http.StatusBadRequest)
			return
		}
		s, err := r.open()
		if err != nil {
			http.Error(sw, "no session", http.StatusInternalServerError)
			return
		}
		s.transport.ServeHTTP(sw, req)
		return
	}
	r.mu.Lock()
	s := r.sessions[id]
	r.mu.Unlock()
	if s == nil {
		http.Error(sw, "session not found", http.StatusNotFound)
		return
	}
	if req.Method == http.MethodDelete {
		r.remove(id)
		_ = s.ss.Close()
		sw.WriteHeader(http.StatusNoContent)
		return
	}
	s.transport.ServeHTTP(sw, req)
}

func (r *router) open() (*session, error) {
	s := &session{transport: &sdk.StreamableServerTransport{SessionID: rand.Text()}}
	s.limit.Store(8 << 20)
	ss, err := r.server.Connect(context.Background(), bounded{inner: s.transport, limit: &s.limit, errs: r.writeErrs})
	if err != nil {
		return nil, err
	}
	s.ss = ss
	r.mu.Lock()
	r.sessions[s.transport.SessionID] = s
	r.mu.Unlock()
	r.ended.Go(func() {
		<-ss.Stopped()
		r.remove(s.transport.SessionID)
		_ = ss.Wait()
	})
	return s, nil
}

func (r *router) remove(id string) {
	r.mu.Lock()
	delete(r.sessions, id)
	r.mu.Unlock()
}

func (r *router) get(id string) *session {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessions[id]
}

func (r *router) exchanges() []exchange {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.log)
}

type rig struct {
	router *router
	reader *reader
	latch  *mcp.SDKErrorLatch
	server *mcp.Server
	url    string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	d := mcp.NewDiagnostics(io.Discard, slog.LevelError)
	latch := mcp.NewSDKErrorLatch()
	server := mcp.NewServer(latch, d)
	rd := newReader()
	server.RegisterReadTools(rd)
	r := &router{server: server, sessions: map[string]*session{}, writeErrs: make(chan string, 16)}
	hs := httptest.NewServer(r)
	t.Cleanup(func() {
		r.mu.Lock()
		open := make([]*session, 0, len(r.sessions))
		for _, s := range r.sessions {
			open = append(open, s)
		}
		r.mu.Unlock()
		for _, s := range open {
			_ = s.ss.Close()
		}
		r.ended.Wait()
		hs.Close()
		d.Finish()
	})
	return &rig{router: r, reader: rd, latch: latch, server: server, url: hs.URL + "/mcp"}
}

func (g *rig) connect(t *testing.T) *sdk.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := sdk.NewClient(&sdk.Implementation{Name: "probe", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: g.url}, nil)
	if err != nil {
		t.Fatalf("connect: %v; exchanges %+v", err, g.router.exchanges())
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func getChat(ctx context.Context, cs *sdk.ClientSession) (*sdk.CallToolResult, error) {
	return cs.CallTool(ctx, &sdk.CallToolParams{Name: "get_chat", Arguments: map[string]any{"chat_jid": chatA}})
}

func mustCall(t *testing.T, cs *sdk.ClientSession) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	res, err := getChat(ctx, cs)
	if err != nil || res.IsError {
		t.Fatalf("tools/call: %+v, %v", res, err)
	}
}

func (g *rig) latchOpen(t *testing.T) {
	t.Helper()
	select {
	case <-g.latch.Done():
		t.Error("SDK error latch fired")
	default:
	}
}

func await(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// idle checks that a session holds only its standalone stream and no request, so a discarded reply leaked nothing.
func (g *rig) idle(t *testing.T, id string) {
	t.Helper()
	read := func() (int, int) {
		c := reflect.ValueOf(g.router.get(id).transport).Elem().FieldByName("connection").Elem()
		return c.FieldByName("streams").Len(), c.FieldByName("requestStreams").Len()
	}
	await(t, "stream release", func() bool { s, r := read(); return s == 1 && r == 0 })
}

// guardCount reads the unexported per-session guard map, which only the probe needs to see.
func guardCount(s *mcp.Server) int {
	return reflect.ValueOf(s).Elem().FieldByName("guards").Len()
}

func (g *rig) raw(t *testing.T, verb, id, version, body string) (int, string, http.Header) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, verb, g.url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if id != "" {
		req.Header.Set(sessionH, id)
	}
	if version != "" {
		req.Header.Set(versionH, version)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, strings.TrimSpace(string(data)), resp.Header
}

func TestLifecycleWithSDKClient(t *testing.T) {
	g := newRig(t)
	cs := g.connect(t)
	if got := cs.InitializeResult().ProtocolVersion; got != "2025-11-25" {
		t.Errorf("negotiated %q", got)
	}
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != 5 {
		t.Fatalf("tools/list: %+v, %v", list, err)
	}
	mustCall(t, cs)
	id := cs.ID()
	if err := cs.Close(); err != nil {
		t.Errorf("close: %v", err)
	}
	log := g.router.exchanges()
	for _, e := range log {
		t.Logf("%-6s %-26s version=%-10q status=%d", e.verb, e.rpc, e.version, e.status)
	}
	if last := log[len(log)-1]; last.verb != http.MethodDelete || last.status != http.StatusNoContent {
		t.Errorf("last exchange %+v", last)
	}
	if status, _, _ := g.raw(t, "POST", id, "2025-11-25", `{"jsonrpc":"2.0","id":9,"method":"tools/list"}`); status != http.StatusNotFound {
		t.Errorf("closed session answered %d", status)
	}
	g.latchOpen(t)
}

func TestBusy(t *testing.T) {
	g := newRig(t)
	cs := g.connect(t)
	g.reader.hold.Store(true)
	first := make(chan error, 1)
	go func() { _, err := getChat(t.Context(), cs); first <- err }()
	<-g.reader.started
	res, err := getChat(t.Context(), cs)
	if err != nil || !res.IsError {
		t.Fatalf("second call: %+v, %v", res, err)
	}
	text, _ := json.Marshal(res.StructuredContent)
	t.Logf("busy result: %s", text)
	if !strings.Contains(string(text), `"busy"`) || g.reader.calls.Load() != 1 {
		t.Errorf("calls = %d, result %s", g.reader.calls.Load(), text)
	}
	g.reader.release <- struct{}{}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	g.latchOpen(t)
}

// A client that cancels a call must keep its session, as it does over stdio.
func TestCancelKeepsSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		lag  time.Duration
	}{{"prompt handler", 0}, {"handler returns after the POST closed", 300 * time.Millisecond}} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t)
			cs := g.connect(t)
			id := cs.ID()
			g.reader.hold.Store(true)
			g.reader.lag.Store(int64(tc.lag))
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { _, err := getChat(ctx, cs); done <- err }()
			<-g.reader.started
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("cancelled call: %v", err)
			}
			await(t, "handler cancellation", func() bool { return g.reader.cancelled.Load() == 1 })
			time.Sleep(tc.lag + 200*time.Millisecond)
			g.reader.hold.Store(false)
			if g.router.get(id) == nil {
				select {
				case e := <-g.router.writeErrs:
					t.Logf("write error: %s", e)
				default:
				}
				for _, e := range g.router.exchanges() {
					t.Logf("%-6s %-26s status=%d", e.verb, e.rpc, e.status)
				}
				t.Fatal("session closed after a client cancel")
			}
			mustCall(t, cs)
			g.idle(t, id)
			g.latchOpen(t)
		})
	}
}

// The same cancellation without the HTTP request going away, as a client that only sends the notification.
func TestCancelNotificationAlone(t *testing.T) {
	g := newRig(t)
	cs := g.connect(t)
	id := cs.ID()
	g.reader.hold.Store(true)
	type reply struct {
		status int
		body   string
	}
	got := make(chan reply, 1)
	go func() {
		status, body, _ := g.raw(t, "POST", id, "2025-11-25", `{"jsonrpc":"2.0","id":41,"method":"tools/call","params":{"name":"get_chat","arguments":{"chat_jid":"`+chatA+`"}}}`)
		got <- reply{status, body}
	}()
	<-g.reader.started
	status, _, _ := g.raw(t, "POST", id, "2025-11-25", `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":41}}`)
	if status != http.StatusAccepted {
		t.Errorf("notification status %d", status)
	}
	r := <-got
	t.Logf("cancelled POST: %d %s", r.status, r.body)
	await(t, "handler cancellation", func() bool { return g.reader.cancelled.Load() == 1 })
	g.reader.hold.Store(false)
	if g.router.get(id) == nil {
		t.Fatal("session closed after notifications/cancelled")
	}
	mustCall(t, cs)
	g.latchOpen(t)
}

// A client that drops its POST without cancelling, as after its own timeout; the call then ends normally.
func TestDisconnectKeepsSession(t *testing.T) {
	g := newRig(t)
	cs := g.connect(t)
	id := cs.ID()
	g.reader.hold.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.url, strings.NewReader(`{"jsonrpc":"2.0","id":41,"method":"tools/call","params":{"name":"get_chat","arguments":{"chat_jid":"`+chatA+`"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream", sessionH: id, versionH: "2025-11-25"} {
		req.Header.Set(name, value)
	}
	dropped := make(chan struct{})
	go func() {
		defer close(dropped)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-g.reader.started
	cancel()
	<-dropped
	time.Sleep(200 * time.Millisecond)
	g.reader.hold.Store(false)
	g.reader.release <- struct{}{}
	time.Sleep(200 * time.Millisecond)
	if g.router.get(id) == nil {
		select {
		case e := <-g.router.writeErrs:
			t.Logf("write error: %s", e)
		default:
		}
		t.Fatal("session closed after a dropped request")
	}
	mustCall(t, cs)
	g.idle(t, id)
	g.latchOpen(t)
}

func TestDeleteCancelsRunningCall(t *testing.T) {
	g := newRig(t)
	cs := g.connect(t)
	id := cs.ID()
	g.reader.hold.Store(true)
	done := make(chan error, 1)
	go func() { _, err := getChat(t.Context(), cs); done <- err }()
	<-g.reader.started
	start := time.Now()
	status, _, _ := g.raw(t, "DELETE", id, "2025-11-25", "")
	t.Logf("DELETE status %d in %s", status, time.Since(start).Round(time.Millisecond))
	if status != http.StatusNoContent || g.reader.cancelled.Load() != 1 {
		t.Errorf("status %d, cancelled %d", status, g.reader.cancelled.Load())
	}
	select {
	case err := <-done:
		t.Logf("caller got: %v", err)
		if err == nil {
			t.Error("the call succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Error("the caller still waits")
	}
	g.latchOpen(t)
}

func TestOverSizeReplyClosesOnlyItsSession(t *testing.T) {
	g := newRig(t)
	a, b := g.connect(t), g.connect(t)
	aID, bID := a.ID(), b.ID()
	g.router.get(aID).limit.Store(64)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err := getChat(ctx, a)
	t.Logf("over-size call: %v", err)
	if err == nil || ctx.Err() != nil {
		t.Errorf("want a prompt failure, got %v", err)
	}
	await(t, "session A removal", func() bool { return g.router.get(aID) == nil })
	if status, _, _ := g.raw(t, "POST", aID, "2025-11-25", `{"jsonrpc":"2.0","id":9,"method":"tools/list"}`); status != http.StatusNotFound {
		t.Errorf("closed session answered %d", status)
	}
	if g.router.get(bID) == nil {
		t.Fatal("the other session closed")
	}
	mustCall(t, b)
	g.latchOpen(t)
}

func TestGuardEntriesAreReleased(t *testing.T) {
	g := newRig(t)
	const cycles = 20
	for i := range cycles {
		cs := g.connect(t)
		id := cs.ID()
		if i%2 == 0 {
			if err := cs.Close(); err != nil {
				t.Fatal(err)
			}
		} else {
			g.router.get(id).limit.Store(64)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			_, _ = getChat(ctx, cs)
			cancel()
		}
		await(t, "session removal", func() bool { return g.router.get(id) == nil })
	}
	g.router.ended.Wait()
	t.Logf("guard entries after %d sessions: %d", cycles, guardCount(g.server))
	if n := guardCount(g.server); n != 0 {
		t.Errorf("%d guard entries left", n)
	}
	g.latchOpen(t)
}

// What each protocol version request gets, with the router's own header check and without it.
func TestProtocolVersions(t *testing.T) {
	initialize := func(v string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + v + `","capabilities":{},"clientInfo":{"name":"probe","version":"1"}}}`
	}
	discover := `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"probe","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`
	for _, pass := range []bool{false, true} {
		for _, tc := range []struct{ name, header, body string }{
			{"initialize 2026-07-28, no header", "", initialize("2026-07-28")},
			{"initialize 2026-07-28, header", "2026-07-28", initialize("2026-07-28")},
			{"initialize 2025-06-18, no header", "", initialize("2025-06-18")},
			{"initialize, unknown header", "1999-01-01", initialize("2025-11-25")},
			{"server/discover without session", "2026-07-28", discover},
		} {
			g := newRig(t)
			g.router.passVersion = pass
			status, body, h := g.raw(t, "POST", "", tc.header, tc.body)
			if len(body) > 400 {
				body = body[:400]
			}
			t.Logf("router check=%v %s: %d session=%v %s", !pass, tc.name, status, h.Get(sessionH) != "", body)
		}
	}
}
