package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	httpPath      = "/mcp"
	sessionHeader = "Mcp-Session-Id"
	versionHeader = "Mcp-Protocol-Version"
)

// The protocol versions that keep a session. A later one has no handshake, which the guard does not serve.
var httpProtocolVersions = []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"}

// HTTPService serves the server's tools to HTTP clients on a loopback address. Each MCP session gets its own
// admission guard, as a stdio session does, and a request is checked completely before anything of it reaches the
// SDK.
type HTTPService struct {
	server      *Server
	token       []byte
	port        string
	maxInFlight int
	refusals    *refusalCounters

	mu       sync.Mutex
	sessions map[string]*httpSession
	// opening counts the session places taken for sessions that are not in the table yet.
	opening    int
	inFlight   int
	stopping   bool
	httpServer *http.Server
	listener   net.Listener
	// work counts the request handlers and session ends that a stop waits for. It grows only while stopping is false.
	work sync.WaitGroup
	stop chan struct{}
}

type httpSession struct {
	id        string
	transport *sdk.StreamableServerTransport
	session   *ServerSession
	// active counts the requests being served that name the session, and idle the sweeps without any. The
	// service's mu guards both.
	active, idle int
}

// NewHTTPService prepares the service. listen is the address the clients name, and only its port is read.
func NewHTTPService(server *Server, token, listen string) *HTTPService {
	_, port, _ := net.SplitHostPort(listen)
	return &HTTPService{
		server: server, token: []byte(token), port: port, maxInFlight: maxHTTPInFlight,
		refusals: newRefusalCounters(time.Now, server.diagnostics.reportHTTPRefused),
		sessions: map[string]*httpSession{}, stop: make(chan struct{}),
	}
}

