// Package harness is the scratch router shared by the feasibility probes F2 to F5. It is the F1 router plus the
// checks of the endpoint contract (Host and Origin, token, path, method, headers, body, session and in-flight
// limits, the accept-time connection limit). It is not production code; the production router is written in
// internal/mcp after the design review. It copies only the rules, not the unexported helpers of internal/mcp.
package harness

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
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
	ChatA    = "15550000001@s.whatsapp.net"
	SessionH = "Mcp-Session-Id"
	VersionH = "Mcp-Protocol-Version"
)

var statefulVersions = []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"}

// Limits are the plan's budgets. A probe may lower one to reach it cheaply.
type Limits struct {
	Sessions    int
	InFlight    int
	Connections int
	Body        int64
	SendBody    int64
	Response    int64
}

// ProductionLimits are the values in the plan's resource table.
func ProductionLimits() Limits {
	return Limits{Sessions: 8, InFlight: 16, Connections: 16, Body: 64 << 10, SendBody: 512 << 10, Response: 8 << 20}
}

// Reader is the synthetic tool backend. With Hold set, GetChat blocks until Release or cancellation; with
// IgnoreCancel set it blocks until Release only, like a handler that does not watch its context.
type Reader struct {
	Calls, Cancelled atomic.Int64
	Hold             atomic.Bool
	IgnoreCancel     atomic.Bool
	Started          chan struct{}
	Release          chan struct{}
}

func NewReader() *Reader {
	return &Reader{Started: make(chan struct{}, 64), Release: make(chan struct{}, 64)}
}

func (r *Reader) GetChat(ctx context.Context, jid string, _ bool) (store.ChatView, error) {
	r.Calls.Add(1)
	if r.Hold.Load() {
		r.Started <- struct{}{}
		if r.IgnoreCancel.Load() {
			<-r.Release
		} else {
			select {
			case <-r.Release:
			case <-ctx.Done():
				r.Cancelled.Add(1)
				return store.ChatView{}, ctx.Err()
			}
		}
	}
	return store.ChatView{JID: jid, Name: "Synthetic chat"}, nil
}
func (r *Reader) ListChats(context.Context, string, store.ChatSort, bool, store.Page) ([]store.ChatView, error) {
	return nil, nil
}
func (r *Reader) SearchContacts(context.Context, string, store.Page) ([]store.Contact, error) {
	return nil, nil
}
func (r *Reader) DirectChat(context.Context, string) (store.ChatView, error) {
	return store.ChatView{JID: ChatA}, nil
}
func (r *Reader) ContactChats(context.Context, string, store.Page) ([]store.ChatView, error) {
	return nil, nil
}

// bounded sits between the guard and the SDK transport, as in F1 (the size rule only, then discard what the
// transport cannot deliver).
type bounded struct {
	inner *sdk.StreamableServerTransport
	limit int64
}

func (b bounded) Connect(ctx context.Context) (sdk.Connection, error) {
	c, err := b.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &boundedConn{Connection: c, limit: b.limit}, nil
}

type boundedConn struct {
	sdk.Connection
	limit int64
}

func (c *boundedConn) Write(ctx context.Context, m jsonrpc.Message) error {
	data, err := jsonrpc.EncodeMessage(m)
	if err != nil {
		return err
	}
	if int64(len(data)) >= c.limit {
		return errors.New("over-size reply")
	}
	_ = c.Connection.Write(ctx, m)
	return nil
}

// Session is one open MCP session of the router.
type Session struct {
	Transport *sdk.StreamableServerTransport
	SS        *mcp.ServerSession
}

// Daemon is the scratch router, its listener and its backend.
type Daemon struct {
	Token  string
	Limits Limits
	Server *mcp.Server
	Latch  *mcp.SDKErrorLatch
	Diag   *mcp.Diagnostics
	Reader *Reader
	// SkipBodyChecks passes every body to the SDK, to show what the router's check prevents.
	SkipBodyChecks bool
	// SDKDispatches counts requests handed to a session transport's ServeHTTP.
	SDKDispatches atomic.Int64
	// ClosedAtAccept counts connections closed at accept because the connection limit was reached.
	ClosedAtAccept atomic.Int64

	Addr string
	Port string
	URL  string

	hs       *http.Server
	ln       *limitListener
	inflight atomic.Int64
	mu       sync.Mutex
	sessions map[string]*Session
	refusals map[string]int64
	ended    sync.WaitGroup
}

