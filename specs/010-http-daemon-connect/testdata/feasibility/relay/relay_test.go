package relay_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	h "github.com/tiger-seo/whatsapp-mcp/specs/010-http-daemon-connect/testdata/feasibility/harness"
	"github.com/tiger-seo/whatsapp-mcp/specs/010-http-daemon-connect/testdata/feasibility/relay"
)

// pipeSession runs the relay over pipes, as a stdio client would.
type pipeSession struct {
	t     *testing.T
	in    *io.PipeWriter
	lines chan string
	done  chan error
	out   *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func start(t *testing.T, o relay.Options) *pipeSession {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &pipeSession{t: t, in: inW, lines: make(chan string, 64), done: make(chan error, 1), out: &syncBuffer{}}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	go func() {
		err := relay.Run(ctx, inR, io.MultiWriter(outW, s.out), o)
		_ = outW.Close()
		s.done <- err
	}()
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for sc.Scan() {
			s.lines <- sc.Text()
		}
		close(s.lines)
	}()
	t.Cleanup(func() { _ = inW.Close() })
	return s
}

func (s *pipeSession) send(line string) {
	s.t.Helper()
	if _, err := io.WriteString(s.in, line+"\n"); err != nil {
		s.t.Fatalf("send: %v", err)
	}
}

func (s *pipeSession) recv() string {
	s.t.Helper()
	select {
	case l, ok := <-s.lines:
		if !ok {
			s.t.Fatal("relay output closed")
		}
		return l
	case <-time.After(10 * time.Second):
		s.t.Fatal("no output from the relay")
	}
	return ""
}

func (s *pipeSession) finish() error {
	s.t.Helper()
	_ = s.in.Close()
	select {
	case err := <-s.done:
		return err
	case <-time.After(10 * time.Second):
		s.t.Fatal("the relay did not end")
	}
	return nil
}

const initialized = `{"jsonrpc":"2.0","method":"notifications/initialized"}`

func opts(d *h.Daemon) relay.Options {
	return relay.Options{Endpoint: d.URL, Token: d.Token, BodyCap: true, EventCap: true, EndOnTerminated: true}
}

func TestRelayPassesEveryMessageAndDeletesOnEOF(t *testing.T) {
	d := h.Start(t, h.ProductionLimits())
	s := start(t, opts(d))
	s.send(h.Initialize("2025-11-25"))
	init := s.recv()
	s.send(initialized)
	s.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	list := s.recv()
	s.send(h.ToolCall(3))
	call := s.recv()
	t.Logf("initialize reply: %.120s", init)
	if !strings.Contains(init, `"protocolVersion":"2025-11-25"`) || !strings.Contains(list, `"get_chat"`) || !strings.Contains(call, `"Synthetic chat"`) {
		t.Errorf("replies: %q %q %q", init, list, call)
	}
	// The same call through the SDK client directly gives the same result.
	direct, err := h.GetChat(t.Context(), d.Connect(t))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(direct.StructuredContent)
	var got struct {
		ID     int `json:"id"`
		Result struct {
			Structured json.RawMessage `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(call), &got); err != nil || got.ID != 3 {
		t.Fatalf("call reply %q: %v", call, err)
	}
	var a, b any
	_ = json.Unmarshal(got.Result.Structured, &a)
	_ = json.Unmarshal(want, &b)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("relay result %s, direct result %s", got.Result.Structured, want)
	}
	if n := d.SessionCount(); n != 2 { // the relay's and the direct client's
		t.Errorf("sessions = %d", n)
	}
	if err := s.finish(); err != nil {
		t.Errorf("relay ended with %v on stdin EOF", err)
	}
	h.Await(t, "DELETE of the relay's session", func() bool { return d.SessionCount() == 1 })
	if d.LatchFired() {
		t.Error("SDK error latch fired")
	}
}

// What a stdio client that opens with server/discover gets through the relay.
func TestServerDiscoverFirst(t *testing.T) {
	discover := `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"probe","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`
	for _, cont := range []bool{false, true} {
		d := h.Start(t, h.ProductionLimits())
		o := opts(d)
		o.ContinueOnWriteError = cont
		s := start(t, o)
		s.send(discover)
		if cont {
			t.Logf("continue-on-error: the client gets %s", s.recv())
			s.send(strings.Replace(h.Initialize("2025-11-25"), `"id":1`, `"id":2`, 1))
			reply := s.recv()
			t.Logf("continue-on-error: initialize after discover: %.100s", reply)
			if !strings.Contains(reply, `"protocolVersion"`) {
				t.Errorf("no initialize reply after the refused discover: %s", reply)
			}
			if err := s.finish(); err != nil {
				t.Errorf("ended with %v", err)
			}
		} else {
			select {
			case err := <-s.done:
				t.Logf("default: the relay ends on server/discover: %v", err)
				if err == nil {
					t.Error("expected the relay to end with a reason")
				}
			case <-time.After(5 * time.Second):
				t.Error("the relay neither answered nor ended")
			}
		}
		t.Logf("cont=%v stdout %q", cont, s.out.String())
	}
}

func TestRedirectIsRefused(t *testing.T) {
	var hits atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer target.Close()
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/mcp", http.StatusTemporaryRedirect)
	}))
	defer stub.Close()
	s := start(t, relay.Options{Endpoint: stub.URL + "/mcp", Token: "wamcp_secret_token_value", BodyCap: true, EventCap: true})
	s.send(h.Initialize("2025-11-25"))
	err := <-s.done
	t.Logf("redirect: %v; stdout %q", err, s.out.String())
	if err == nil || hits.Load() != 0 {
		t.Errorf("err %v, redirect target hit %d times", err, hits.Load())
	}
	if err != nil && strings.Contains(err.Error(), "secret_token") {
		t.Error("the reason contains the token")
	}
	if s.out.String() != "" {
		t.Error("stdout is not empty")
	}
}

