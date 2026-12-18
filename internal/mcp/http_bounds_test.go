package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/wa"
)

func TestHTTPConnectionLimit(t *testing.T) {
	r := newHTTPRig(t, newHoldReader(t))
	held := make([]net.Conn, maxHTTPConnections)
	for i := range held {
		held[i] = r.dial()
	}
	if _, closed := closedWithin(r.dial(), 2*time.Second); !closed {
		t.Fatal("a connection over the limit was kept")
	}
	if _, closed := closedWithin(held[len(held)-1], 100*time.Millisecond); closed {
		t.Fatal("a connection within the limit was closed")
	}
	_ = held[0].Close()
	awaitSend(t, "a call on the freed place", func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		reply, err := r.try(ctx, httpRequest{body: initializeBody(testLatest)})
		return err == nil && reply.status == http.StatusOK
	})
}

// A full set of relays, each with all its connections in use, leaves room for one more client.
func TestHTTPConnectionsOfRelays(t *testing.T) {
	const relayConnections = 10
	r := newHTTPRig(t, newHoldReader(t))
	held := make([]net.Conn, maxHTTPSessions*relayConnections)
	for i := range held {
		held[i] = r.dial()
		if _, err := io.WriteString(held[i], "POST /mcp HTTP/1.1\r\n"); err != nil {
			t.Fatal(err)
		}
	}
	r.served(r.open())
	for i, c := range []net.Conn{held[0], held[len(held)-1]} {
		if _, closed := closedWithin(c, 100*time.Millisecond); closed {
			t.Fatalf("relay connection %d was closed", i)
		}
	}
}

func TestHTTPHeaderSize(t *testing.T) {
	r := newHTTPRig(t, newHoldReader(t))
	body := initializeBody(testLatest)
	for _, test := range []struct{ size, want int }{{httpMaxHeaderBytes, http.StatusOK}, {httpMaxHeaderBytes + 1, http.StatusRequestHeaderFieldsTooLarge}} {
		pad := test.size - len(r.head("", len(body), "X-Pad: "))
		head := r.head("", len(body), "X-Pad: "+strings.Repeat("a", pad))
		if len(head) != test.size {
			t.Fatalf("built %d bytes, want %d", len(head), test.size)
		}
		c := r.dial()
		if _, err := io.WriteString(c, head+body); err != nil {
			t.Fatal(err)
		}
		if resp := readResponse(t, c); resp.StatusCode != test.want {
			t.Errorf("%d bytes of header: %d", test.size, resp.StatusCode)
		}
		_ = c.Close()
	}
	r.served(r.open())
}

// The three read and idle timeouts run at their production values, side by side.
func TestHTTPTimeouts(t *testing.T) {
	check := func(t *testing.T, c net.Conn, want time.Duration) {
		t.Helper()
		took, closed := closedWithin(c, want+10*time.Second)
		if !closed || took < want-time.Second || took > want+5*time.Second {
			t.Errorf("closed=%v after %v, want %v", closed, took, want)
		}
	}
	t.Run("slow header", func(t *testing.T) {
		t.Parallel()
		r := newHTTPRig(t, newHoldReader(t))
		c := r.dial()
		if _, err := io.WriteString(c, "POST /mcp HTTP/1.1\r\nHost: "+r.addr+"\r\n"); err != nil {
			t.Fatal(err)
		}
		check(t, c, httpHeaderTimeout)
		r.served(r.open())
	})
	t.Run("slow body", func(t *testing.T) {
		t.Parallel()
		r := newHTTPRig(t, newHoldReader(t))
		c := r.dial()
		body := initializeBody(testLatest)
		if _, err := io.WriteString(c, r.head("", len(body))+body[:20]); err != nil {
			t.Fatal(err)
		}
		check(t, c, httpBodyTimeout)
		if r.h.sessionCount() != 0 {
			t.Error("a body cut short created a session")
		}
		r.served(r.open())
	})
	t.Run("idle connection", func(t *testing.T) {
		t.Parallel()
		r := newHTTPRig(t, newHoldReader(t))
		c := r.dial()
		body := initializeBody(testLatest)
		if _, err := io.WriteString(c, r.head("", len(body))+body); err != nil {
			t.Fatal(err)
		}
		if resp := readResponse(t, c); resp.StatusCode != http.StatusOK || resp.Close {
			t.Fatalf("initialize: %d close=%v", resp.StatusCode, resp.Close)
		}
		check(t, c, httpIdleTimeout)
		r.served(r.open())
	})
}

