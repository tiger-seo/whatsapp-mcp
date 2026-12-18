package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

const (
	testToken         = "wamcp_0123456789012345678901234567890123456789012"
	testSessionHeader = "Mcp-Session-Id"
	testVersionHeader = "Mcp-Protocol-Version"
	testChat          = "15550000001@s.whatsapp.net"
	testLatest        = "2025-11-25"
)

// holdReader is a synthetic read backend whose GetChat can be held until it is released or cancelled.
type holdReader struct {
	calls, cancelled atomic.Int64
	hold             atomic.Bool
	started, release chan struct{}
	done             chan struct{}
}

func newHoldReader(t *testing.T) *holdReader {
	r := &holdReader{started: make(chan struct{}, 64), release: make(chan struct{}, 64), done: make(chan struct{})}
	t.Cleanup(func() { close(r.done) })
	return r
}

func (r *holdReader) GetChat(ctx context.Context, jid string, _ bool) (store.ChatView, error) {
	r.calls.Add(1)
	if r.hold.Load() {
		r.started <- struct{}{}
		select {
		case <-r.release:
		case <-r.done:
		case <-ctx.Done():
			r.cancelled.Add(1)
			return store.ChatView{}, ctx.Err()
		}
	}
	return store.ChatView{JID: jid, Name: "Synthetic chat"}, nil
}

func (r *holdReader) ListChats(context.Context, string, store.ChatSort, bool, store.Page) ([]store.ChatView, error) {
	r.calls.Add(1)
	return nil, nil
}

func (r *holdReader) SearchContacts(context.Context, string, store.Page) ([]store.Contact, error) {
	r.calls.Add(1)
	return nil, nil
}

func (r *holdReader) DirectChat(context.Context, string) (store.ChatView, error) {
	r.calls.Add(1)
	return store.ChatView{JID: testChat}, nil
}

func (r *holdReader) ContactChats(context.Context, string, store.Page) ([]store.ChatView, error) {
	r.calls.Add(1)
	return nil, nil
}

func (r *holdReader) awaitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-r.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the held call did not start")
	}
}

// httpRig is the HTTP service on a loopback listener.
type httpRig struct {
	t      *testing.T
	h      *HTTPService
	server *Server
	log    *diagnosticWriter
	addr   string
	url    string
}

// serveHTTPRig serves a server whose tools are already registered.
func serveHTTPRig(t *testing.T, server *Server, log *diagnosticWriter) *httpRig {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &httpRig{t: t, server: server, log: log, addr: l.Addr().String()}
	r.url = "http://" + r.addr + "/mcp"
	r.h = NewHTTPService(server, testToken, r.addr)
	served := make(chan error, 1)
	go func() { served <- r.h.Serve(l) }()
	t.Cleanup(func() {
		r.h.Stop()
		select {
		case err := <-served:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("Serve did not return after Stop")
		}
	})
	return r
}

// newToolServer is a server with the read tools and diagnostics a test can inspect.
func newToolServer(t *testing.T, reader ChatContactReader, w *diagnosticWriter) *Server {
	t.Helper()
	d := NewDiagnostics(w, slog.LevelInfo)
	t.Cleanup(func() { d.Finish() })
	server := NewServer(NewSDKErrorLatch(), d)
	server.RegisterReadTools(reader)
	return server
}

func newHTTPRig(t *testing.T, reader ChatContactReader) *httpRig {
	t.Helper()
	w := &diagnosticWriter{}
	return serveHTTPRig(t, newToolServer(t, reader, w), w)
}

// httpRequest is one raw request. The zero value is an authenticated POST to /mcp with the JSON headers.
type httpRequest struct {
	verb, path, session, version, body, host string
	noToken                                  bool
	authorization                            []string // replaces the token's header
	header                                   map[string]string
}

type httpReply struct {
	status int
	body   string
	header http.Header
	// closed says that the server asked for the connection to be closed.
	closed bool
}