// An over-size reply: which of the body wrapper and the SDK's MaxEventSize stops it.
func TestOverSizeResponse(t *testing.T) {
	pad := strings.Repeat("a", 9<<20)
	for _, mode := range []string{"sse", "json"} {
		stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body := `{"jsonrpc":"2.0","id":1,"result":{"pad":"` + pad + `"}}`
			if mode == "sse" {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Mcp-Session-Id", "s1")
				_, _ = io.WriteString(w, "event: message\ndata: "+body+"\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "s1")
			_, _ = io.WriteString(w, body)
		}))
		for _, cfg := range []struct {
			name            string
			bodyCap, evtCap bool
		}{{"body cap and event cap", true, true}, {"body cap only", true, false}, {"event cap only", false, true}, {"neither", false, false}} {
			s := start(t, relay.Options{Endpoint: stub.URL + "/mcp", Token: "tok", BodyCap: cfg.bodyCap, EventCap: cfg.evtCap})
			s.send(h.Initialize("2025-11-25"))
			var outcome string
			select {
			case err := <-s.done:
				outcome = fmt.Sprintf("relay ended: %.140v", err)
			case l := <-s.lines:
				outcome = fmt.Sprintf("a %d-byte line reached stdout: %.90s", len(l), l)
				if cfg.bodyCap && cfg.evtCap && len(l) > relay.MaxResponse {
					t.Errorf("%s/%s: an over-size message reached stdout", mode, cfg.name)
				}
			case <-time.After(10 * time.Second):
				outcome = "no result in 10 s"
			}
			t.Logf("%-4s response, %-22s -> %s (stdout bytes %d)", mode, cfg.name, outcome, len(s.out.String()))
		}
		stub.Close()
	}
}

// fakeConn is a pipe whose peer address is not loopback, with a counter of the bytes written to it.
type fakeConn struct {
	net.Conn
	addr net.Addr
}

func (f fakeConn) RemoteAddr() net.Addr { return f.addr }

