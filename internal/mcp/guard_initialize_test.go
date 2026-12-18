package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	goodInitialize = `{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}`
	versionKey     = `"io.modelcontextprotocol/protocolVersion":"2026-07-28"`
)

// completeInitialize takes a fresh guard through initialize and its reply, over a connection of its own, so that
// the test's requests are served, the test's connection sees neither message and no request credit is held.
func completeInitialize(t *testing.T, c sdk.Connection) {
	t.Helper()
	g := c.(*guardedConnection)
	inner := g.inner
	g.inner = &scriptedConnection{input: []jsonrpc.Message{wire(t, `{"jsonrpc":"2.0","id":"preamble","method":"initialize","params":`+goodInitialize+`}`)}}
	m, err := g.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Write(context.Background(), &jsonrpc.Response{ID: m.(*jsonrpc.Request).ID, Result: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	// The guard's reader is idle until the next Read asks for a message.
	g.inner = inner
}

// literalSession drives one server session with messages written as text, over the framed stdio transport or
// the in-memory one.
type literalSession struct {
	t       *testing.T
	session *ServerSession
	latch   *SDKErrorLatch
	log     *diagnosticWriter
	send    func(string)
	receive func() string
	next    int
}

func newLiteralSession(t *testing.T, kind string) *literalSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	p := &literalSession{t: t, latch: NewSDKErrorLatch(), log: &diagnosticWriter{}}
	d := NewDiagnostics(p.log, slog.LevelError)
	t.Cleanup(func() { d.Finish() })
	server := NewServer(p.latch, d)
	var transport sdk.Transport
	if kind == "memory" {
		st, ct := sdk.NewInMemoryTransports()
		transport = st
		c, err := ct.Connect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		p.send = func(line string) {
			if err := c.Write(ctx, wire(t, line)); err != nil {
				t.Fatal(err)
			}
		}
		p.receive = func() string {
			msg, err := c.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			b, err := jsonrpc.EncodeMessage(msg)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
	} else {
		input, send := io.Pipe()
		output, receive := io.Pipe()
		t.Cleanup(func() { _ = send.Close(); _ = output.Close() })
		transport = newFramedTransport(input, receive)
		// A pipe read cannot be cancelled, so a reader goroutine lets a missing reply fail instead of hanging.
		lines := make(chan string)
		go func() {
			reader := bufio.NewReader(output)
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					close(lines)
					return
				}
				select {
				case lines <- line:
				case <-ctx.Done():
					return
				}
			}
		}()
		p.send = func(line string) {
			if _, err := io.WriteString(send, line+"\n"); err != nil {
				t.Fatal(err)
			}
		}
		p.receive = func() string {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatal("the session ended without a reply")
				}
				return line
			case <-ctx.Done():
				t.Fatal("no reply")
				return ""
			}
		}
	}
	ss, err := server.Connect(ctx, transport)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	p.session = ss
	return p
}

// call sends a request and returns the error code and message of its reply, or zero for a result.
func (p *literalSession) call(method, params string) (int64, string) {
	p.t.Helper()
	p.next++
	line := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q}`, p.next, method)
	if params != "" {
		line = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, p.next, method, params)
	}
	p.send(line)
	var reply struct {
		ID    int `json:"id"`
		Error *struct {
			Code    int64  `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(p.receive()), &reply); err != nil || reply.ID != p.next {
		p.t.Fatalf("%s: unexpected reply %+v, %v", method, reply, err)
	}
	if reply.Error == nil {
		return 0, ""
	}
	return reply.Error.Code, reply.Error.Message
}

func (p *literalSession) want(method, params string, code int64, message string) {
	p.t.Helper()
	if gotCode, gotMessage := p.call(method, params); gotCode != code || (code != 0 && gotMessage != message) {
		p.t.Errorf("%s %s: reply %d %q, want %d %q", method, params, gotCode, gotMessage, code, message)
	}
}

func (p *literalSession) wantQuietLatch() {
	p.t.Helper()
	select {
	case <-p.latch.Done():
		p.t.Error("the SDK reported an internal error")
	default:
	}
}

func bothTransports(t *testing.T, run func(t *testing.T, kind string)) {
	for _, kind := range []string{"memory", "framed"} {
		t.Run(kind, func(t *testing.T) { run(t, kind) })
	}
}

var refusedInitializations = map[string]string{
	"no clientInfo":            `{"protocolVersion":"2025-11-25","capabilities":{}}`,
	"array params":             `[]`,
	"numeric protocol version": `{"protocolVersion":20251125,"capabilities":{},"clientInfo":{"name":"test","version":"1"}}`,
}

func TestGuardServesNothingBeforeInitialize(t *testing.T) {
	bothTransports(t, func(t *testing.T, kind string) {
		for name, params := range refusedInitializations {
			t.Run(name, func(t *testing.T) {
				p := newLiteralSession(t, kind)
				p.want("tools/list", "", -32600, "invalid request")
				p.want("initialize", params, -32602, "invalid parameters")
				p.want("tools/list", "", -32600, "invalid request")
				p.want("tools/call", `{"name":"list_chats","arguments":{}}`, -32600, "invalid request")
				p.want("logging/setLevel", `{"level":"info"}`, -32600, "invalid request")
				p.want("ping", "", 0, "")
				p.want("initialize", goodInitialize, 0, "")
				p.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
				p.want("tools/list", "", 0, "")
				p.wantQuietLatch()
			})
		}
	})
}