// Start serves a new daemon on a loopback port and registers cleanup.
func Start(t testing.TB, lim Limits) *Daemon {
	t.Helper()
	d := &Daemon{Token: "wamcp_" + rand.Text() + rand.Text(), Limits: lim, sessions: map[string]*Session{}, refusals: map[string]int64{}}
	d.Diag = mcp.NewDiagnostics(io.Discard, slog.LevelError)
	d.Latch = mcp.NewSDKErrorLatch()
	d.Server = mcp.NewServer(d.Latch, d.Diag)
	d.Reader = NewReader()
	d.Server.RegisterReadTools(d.Reader)
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d.ln = &limitListener{Listener: raw, limit: int64(lim.Connections), closed: &d.ClosedAtAccept}
	d.Addr = raw.Addr().String()
	_, d.Port, _ = net.SplitHostPort(d.Addr)
	d.URL = "http://" + d.Addr + "/mcp"
	d.hs = &http.Server{Handler: d, MaxHeaderBytes: 16 << 10}
	go func() { _ = d.hs.Serve(d.ln) }()
	t.Cleanup(func() {
		d.Stop(5 * time.Second)
		d.Diag.Finish()
	})
	return d
}

// Stop closes the listener, closes every session (cancelling running calls), waits for the handlers up to wait and
// then closes the server. It does not call http.Server.Shutdown: Shutdown treats a connection that never sent a
// request as active for 5 s, which would use the whole wait whenever a client pre-dialled one (found by F2).
// It reports whether everything returned in time.
func (d *Daemon) Stop(wait time.Duration) bool {
	_ = d.ln.Listener.Close()
	d.mu.Lock()
	open := make([]*Session, 0, len(d.sessions))
	for _, s := range d.sessions {
		open = append(open, s)
	}
	d.mu.Unlock()
	closed := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for _, s := range open {
			wg.Go(func() { _ = s.SS.Close() })
		}
		wg.Wait()
		d.ended.Wait()
		for d.inflight.Load() > 0 {
			time.Sleep(time.Millisecond)
		}
		close(closed)
	}()
	ok := true
	select {
	case <-closed:
	case <-time.After(wait):
		ok = false
	}
	_ = d.hs.Close()
	return ok
}

// WaitSessionsClosed blocks until every session closed in Stop has fully ended; for tests that stopped late.
func (d *Daemon) WaitSessionsClosed() { d.ended.Wait() }

func (d *Daemon) refuse(reason string) {
	d.mu.Lock()
	d.refusals[reason]++
	d.mu.Unlock()
}

// Refusals returns the per-reason refusal counts.
func (d *Daemon) Refusals() map[string]int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]int64{}
	for k, v := range d.refusals {
		out[k] = v
	}
	return out
}

// SessionCount is the number of open sessions.
func (d *Daemon) SessionCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.sessions)
}

func (d *Daemon) Get(id string) *Session {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sessions[id]
}

// InFlight is the number of requests between the in-flight check and the end of their handler.
func (d *Daemon) InFlight() int64 { return d.inflight.Load() }