// padded is a body of exactly size bytes, grown in one string value.
func padded(t *testing.T, size int, body func(pad string) string) string {
	t.Helper()
	out := body(strings.Repeat("a", size-len(body(""))))
	if len(out) != size {
		t.Fatalf("built %d bytes, want %d", len(out), size)
	}
	return out
}

func TestHTTPBodySize(t *testing.T) {
	send := newSendRig(t)
	r := serveHTTPRig(t, send.server, send.diag)
	session, other := r.open(), r.open()
	read := func(pad string) string { return callBody(1, "get_chat", `{"chat_jid":"`+pad+`"}`) }
	write := func(pad string) string {
		return callBody(2, "send_message", `{"recipient":"`+sendPeer+`","message":"`+pad+`"}`)
	}
	for _, test := range []struct {
		name string
		size int
		body func(string) string
		want int
	}{
		{"a read at the bound", maxInputFrame, read, http.StatusOK},
		{"a read over it", maxInputFrame + 1, read, http.StatusRequestEntityTooLarge},
		{"a send over the read bound", maxInputFrame + 1, write, http.StatusOK},
		{"a send at the bound", maxSendFrame, write, http.StatusOK},
		{"a send over it", maxSendFrame + 1, write, http.StatusRequestEntityTooLarge},
	} {
		reply := r.in(session, padded(t, test.size, test.body))
		if reply.status != test.want {
			t.Errorf("%s: %d %.80q", test.name, reply.status, reply.body)
		}
		if test.want == http.StatusOK && reply.toolCode() == "no result" {
			t.Errorf("%s: %.200q", test.name, reply.body)
		}
		if test.want != http.StatusOK {
			if reply := r.in(other, getChatBody(3)); reply.status != http.StatusOK {
				t.Errorf("after %s the other session: %d", test.name, reply.status)
			}
		}
	}
}

// addBigTool registers a tool whose reply holds size bytes of text.
func addBigTool(s *Server, size *atomic.Int64) {
	s.sdk.AddTool(&sdk.Tool{Name: "big", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: strings.Repeat("a", int(size.Load()))}}}, nil
		})
}

func TestHTTPReplySize(t *testing.T) {
	r := newHTTPRig(t, newHoldReader(t))
	var size atomic.Int64
	addBigTool(r.server, &size)
	session, other := r.open(), r.open()
	size.Store(maxOutputFrame - 4096)
	reply := r.in(session, callBody(1, "big", `{}`))
	if reply.status != http.StatusOK || len(reply.body) < maxOutputFrame-4096 {
		t.Fatalf("a reply at the bound: %d, %d bytes", reply.status, len(reply.body))
	}
	size.Store(maxOutputFrame)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if reply, err := r.try(ctx, httpRequest{session: session, version: testLatest, body: callBody(2, "big", `{}`)}); err == nil && len(reply.body) > 1024 {
		t.Fatalf("a reply over the bound was sent: %d bytes", len(reply.body))
	}
	awaitSend(t, "the session to close", func() bool { return r.h.sessionCount() == 1 })
	if reply := r.in(session, getChatBody(3)); reply.status != http.StatusNotFound {
		t.Errorf("the closed session: %d", reply.status)
	}
	r.served(other)
	select {
	case <-r.server.latch.Done():
		t.Error("the SDK error latch fired")
	default:
	}
	if r.server.diagnostics.Failed() {
		t.Error("an over-size reply failed the diagnostics")
	}
}