func buildRequest(ctx context.Context, base string, q httpRequest) (*http.Request, error) {
	verb, path := q.verb, q.path
	if verb == "" {
		verb = http.MethodPost
	}
	if path == "" {
		path = "/mcp"
	}
	req, err := http.NewRequestWithContext(ctx, verb, base+path, strings.NewReader(q.body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	switch {
	case q.authorization != nil:
		req.Header["Authorization"] = q.authorization
	case !q.noToken:
		req.Header.Set("Authorization", "Bearer "+testToken)
	}
	if q.session != "" {
		req.Header.Set(testSessionHeader, q.session)
	}
	if q.version != "" {
		req.Header.Set(testVersionHeader, q.version)
	}
	for k, v := range q.header {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	if q.host != "" {
		req.Host = q.host
	}
	return req, nil
}

// try sends one request on a connection of its own. It is safe on any goroutine.
func (r *httpRig) try(ctx context.Context, q httpRequest) (httpReply, error) {
	req, err := buildRequest(ctx, "http://"+r.addr, q)
	if err != nil {
		return httpReply{}, err
	}
	tr := &http.Transport{}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return httpReply{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return httpReply{}, err
	}
	return httpReply{status: resp.StatusCode, body: strings.TrimSpace(string(data)), header: resp.Header, closed: resp.Close}, nil
}

func (r *httpRig) do(q httpRequest) httpReply {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	reply, err := r.try(ctx, q)
	if err != nil {
		r.t.Fatal(err)
	}
	return reply
}

// message is the JSON-RPC message of a reply, from an event stream or a plain body; nil when it holds none.
func (p httpReply) message() map[string]any {
	data := p.body
	for line := range strings.SplitSeq(p.body, "\n") {
		if rest, ok := strings.CutPrefix(line, "data:"); ok {
			data = strings.TrimSpace(rest)
		}
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(data), &m)
	return m
}

// rpcCode is the JSON-RPC error code of a reply, and zero when it is not an error.
func (p httpReply) rpcCode() int {
	e, _ := p.message()["error"].(map[string]any)
	code, _ := e["code"].(float64)
	return int(code)
}

// toolCode is the error code of a tool result, "" for a successful one and "no result" otherwise.
func (p httpReply) toolCode() string {
	result, ok := p.message()["result"].(map[string]any)
	if !ok {
		return "no result"
	}
	structured, _ := result["structuredContent"].(map[string]any)
	e, _ := structured["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func initializeBody(version string) string {
	return `{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":"` + version + `","capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`
}

func callBody(id int, tool, arguments string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, id, tool, arguments)
}

func getChatBody(id int) string {
	return callBody(id, "get_chat", `{"chat_jid":"`+testChat+`"}`)
}

const (
	initializedBody = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	pingBody        = `{"jsonrpc":"2.0","id":"ping","method":"ping"}`
)

// open makes a session with raw requests and returns its ID.
func (r *httpRig) open() string {
	r.t.Helper()
	reply := r.do(httpRequest{body: initializeBody(testLatest)})
	id := reply.header.Get(testSessionHeader)
	if reply.status != http.StatusOK || id == "" || reply.rpcCode() != 0 {
		r.t.Fatalf("initialize: %d %q", reply.status, reply.body)
	}
	if n := r.do(httpRequest{session: id, version: testLatest, body: initializedBody}); n.status != http.StatusAccepted {
		r.t.Fatalf("initialized: %d %q", n.status, n.body)
	}
	return id
}

// in sends one message in a session.
func (r *httpRig) in(session, body string) httpReply {
	r.t.Helper()
	return r.do(httpRequest{session: session, version: testLatest, body: body})
}

// served checks that a session still runs a tool. A client can read a reply just before the guard releases the one
// tool credit, so a busy answer is asked again.
func (r *httpRig) served(session string) {
	r.t.Helper()
	for attempt := 0; ; attempt++ {
		reply := r.in(session, getChatBody(7))
		if reply.status == http.StatusOK && reply.toolCode() == "" {
			return
		}
		if reply.toolCode() != "busy" || attempt == 200 {
			r.t.Fatalf("the session does not serve: %d %q", reply.status, reply.body)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type bearer struct {
	token string
	base  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

// client connects an SDK client with its default options over HTTP.
func (r *httpRig) client() *sdk.ClientSession {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	r.t.Cleanup(cancel)
	tr := &http.Transport{}
	r.t.Cleanup(tr.CloseIdleConnections)
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "http-test", Version: "1"}, nil).Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint: r.url, HTTPClient: &http.Client{Transport: bearer{testToken, tr}},
	}, nil)
	if err != nil {
		r.t.Fatalf("connect: %v", err)
	}
	r.t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// dial opens a raw connection to the service.
func (r *httpRig) dial() net.Conn {
	r.t.Helper()
	c, err := net.DialTimeout("tcp", r.addr, 5*time.Second)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = c.Close() })
	return c
}

// head is the header block of an authenticated POST with the given body length and extra header lines.
func (r *httpRig) head(session string, length int, extra ...string) string {
	b := &strings.Builder{}
	fmt.Fprintf(b, "POST /mcp HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nAccept: application/json, text/event-stream\r\nContent-Length: %d\r\n",
		r.addr, testToken, length)
	if session != "" {
		fmt.Fprintf(b, "%s: %s\r\n%s: %s\r\n", testSessionHeader, session, testVersionHeader, testLatest)
	}
	for _, line := range extra {
		fmt.Fprintf(b, "%s\r\n", line)
	}
	b.WriteString("\r\n")
	return b.String()
}

// readResponse reads one response from a raw connection.
func readResponse(t *testing.T, c net.Conn) *http.Response {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("reading a response: %v", err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatalf("reading a response body: %v", err)
	}
	return resp
}

// closedWithin reads until the server closes the connection and reports how long that took.
func closedWithin(c net.Conn, limit time.Duration) (time.Duration, bool) {
	start := time.Now()
	_ = c.SetReadDeadline(start.Add(limit))
	defer func() { _ = c.SetReadDeadline(time.Time{}) }()
	_, err := io.Copy(io.Discard, c)
	var timeout net.Error
	return time.Since(start), !(errors.As(err, &timeout) && timeout.Timeout())
}

// held runs one request per session in the background and returns their replies as they come.
type heldReply struct {
	session int
	reply   httpReply
	err     error
}

func (r *httpRig) hold(reader *holdReader, sessions []string) <-chan heldReply {
	r.t.Helper()
	reader.hold.Store(true)
	out := make(chan heldReply, len(sessions))
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	r.t.Cleanup(func() { cancel(); wg.Wait() })
	for i, session := range sessions {
		wg.Go(func() {
			reply, err := r.try(ctx, httpRequest{session: session, version: testLatest, body: getChatBody(100 + i)})
			out <- heldReply{i, reply, err}
		})
		reader.awaitStarted(r.t)
	}
	return out
}

// logged counts the diagnostic lines that hold every part.
func (r *httpRig) logged(parts ...string) int {
	return countLines(r.log.String(), parts...)
}

func countLines(log string, parts ...string) int {
	n := 0
next:
	for line := range bytes.SplitSeq([]byte(log), []byte("\n")) {
		for _, part := range parts {
			if !bytes.Contains(line, []byte(part)) {
				continue next
			}
		}
		n++
	}
	return n
}