func TestNonLoopbackPeerIsRefusedBeforeAnythingIsSent(t *testing.T) {
	var sent atomic.Int64
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			n, _ := io.Copy(io.Discard, b)
			sent.Add(n)
		}()
		return fakeConn{Conn: a, addr: &net.TCPAddr{IP: net.ParseIP("192.0.2.7"), Port: 8000}}, nil
	}
	s := start(t, relay.Options{Endpoint: "http://localhost:8000/mcp", Token: "wamcp_secret_token_value", Dial: dial, BodyCap: true, EventCap: true})
	s.send(h.Initialize("2025-11-25"))
	err := <-s.done
	time.Sleep(100 * time.Millisecond)
	t.Logf("non-loopback peer: %v; bytes sent to it %d; stdout %q", err, sent.Load(), s.out.String())
	if err == nil || sent.Load() != 0 {
		t.Errorf("err %v, bytes sent %d", err, sent.Load())
	}
	if err != nil && strings.Contains(err.Error(), "secret_token") {
		t.Error("the reason contains the token")
	}
}

func TestDaemonStoppedMidCallKeepsStdoutProtocolOnly(t *testing.T) {
	d := h.Start(t, h.ProductionLimits())
	s := start(t, opts(d))
	s.send(h.Initialize("2025-11-25"))
	_ = s.recv()
	s.send(initialized)
	d.Reader.Hold.Store(true)
	d.Reader.IgnoreCancel.Store(false)
	s.send(h.ToolCall(5))
	<-d.Reader.Started
	stopped := d.Stop(5 * time.Second)
	var err error
	select {
	case err = <-s.done:
		t.Logf("daemon stopped mid-call (clean stop %v): relay ended on its own with %v", stopped, err)
	case <-time.After(5 * time.Second):
		t.Error("the relay did not end by itself")
		t.Logf("the relay did not end by itself within 2 s; stdout so far %q", s.out.String())
		// The stdio client's next request finds the daemon gone.
		s.send(`{"jsonrpc":"2.0","id":6,"method":"tools/list"}`)
		select {
		case err = <-s.done:
			t.Logf("after the next request the relay ended with %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("the relay did not end after the daemon stopped and a further request")
		}
	}
	if err == nil {
		t.Error("the relay ended without a reason")
	} else if strings.Contains(err.Error(), d.Token) {
		t.Error("the reason contains the token")
	}
	for _, line := range strings.Split(strings.TrimSpace(s.out.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil || m["jsonrpc"] != "2.0" {
			t.Errorf("stdout carries a line that is not JSON-RPC: %q", line)
		}
	}
	t.Logf("stdout after the stop: %q", s.out.String())
}

func TestUnreachableDaemonAndRefusedToken(t *testing.T) {
	d := h.Start(t, h.ProductionLimits())
	o := opts(d)
	o.Token = "wamcp_wrong_token_value"
	s := start(t, o)
	s.send(h.Initialize("2025-11-25"))
	err := <-s.done
	t.Logf("wrong token: %v; stdout %q", err, s.out.String())
	if err == nil || s.out.String() != "" || strings.Contains(err.Error(), "wrong_token") {
		t.Errorf("err %v stdout %q", err, s.out.String())
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	_ = ln.Close()
	s = start(t, relay.Options{Endpoint: "http://" + addr + "/mcp", Token: "tok", BodyCap: true, EventCap: true})
	s.send(h.Initialize("2025-11-25"))
	err = <-s.done
	t.Logf("unreachable: %v; stdout %q", err, s.out.String())
	if err == nil || s.out.String() != "" {
		t.Errorf("err %v stdout %q", err, s.out.String())
	}
}

// A real SDK client on the stdio side of the relay, as a desktop assistant would be: the whole conversation works
// when the relay answers server/discover itself, and the client's close ends the relay with a DELETE.
func TestSDKClientOverTheRelay(t *testing.T) {
	d := h.Start(t, h.ProductionLimits())
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	o := opts(d)
	o.LocalDiscover = true
	done := make(chan error, 1)
	go func() { err := relay.Run(t.Context(), inR, outW, o); _ = outW.Close(); done <- err }()
	client := sdk.NewClient(&sdk.Implementation{Name: "desktop", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cs, err := client.Connect(ctx, &sdk.IOTransport{Reader: outR, Writer: inW}, nil)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Logf("negotiated %s", cs.InitializeResult().ProtocolVersion)
	list, err := cs.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 5 {
		t.Fatalf("tools/list: %+v, %v", list, err)
	}
	if res, err := h.GetChat(ctx, cs); err != nil || res.IsError {
		t.Fatalf("tools/call: %+v, %v", res, err)
	}
	if d.SessionCount() != 1 {
		t.Errorf("sessions = %d", d.SessionCount())
	}
	_ = cs.Close()
	_ = inW.Close()
	select {
	case err := <-done:
		t.Logf("relay ended with %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the relay did not end")
	}
	h.Await(t, "DELETE", func() bool { return d.SessionCount() == 0 })
	if d.LatchFired() {
		t.Error("SDK error latch fired")
	}
}

// While a call runs, the relay keeps reading stdin: a cancellation reaches the daemon, a second call gets busy,
// a ping is answered, and stdin EOF sends DELETE without waiting for the call.
func heldRelay(t *testing.T, lim h.Limits) (*h.Daemon, *pipeSession) {
	t.Helper()
	d := h.Start(t, lim)
	s := start(t, opts(d))
	s.send(h.Initialize("2025-11-25"))
	_ = s.recv()
	s.send(initialized)
	d.Reader.Hold.Store(true)
	s.send(h.ToolCall(5))
	<-d.Reader.Started
	return d, s
}

func TestCancellationDuringAHeldCallReachesTheDaemon(t *testing.T) {
	d, s := heldRelay(t, h.ProductionLimits())
	s.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":5}}`)
	h.Await(t, "the handler to be cancelled", func() bool { return d.Reader.Cancelled.Load() == 1 })
	_ = s.finish()
}

func TestSecondCallAndPingDuringAHeldCall(t *testing.T) {
	d, s := heldRelay(t, h.ProductionLimits())
	s.send(h.ToolCall(6))
	busy := s.recv()
	s.send(`{"jsonrpc":"2.0","id":7,"method":"ping"}`)
	ping := s.recv()
	t.Logf("second call: %.160s", busy)
	t.Logf("ping: %s", ping)
	if !strings.Contains(busy, `"id":6`) || !strings.Contains(busy, `busy`) || !strings.Contains(ping, `"id":7`) || strings.Contains(ping, `"error"`) {
		t.Errorf("replies %q %q", busy, ping)
	}
	if d.Reader.Calls.Load() != 1 {
		t.Errorf("handlers started = %d", d.Reader.Calls.Load())
	}
	d.Reader.Release <- struct{}{}
	_ = s.recv()
	_ = s.finish()
}

func TestEOFDuringAHeldCallDeletesPromptly(t *testing.T) {
	d, s := heldRelay(t, h.ProductionLimits())
	begin := time.Now()
	_ = s.in.Close()
	select {
	case err := <-s.done:
		t.Logf("relay ended with %v after %s", err, time.Since(begin).Round(time.Millisecond))
	case <-time.After(5 * time.Second):
		t.Fatal("the relay did not end on stdin EOF during a call")
	}
	h.Await(t, "DELETE", func() bool { return d.SessionCount() == 0 })
	h.Await(t, "the handler to be cancelled", func() bool { return d.Reader.Cancelled.Load() == 1 })
}

// A 503 from the daemon's in-flight limit is a retryable answer for that request; the relay keeps going.
func TestTransient503IsARetryableErrorNotTheEndOfTheRelay(t *testing.T) {
	lim := h.ProductionLimits()
	lim.InFlight = 1
	d, s := heldRelay(t, lim)
	s.send(`{"jsonrpc":"2.0","id":8,"method":"tools/list"}`)
	reply := s.recv()
	t.Logf("request over the in-flight limit: %s", reply)
	if !strings.Contains(reply, `"id":8`) || !strings.Contains(reply, `-32001`) {
		t.Errorf("reply %q", reply)
	}
	d.Reader.Release <- struct{}{}
	_ = s.recv()
	s.send(`{"jsonrpc":"2.0","id":9,"method":"tools/list"}`)
	if r := s.recv(); !strings.Contains(r, `"get_chat"`) {
		t.Errorf("request after the call ended: %q", r)
	}
	select {
	case err := <-s.done:
		t.Errorf("the relay ended: %v", err)
	default:
	}
	_ = s.finish()
}