func TestGuardInitializedNotificationAfterRefusalCloses(t *testing.T) {
	bothTransports(t, func(t *testing.T, kind string) {
		p := newLiteralSession(t, kind)
		p.want("initialize", refusedInitializations["no clientInfo"], -32602, "invalid parameters")
		p.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		select {
		case <-p.session.Stopped():
		case <-time.After(5 * time.Second):
			t.Error("the session stayed open")
		}
		p.wantQuietLatch()
	})
}

func TestGuardRefusesTheOtherProtocol(t *testing.T) {
	bothTransports(t, func(t *testing.T, kind string) {
		p := newLiteralSession(t, kind)
		refusals := func() {
			t.Helper()
			p.want("server/discover", "", -32601, "method not found")
			p.want("server/discover", `{"_meta":{`+versionKey+`}}`, -32601, "method not found")
			p.want("ping", `{"_meta":{`+versionKey+`}}`, -32602, "invalid parameters")
			p.want("initialize", `{"_meta":{`+versionKey+`},`+goodInitialize[1:], -32602, "invalid parameters")
			p.want("tools/list", `{"_meta":{`+versionKey+`}}`, -32602, "invalid parameters")
			p.want("logging/setLevel", `{"level":"info","_meta":{`+versionKey+`}}`, -32602, "invalid parameters")
			p.want("tools/call", `{"name":"list_chats","_meta":{`+versionKey+`}}`, -32602, "invalid parameters")
			p.want("ping", `{"_meta":{"io.modelcontextprotocol/protocolVersion":null}}`, -32602, "invalid parameters")
			p.want("ping", `{"_m\u0065ta":{`+versionKey+`}}`, -32602, "invalid parameters")
		}
		refusals()
		p.want("initialize", goodInitialize, 0, "")
		p.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		refusals()
		// Only the exact names count: these are other members, which the SDK does not read either.
		p.want("ping", `{"_META":{`+versionKey+`}}`, 0, "")
		p.want("ping", `{"_meta":{"IO.modelcontextprotocol/protocolversion":"2026-07-28"}}`, 0, "")
		p.want("tools/list", "", 0, "")
		p.wantQuietLatch()
	})
}

func TestGuardReadsEveryMetaMember(t *testing.T) {
	// The framed transport closes a session on a repeated member, so only the in-memory one can carry it.
	for _, params := range []string{
		`{"_meta":{},"_meta":{` + versionKey + `}}`,
		`{"_meta":{` + versionKey + `},"_meta":{}}`,
		`{"_meta":{"a":1},"level":"info","_meta":{"a":1,` + versionKey + `}}`,
	} {
		p := newLiteralSession(t, "memory")
		p.want("initialize", goodInitialize, 0, "")
		p.want("logging/setLevel", params, -32602, "invalid parameters")
		p.wantQuietLatch()
	}
}

func TestGuardRecordsNothingForDiscover(t *testing.T) {
	bothTransports(t, func(t *testing.T, kind string) {
		p := newLiteralSession(t, kind)
		p.want("server/discover", "", -32601, "method not found")
		p.want("server/discover", `[]`, -32601, "method not found")
		// A refusal that is recorded, to know that the log has been written.
		p.want("tools/list", "", -32600, "invalid request")
		awaitDiagnostic(t, func() bool { return strings.Contains(p.log.String(), "event=denied") })
		if n := strings.Count(p.log.String(), "event=denied"); n != 1 {
			t.Errorf("%d denials recorded, want only the one for tools/list: %s", n, p.log.String())
		}
	})
}

func TestGuardDefaultClientUsesInitialize(t *testing.T) {
	bothTransports(t, func(t *testing.T, kind string) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		latch, w := NewSDKErrorLatch(), &diagnosticWriter{}
		d := NewDiagnostics(w, slog.LevelError)
		defer d.Finish()
		var st, ct sdk.Transport
		if kind == "memory" {
			st, ct = sdk.NewInMemoryTransports()
		} else {
			sr, cw := io.Pipe()
			cr, sw := io.Pipe()
			defer sr.Close()
			defer sw.Close()
			st, ct = newFramedTransport(sr, sw), &sdk.IOTransport{Reader: cr, Writer: cw}
		}
		ss, err := NewServer(latch, d).Connect(ctx, st)
		if err != nil {
			t.Fatal(err)
		}
		defer ss.Close()
		client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		if got := client.InitializeResult().ProtocolVersion; got != "2025-11-25" {
			t.Errorf("negotiated %s", got)
		}
		if _, err := client.ListTools(ctx, nil); err != nil {
			t.Fatal(err)
		}
		select {
		case <-latch.Done():
			t.Error("the SDK reported an internal error")
		default:
		}
		if strings.Contains(w.String(), "event=denied") {
			t.Errorf("a default client caused a denial record: %s", w.String())
		}
	})
}