// ServeHTTP applies the checks in an order that tells a client without the token nothing but the refusal.
func (h *HTTPService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.enter() {
		w.Header().Set("Connection", "close")
		http.Error(w, "stopping", http.StatusServiceUnavailable)
		return
	}
	defer h.work.Done()
	switch {
	case !h.localRequest(r):
		// A process that may not use the service must not keep a connection slot.
		w.Header().Set("Connection", "close")
		h.refuse(w, refusedHostOrigin, http.StatusForbidden, "forbidden")
	case !h.authorized(r):
		w.Header().Set("Connection", "close")
		w.Header().Set("WWW-Authenticate", "Bearer")
		h.refuse(w, refusedUnauthenticated, http.StatusUnauthorized, "unauthorized")
	case r.URL.EscapedPath() != httpPath:
		h.refuse(w, refusedNotFound, http.StatusNotFound, "not found")
	case r.Method == http.MethodPost:
		h.post(w, r)
	case r.Method == http.MethodDelete:
		h.delete(w, r)
	default:
		w.Header().Set("Allow", "POST, DELETE")
		h.refuse(w, refusedMethod, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPService) enter() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopping {
		return false
	}
	h.work.Add(1)
	return true
}

// refuse ends a request with a fixed text, which repeats nothing the client sent.
func (h *HTTPService) refuse(w http.ResponseWriter, reason refusalReason, status int, text string) {
	h.refusals.add(reason)
	http.Error(w, text, status)
}

// localRequest refuses what a web page could send: a request that carries an Origin, and one that reached the
// loopback address under another name.
func (h *HTTPService) localRequest(r *http.Request) bool {
	if _, ok := r.Header["Origin"]; ok {
		return false
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || port != h.port {
		return false
	}
	bracketed := strings.HasPrefix(r.Host, "[")
	if strings.EqualFold(host, "localhost") {
		return !bracketed
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Zone() == "" && !addr.Is4In6() && addr.IsLoopback() && addr.Is6() == bracketed
}

func (h *HTTPService) authorized(r *http.Request) bool {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	scheme, value, ok := strings.Cut(values[0], " ")
	return ok && strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare([]byte(value), h.token) == 1
}

// postHeaders returns the status that refuses the headers of a POST, or zero.
func postHeaders(header http.Header) int {
	if mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		return http.StatusUnsupportedMediaType
	}
	var single, stream bool
	for _, value := range header.Values("Accept") {
		for part := range strings.SplitSeq(value, ",") {
			mediaType, _, _ := strings.Cut(part, ";")
			switch strings.ToLower(strings.TrimSpace(mediaType)) {
			case "application/json":
				single = true
			case "text/event-stream":
				stream = true
			}
		}
	}
	// A reply is never redelivered, so there is no stream to resume.
	if !single || !stream || len(header.Values("Last-Event-ID")) > 0 {
		return http.StatusBadRequest
	}
	if versions := header.Values(versionHeader); len(versions) > 1 ||
		len(versions) == 1 && !slices.Contains(httpProtocolVersions, versions[0]) {
		return http.StatusBadRequest
	}
	return 0
}

// readMessage reads the one message of a POST within the bounds of a stdio frame. The status is zero when the
// message is accepted.
func readMessage(w http.ResponseWriter, r *http.Request) ([]byte, *jsonrpc.Request, int) {
	deadline := http.NewResponseController(w)
	// Without the deadline a slow body would hold the handler for as long as the client likes. A writer that has no
	// deadlines is one of a test.
	_ = deadline.SetReadDeadline(time.Now().Add(httpBodyTimeout))
	body, err := io.ReadAll(io.LimitReader(r.Body, maxSendFrame+1))
	if err != nil {
		w.Header().Set("Connection", "close")
		return nil, nil, http.StatusBadRequest
	}
	if len(body) > maxSendFrame {
		// The rest is not waited for, so the deadline stays.
		return nil, nil, http.StatusRequestEntityTooLarge
	}
	_ = deadline.SetReadDeadline(time.Time{})
	method, params, err := validateMessage(body)
	if err != nil {
		return nil, nil, http.StatusBadRequest
	}
	if len(body) > maxInputFrame && !callsSendTool(method, params) {
		return nil, nil, http.StatusRequestEntityTooLarge
	}
	message, err := jsonrpc.DecodeMessage(body)
	request, ok := message.(*jsonrpc.Request)
	if err != nil || !ok {
		return nil, nil, http.StatusBadRequest
	}
	return body, request, 0
}

// sessionID is the session a request names, and empty for none. ok is false for more than one.
func sessionID(header http.Header) (id string, ok bool) {
	switch values := header.Values(sessionHeader); len(values) {
	case 0:
		return "", true
	case 1:
		return values[0], true
	default:
		return "", false
	}
}

func (h *HTTPService) post(w http.ResponseWriter, r *http.Request) {
	switch postHeaders(r.Header) {
	case 0:
	case http.StatusUnsupportedMediaType:
		h.refuse(w, refusedMethod, http.StatusUnsupportedMediaType, "unsupported media type")
		return
	default:
		h.refuse(w, refusedMethod, http.StatusBadRequest, "bad request")
		return
	}
	body, message, status := readMessage(w, r)
	switch status {
	case 0:
	case http.StatusRequestEntityTooLarge:
		h.refuse(w, refusedBody, status, "request too large")
		return
	default:
		h.refuse(w, refusedBody, status, "bad request")
		return
	}
	id, ok := sessionID(r.Header)
	initialize := message.Method == "initialize"
	// Only an initialize request opens a session, and no session is initialized twice.
	if !ok || (id == "") != initialize || (initialize && !message.IsCall()) {
		h.refuse(w, refusedSession, http.StatusBadRequest, "bad request")
		return
	}
	call := message.IsCall()
	var s *httpSession
	if initialize {
		if s = h.open(w); s == nil {
			return
		}
	} else if s = h.admit(w, id, call); s == nil {
		return
	}
	defer h.release(s, call)
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	reply := &sdkReply{ResponseWriter: w}
	s.transport.ServeHTTP(reply, r)
	if reply.refused != 0 {
		if reply.refused == http.StatusNotFound {
			h.refusals.add(refusedSession)
		} else {
			h.refusals.add(refusedBody)
		}
	}
	if initialize && w.Header().Get(sessionHeader) == "" {
		// The client never learned of the session, so nothing else would end it before the idle close.
		h.end(s)
	}
}

// admit takes a request into an open session, or refuses it and returns nil.
func (h *HTTPService) admit(w http.ResponseWriter, id string, call bool) *httpSession {
	h.mu.Lock()
	s := h.sessions[id]
	full := false
	if s != nil {
		// A client that is told to come back later is not an idle one.
		s.idle = 0
		if full = call && h.inFlight >= h.maxInFlight; !full {
			s.active++
			if call {
				h.inFlight++
			}
		}
	}
	h.mu.Unlock()
	switch {
	case s == nil:
		h.refuse(w, refusedSession, http.StatusNotFound, "session not found")
		return nil
	case full:
		h.refuseBusy(w)
		return nil
	}
	return s
}

func (h *HTTPService) refuseBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	h.refuse(w, refusedCapacity, http.StatusServiceUnavailable, "busy")
}

// open makes the session of an initialize request, which is already counted as in flight, or refuses it and
// returns nil.
func (h *HTTPService) open(w http.ResponseWriter) *httpSession {
	h.mu.Lock()
	noPlace := len(h.sessions)+h.opening >= maxHTTPSessions
	full := !noPlace && h.inFlight >= h.maxInFlight
	if !noPlace && !full {
		h.opening++
		h.inFlight++
	}
	h.mu.Unlock()
	switch {
	case noPlace:
		w.Header().Set("Retry-After", "5")
		h.refuse(w, refusedSession, http.StatusServiceUnavailable, "too many sessions")
		return nil
	case full:
		h.refuseBusy(w)
		return nil
	}

	s := &httpSession{transport: &sdk.StreamableServerTransport{SessionID: rand.Text()}, active: 1}
	s.id = s.transport.SessionID
	// The session outlives the request that opens it.
	session, err := h.server.Connect(context.Background(), replyBound{s.transport})

	h.mu.Lock()
	h.opening--
	if err != nil || h.stopping {
		h.inFlight--
		h.mu.Unlock()
		if err == nil {
			_ = session.Close()
		}
		http.Error(w, "no session", http.StatusServiceUnavailable)
		return nil
	}
	s.session = session
	h.sessions[s.id] = s
	h.work.Add(1)
	h.mu.Unlock()
	h.server.diagnostics.reportHTTPSession(true)
	go func() {
		defer h.work.Done()
		// The guard also ends a session on its own, after a protocol violation or a failed write.
		<-session.Stopped()
		h.remove(s)
		_ = session.Wait()
	}()
	return s
}

func (h *HTTPService) release(s *httpSession, call bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s.active--
	if call {
		h.inFlight--
	}
}

// remove forgets the session, so that its ID is unknown from now on.
func (h *HTTPService) remove(s *httpSession) {
	h.mu.Lock()
	found := h.sessions[s.id] == s
	if found {
		delete(h.sessions, s.id)
	}
	h.mu.Unlock()
	if found {
		h.server.diagnostics.reportHTTPSession(false)
	}
}

// end closes a session and cancels its running calls, without waiting for them.
func (h *HTTPService) end(s *httpSession) {
	h.remove(s)
	s.session.end()
}

func (h *HTTPService) delete(w http.ResponseWriter, r *http.Request) {
	id, ok := sessionID(r.Header)
	if !ok || id == "" {
		h.refuse(w, refusedSession, http.StatusBadRequest, "bad request")
		return
	}
	h.mu.Lock()
	s := h.sessions[id]
	h.mu.Unlock()
	if s == nil {
		h.refuse(w, refusedSession, http.StatusNotFound, "session not found")
		return
	}
	h.end(s)
	w.WriteHeader(http.StatusNoContent)
}

func (h *HTTPService) sessionCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sessions)
}

// sweep is one minute's look for idle sessions.
func (h *HTTPService) sweep() {
	h.mu.Lock()
	var idle []*httpSession
	for _, s := range h.sessions {
		if s.active > 0 {
			s.idle = 0
			continue
		}
		if s.idle++; s.idle >= sessionIdleSweeps {
			idle = append(idle, s)
		}
	}
	h.mu.Unlock()
	for _, s := range idle {
		h.end(s)
	}
	h.refusals.flush()
}

// sdkReply replaces the text of a refusal by the SDK transport, which can repeat what the client sent.
type sdkReply struct {
	http.ResponseWriter
	// refused is the status of the refusal, and zero for a reply.
	refused int
}

func (w *sdkReply) WriteHeader(status int) {
	if status < http.StatusBadRequest {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.refused = status
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Del("Content-Length")
	w.ResponseWriter.WriteHeader(status)
	_, _ = io.WriteString(w.ResponseWriter, "request refused\n")
}

func (w *sdkReply) Write(p []byte) (int, error) {
	if w.refused != 0 {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// Unwrap lets the SDK flush the event stream.
func (w *sdkReply) Unwrap() http.ResponseWriter { return w.ResponseWriter }