func (d *Daemon) hostOK(host string) bool {
	h, port, err := net.SplitHostPort(host)
	if err != nil || port != d.Port {
		return false
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}

func (d *Daemon) tokenOK(req *http.Request) bool {
	vals := req.Header.Values("Authorization")
	if len(vals) != 1 {
		return false
	}
	scheme, value, ok := strings.Cut(vals[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(value), []byte(d.Token)) == 1
}

func fail(w http.ResponseWriter, code int, text string) { http.Error(w, text, code) }

func (d *Daemon) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	// 2: Host and Origin.
	if _, hasOrigin := req.Header["Origin"]; hasOrigin || !d.hostOK(req.Host) {
		d.refuse("host_origin")
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	// 3: token.
	if !d.tokenOK(req) {
		d.refuse("unauthenticated")
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	// 4: path.
	if req.URL.Path != "/mcp" {
		d.refuse("not_found")
		fail(w, http.StatusNotFound, "not found")
		return
	}
	// 5: method.
	if req.Method != http.MethodPost && req.Method != http.MethodDelete {
		d.refuse("method")
		w.Header().Set("Allow", "POST, DELETE")
		fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body []byte
	var msg struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if req.Method == http.MethodPost {
		// 6: headers.
		if ct, _, _ := strings.Cut(req.Header.Get("Content-Type"), ";"); strings.TrimSpace(ct) != "application/json" {
			d.refuse("method")
			fail(w, http.StatusUnsupportedMediaType, "unsupported media type")
			return
		}
		accept := req.Header.Get("Accept")
		if !strings.Contains(accept, "application/json") || !strings.Contains(accept, "text/event-stream") || req.Header.Get("Last-Event-ID") != "" {
			d.refuse("method")
			fail(w, http.StatusBadRequest, "bad request")
			return
		}
		if v := req.Header.Get(VersionH); v != "" && !slices.Contains(statefulVersions, v) {
			d.refuse("method")
			fail(w, http.StatusBadRequest, "bad request")
			return
		}
		// 7: body, read through a cap, size by tool, one JSON object.
		var err error
		if body, err = io.ReadAll(io.LimitReader(req.Body, d.Limits.SendBody+1)); err != nil {
			d.refuse("body")
			fail(w, http.StatusBadRequest, "bad request")
			return
		}
		if !d.SkipBodyChecks {
			if int64(len(body)) > d.Limits.SendBody {
				d.refuse("body")
				fail(w, http.StatusRequestEntityTooLarge, "too large")
				return
			}
			trimmed := bytes.TrimSpace(body)
			if !json.Valid(trimmed) || len(trimmed) == 0 || trimmed[0] != '{' {
				d.refuse("body")
				fail(w, http.StatusBadRequest, "bad request")
				return
			}
			_ = json.Unmarshal(trimmed, &msg)
			send := msg.Method == "tools/call" && slices.Contains([]string{"send_message", "send_file", "send_audio_message"}, msg.Params.Name)
			if !send && int64(len(body)) > d.Limits.Body {
				d.refuse("body")
				fail(w, http.StatusRequestEntityTooLarge, "too large")
				return
			}
		} else {
			_ = json.Unmarshal(bytes.TrimSpace(body), &msg)
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	// 8: session.
	id := req.Header.Get(SessionH)
	var s *Session
	if id == "" {
		if req.Method != http.MethodPost || msg.Method != "initialize" {
			d.refuse("session")
			fail(w, http.StatusBadRequest, "bad request")
			return
		}
		var ok bool
		if s, ok = d.reserve(); !ok {
			d.refuse("session")
			w.Header().Set("Retry-After", "5")
			fail(w, http.StatusServiceUnavailable, "no session slot")
			return
		}
	} else {
		if req.Method == http.MethodPost && msg.Method == "initialize" {
			d.refuse("session")
			fail(w, http.StatusBadRequest, "bad request")
			return
		}
		if s = d.Get(id); s == nil {
			d.refuse("not_found")
			fail(w, http.StatusNotFound, "session not found")
			return
		}
	}
	// 9: requests in flight.
	if d.inflight.Add(1) > int64(d.Limits.InFlight) {
		d.inflight.Add(-1)
		d.refuse("capacity")
		if id == "" {
			d.drop(s)
		}
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusServiceUnavailable, "busy")
		return
	}
	defer d.inflight.Add(-1)
	if req.Method == http.MethodDelete {
		d.remove(id)
		_ = s.SS.Close()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	d.SDKDispatches.Add(1)
	s.Transport.ServeHTTP(w, req)
}

// reserve creates a session if a slot is free. The session is connected through the guard, as production will.
func (d *Daemon) reserve() (*Session, bool) {
	d.mu.Lock()
	if len(d.sessions) >= d.Limits.Sessions {
		d.mu.Unlock()
		return nil, false
	}
	tr := &sdk.StreamableServerTransport{SessionID: rand.Text()}
	d.mu.Unlock()
	ss, err := d.Server.Connect(context.Background(), bounded{inner: tr, limit: d.Limits.Response})
	if err != nil {
		return nil, false
	}
	s := &Session{Transport: tr, SS: ss}
	d.mu.Lock()
	if len(d.sessions) >= d.Limits.Sessions {
		d.mu.Unlock()
		_ = ss.Close()
		return nil, false
	}
	d.sessions[tr.SessionID] = s
	d.mu.Unlock()
	d.ended.Go(func() {
		<-ss.Stopped()
		d.remove(tr.SessionID)
		_ = ss.Wait()
	})
	return s, true
}

func (d *Daemon) drop(s *Session) {
	if s == nil {
		return
	}
	d.remove(s.Transport.SessionID)
	_ = s.SS.Close()
}

func (d *Daemon) remove(id string) {
	d.mu.Lock()
	delete(d.sessions, id)
	d.mu.Unlock()
}

// limitListener closes a connection over the limit at accept without reading it.
type limitListener struct {
	net.Listener
	limit  int64
	open   atomic.Int64
	closed *atomic.Int64
}

func (l *limitListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.open.Add(1) > l.limit {
			l.open.Add(-1)
			l.closed.Add(1)
			_ = c.Close()
			continue
		}
		return &limitConn{Conn: c, l: l}, nil
	}
}

type limitConn struct {
	net.Conn
	l    *limitListener
	once sync.Once
}

func (c *limitConn) Close() error {
	c.once.Do(func() { c.l.open.Add(-1) })
	return c.Conn.Close()
}

// AuthTransport adds the bearer token to every request.
type AuthTransport struct {
	Token string
	Base  http.RoundTripper
}

func (a AuthTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+a.Token)
	base := a.Base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(r)
}

// Connect opens an SDK client session with the token.
func (d *Daemon) Connect(t testing.TB) *sdk.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := sdk.NewClient(&sdk.Implementation{Name: "probe", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint:   d.URL,
		HTTPClient: &http.Client{Transport: AuthTransport{Token: d.Token, Base: &http.Transport{}}},
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func GetChat(ctx context.Context, cs *sdk.ClientSession) (*sdk.CallToolResult, error) {
	return cs.CallTool(ctx, &sdk.CallToolParams{Name: "get_chat", Arguments: map[string]any{"chat_jid": ChatA}})
}

// Req describes one raw request.
type Req struct {
	Verb, Session, Version, Body string
	// NoToken omits the Authorization header; Token overrides it.
	NoToken bool
	Token   string
	Header  map[string]string
	// Host, when set, replaces the Host header.
	Host string
}

// Reply is a raw response.
type Reply struct {
	Status int
	Body   string
	Header http.Header
}

// Raw sends one request with the default JSON headers.
func (d *Daemon) Raw(t testing.TB, r Req) Reply {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	verb := r.Verb
	if verb == "" {
		verb = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, verb, d.URL, strings.NewReader(r.Body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if !r.NoToken {
		tok := d.Token
		if r.Token != "" {
			tok = r.Token
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if r.Session != "" {
		req.Header.Set(SessionH, r.Session)
	}
	if r.Version != "" {
		req.Header.Set(VersionH, r.Version)
	}
	for k, v := range r.Header {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	if r.Host != "" {
		req.Host = r.Host
	}
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return Reply{Status: resp.StatusCode, Body: strings.TrimSpace(string(data)), Header: resp.Header}
}

func (d *Daemon) LatchFired() bool {
	select {
	case <-d.Latch.Done():
		return true
	default:
		return false
	}
}

// Await polls until ok or five seconds pass.
func Await(t testing.TB, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// Initialize is an initialize request body for a protocol version.
func Initialize(version string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + version + `","capabilities":{},"clientInfo":{"name":"probe","version":"1"}}}`
}

// ToolCall is a get_chat request body with the given JSON-RPC id.
func ToolCall(id int) string {
	return `{"jsonrpc":"2.0","id":` + itoa(id) + `,"method":"tools/call","params":{"name":"get_chat","arguments":{"chat_jid":"` + ChatA + `"}}}`
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// RawSession initializes a session with raw requests and returns its ID (after notifications/initialized).
func (d *Daemon) RawSession(t testing.TB) string {
	t.Helper()
	r := d.Raw(t, Req{Body: Initialize("2025-11-25")})
	id := r.Header.Get(SessionH)
	if r.Status != http.StatusOK || id == "" {
		t.Fatalf("initialize: %d %q", r.Status, r.Body)
	}
	n := d.Raw(t, Req{Session: id, Version: "2025-11-25", Body: `{"jsonrpc":"2.0","method":"notifications/initialized"}`})
	if n.Status != http.StatusAccepted {
		t.Fatalf("initialized: %d %q", n.Status, n.Body)
	}
	return id
}