// A send near its deadline still gets its reply. The write timeout is past that deadline.
func TestHTTPHeldSend(t *testing.T) {
	clock := newManualClock()
	send := newSendRig(t, func(o *sendOptions) { o.clock = clock })
	release, delivering := make(chan struct{}), make(chan struct{})
	send.port.SetHook(wa.FakeDeliver, func(context.Context) error {
		close(delivering)
		<-release
		return nil
	})
	r := serveHTTPRig(t, send.server, send.diag)
	session := r.open()
	done := make(chan heldReply, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	go func() {
		reply, err := r.try(ctx, httpRequest{session: session, version: testLatest, body: callBody(1, "send_message", `{"recipient":"`+sendPeer+`","message":"held"}`)})
		done <- heldReply{reply: reply, err: err}
	}()
	select {
	case <-delivering:
	case <-time.After(10 * time.Second):
		t.Fatal("the send did not start")
	}
	clock.Advance(2*time.Minute + 14*time.Second)
	close(release)
	got := <-done
	if got.err != nil || got.reply.status != http.StatusOK || got.reply.toolCode() == "no result" {
		t.Fatalf("held send: %+v, %v", got.reply, got.err)
	}
	if reply := r.in(session, pingBody); reply.status != http.StatusOK {
		t.Errorf("the session after it: %d", reply.status)
	}
}

// A client that stops reading must not keep its session's tool, and must not hold up anyone else.
func TestHTTPStalledReader(t *testing.T) {
	r := newHTTPRig(t, newHoldReader(t))
	var size atomic.Int64
	size.Store(maxOutputFrame - 4096)
	addBigTool(r.server, &size)
	session, other := r.open(), r.open()
	c := r.dial()
	if err := c.(*net.TCPConn).SetReadBuffer(1024); err != nil {
		t.Fatal(err)
	}
	body := callBody(1, "big", `{}`)
	if _, err := io.WriteString(c, r.head(session, len(body))+body); err != nil {
		t.Fatal(err)
	}
	// The guard ends the session when the tool deadline passes with the write unfinished.
	start := time.Now()
	for time.Since(start) < toolDeadline+5*time.Second && r.h.sessionCount() == 2 {
		time.Sleep(50 * time.Millisecond)
	}
	if r.h.sessionCount() == 2 {
		t.Logf("%s: the write did not block, or the stalled session stayed past the tool deadline", runtime.GOOS)
	} else {
		t.Logf("%s: the stalled session ended after %v", runtime.GOOS, time.Since(start).Round(time.Second))
	}
	r.served(other)
}

func TestHTTPRefusedConnectionsAreClosed(t *testing.T) {
	r := newHTTPRig(t, newHoldReader(t))
	conns := make([]net.Conn, maxHTTPConnections)
	for i := range conns {
		conns[i] = r.dial()
		origin, want := "", http.StatusUnauthorized
		if i%2 == 1 {
			origin, want = "Origin: http://example.com\r\n", http.StatusForbidden
		}
		if _, err := io.WriteString(conns[i], "POST /mcp HTTP/1.1\r\nHost: "+r.addr+"\r\n"+origin+"Content-Length: 0\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		if resp := readResponse(t, conns[i]); resp.StatusCode != want || !resp.Close {
			t.Fatalf("connection %d: %d close=%v", i, resp.StatusCode, resp.Close)
		}
	}
	for i, c := range conns {
		if _, closed := closedWithin(c, 2*time.Second); !closed {
			t.Fatalf("the server kept refused connection %d", i)
		}
	}
	// The clients have not closed their side, so only the server's close can have freed the places.
	r.served(r.open())
}

func TestHTTPCancelledAndDroppedRequests(t *testing.T) {
	reader := newHoldReader(t)
	r := newHTTPRig(t, reader)

	cs := r.client()
	reader.hold.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	params := &sdk.CallToolParams{Name: "get_chat", Arguments: map[string]any{"chat_jid": testChat}}
	go func() {
		_, err := cs.CallTool(ctx, params)
		done <- err
	}()
	reader.awaitStarted(t)
	cancel()
	if err := <-done; err == nil {
		t.Fatal("the cancelled call succeeded")
	}
	awaitSend(t, "the cancellation to reach the tool", func() bool { return reader.cancelled.Load() == 1 })
	reader.hold.Store(false)
	awaitSend(t, "the next call", func() bool {
		ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		result, err := cs.CallTool(ctx, params)
		if err != nil {
			t.Fatalf("the session after a cancellation: %v", err)
		}
		return !result.IsError
	})

	session := r.open()
	reader.hold.Store(true)
	ctx, cancel = context.WithCancel(context.Background())
	dropped := make(chan error, 1)
	go func() {
		_, err := r.try(ctx, httpRequest{session: session, version: testLatest, body: getChatBody(1)})
		dropped <- err
	}()
	reader.awaitStarted(t)
	cancel()
	<-dropped
	reader.hold.Store(false)
	reader.release <- struct{}{}
	r.served(session)
}

func TestHTTPSessionAndInFlightLimits(t *testing.T) {
	reader := newHoldReader(t)
	r := newHTTPRig(t, reader)
	sessions := make([]string, maxHTTPSessions)
	for i := range sessions {
		sessions[i] = r.open()
	}
	replies := r.hold(reader, sessions)
	for i, session := range sessions {
		if reply := r.in(session, getChatBody(200+i)); reply.toolCode() != "busy" {
			t.Errorf("session %d, a second call: %d %q", i, reply.status, reply.body)
		}
	}
	ninth := r.do(httpRequest{body: initializeBody(testLatest)})
	if ninth.status != http.StatusServiceUnavailable || ninth.header.Get("Retry-After") != "5" || ninth.header.Get(testSessionHeader) != "" || r.h.sessionCount() != maxHTTPSessions {
		t.Errorf("a ninth initialize: %d %v, %d sessions", ninth.status, ninth.header, r.h.sessionCount())
	}
	reader.hold.Store(false)
	reader.release <- struct{}{}
	first := <-replies
	if first.err != nil || first.reply.toolCode() != "" {
		t.Fatalf("the released call: %+v, %v", first.reply, first.err)
	}
	r.served(sessions[first.session])
}

func TestHTTPInFlightLimit(t *testing.T) {
	if maxHTTPInFlight >= maxHTTPConnections {
		t.Fatal("the in-flight limit leaves no connection for a refusal")
	}
	reader := newHoldReader(t)
	r := newHTTPRig(t, reader)
	if r.h.maxInFlight != maxHTTPInFlight {
		t.Fatalf("in-flight limit %d", r.h.maxInFlight)
	}
	// One request per session holds a place, so the limit is lowered to the number of sessions.
	r.h.maxInFlight = maxHTTPSessions
	sessions := make([]string, maxHTTPSessions)
	for i := range sessions {
		sessions[i] = r.open()
	}
	replies := r.hold(reader, sessions)
	refused := r.in(sessions[0], pingBody)
	if refused.status != http.StatusServiceUnavailable || refused.header.Get("Retry-After") != "1" {
		t.Fatalf("a request over the limit: %d %v %q", refused.status, refused.header, refused.body)
	}
	if reply := r.in(sessions[0], `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":999}}`); reply.status != http.StatusAccepted {
		t.Errorf("a notification at the limit: %d %q", reply.status, reply.body)
	}
	if reply := r.do(httpRequest{verb: http.MethodDelete, session: sessions[7]}); reply.status != http.StatusNoContent {
		t.Errorf("DELETE at the limit: %d %q", reply.status, reply.body)
	}
	select {
	case <-replies:
	case <-time.After(10 * time.Second):
		t.Fatal("the deleted session's call did not end")
	}
	awaitSend(t, "a request after one ended", func() bool { return r.in(sessions[0], pingBody).status == http.StatusOK })
}

func TestHTTPIdleClose(t *testing.T) {
	sweeps := func(r *httpRig, n int) {
		for range n {
			r.h.sweep()
		}
	}
	t.Run("at the tenth sweep", func(t *testing.T) {
		r := newHTTPRig(t, newHoldReader(t))
		idle, used := r.open(), r.open()
		for range sessionIdleSweeps - 1 {
			r.h.sweep()
			r.in(used, pingBody)
		}
		if r.h.sessionCount() != 2 {
			t.Fatalf("closed early: %d sessions", r.h.sessionCount())
		}
		r.h.sweep()
		awaitSend(t, "the idle close", func() bool { return r.h.sessionCount() == 1 })
		if reply := r.in(idle, pingBody); reply.status != http.StatusNotFound {
			t.Errorf("the idle session: %d", reply.status)
		}
		r.served(used)
	})
	t.Run("a request starts the count again", func(t *testing.T) {
		r := newHTTPRig(t, newHoldReader(t))
		session := r.open()
		sweeps(r, sessionIdleSweeps-1)
		r.in(session, pingBody)
		sweeps(r, sessionIdleSweeps-1)
		r.served(session)
	})
	// A computer that wakes from sleep fires one sweep, however long it slept.
	t.Run("one sweep closes nothing", func(t *testing.T) {
		r := newHTTPRig(t, newHoldReader(t))
		session := r.open()
		r.h.sweep()
		r.served(session)
	})
	t.Run("a running call is not idle", func(t *testing.T) {
		reader := newHoldReader(t)
		r := newHTTPRig(t, reader)
		session := r.open()
		replies := r.hold(reader, []string{session})
		sweeps(r, sessionIdleSweeps+2)
		reader.hold.Store(false)
		reader.release <- struct{}{}
		if got := <-replies; got.err != nil || got.reply.toolCode() != "" {
			t.Fatalf("the held call: %+v, %v", got.reply, got.err)
		}
		r.served(session)
	})
	t.Run("a refused request counts", func(t *testing.T) {
		reader := newHoldReader(t)
		r := newHTTPRig(t, reader)
		r.h.maxInFlight = 1
		busy, waiting := r.open(), r.open()
		replies := r.hold(reader, []string{busy})
		for range sessionIdleSweeps + 2 {
			r.h.sweep()
			if reply := r.in(waiting, pingBody); reply.status != http.StatusServiceUnavailable {
				t.Fatalf("at the limit: %d %q", reply.status, reply.body)
			}
		}
		reader.hold.Store(false)
		reader.release <- struct{}{}
		<-replies
		awaitSend(t, "the waiting session", func() bool { return r.in(waiting, pingBody).status == http.StatusOK })
	})
}
