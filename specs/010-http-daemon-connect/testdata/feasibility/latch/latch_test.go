// Package latch_test is probe F5: which client inputs reach the SDK server logger at error level through the HTTP
// transport. That logger is the SDK error latch, which stops the whole process. Scratch harness.
package latch_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/mcp"
	h "github.com/tiger-seo/whatsapp-mcp/specs/010-http-daemon-connect/testdata/feasibility/harness"
)

const v = "2025-11-25"

type send func(t *testing.T, d *h.Daemon, id string)

func post(body string) send {
	return func(t *testing.T, d *h.Daemon, id string) {
		d.Raw(t, h.Req{Session: id, Version: v, Body: body})
	}
}

func rpc(method, params string) string {
	if params != "" {
		params = `,"params":` + params
	}
	return `{"jsonrpc":"2.0","id":5,"method":"` + method + `"` + params + `}`
}

// authenticated inputs: the token, Host, path, method, headers and body shape are valid, so the router passes them
// (or refuses them itself on a session rule). The session is open and initialized unless the case says otherwise.
var authenticated = []struct {
	name string
	run  send
}{
	{"control: tools/list", post(rpc("tools/list", ""))},
	{"control: valid tools/call", post(h.ToolCall(5))},
	{"duplicate notifications/initialized", post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)},
	{"unknown request method", post(rpc("foo/bar", `{}`))},
	{"unknown notification", post(`{"jsonrpc":"2.0","method":"notifications/foo"}`)},
	{"ping", post(rpc("ping", ""))},
	{"logging/setLevel", post(rpc("logging/setLevel", `{"level":"error"}`))},
	{"resources/list", post(rpc("resources/list", `{}`))},
	{"prompts/list", post(rpc("prompts/list", `{}`))},
	{"completion/complete", post(rpc("completion/complete", `{}`))},
	{"server/discover inside a session", post(rpc("server/discover", `{}`))},
	{"tools/call unknown tool", post(rpc("tools/call", `{"name":"nope","arguments":{}}`))},
	{"tools/call missing params", post(rpc("tools/call", ""))},
	{"tools/call params an array", post(rpc("tools/call", `[1,2]`))},
	{"tools/call arguments wrong type", post(rpc("tools/call", `{"name":"get_chat","arguments":{"chat_jid":42}}`))},
	{"tools/list bad cursor", post(rpc("tools/list", `{"cursor":"%%%"}`))},
	{"notifications/cancelled unknown id", post(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":999}}`)},
	{"notifications/cancelled no params", post(`{"jsonrpc":"2.0","method":"notifications/cancelled"}`)},
	{"notifications/progress", post(`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"x","progress":1}}`)},
	{"notifications/roots/list_changed", post(`{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}`)},
	{"client response to an unknown id", post(`{"jsonrpc":"2.0","id":99,"result":{}}`)},
	{"client error response", post(`{"jsonrpc":"2.0","id":99,"error":{"code":-1,"message":"x"}}`)},
	{"string request id", post(`{"jsonrpc":"2.0","id":"abc","method":"tools/list"}`)},
	{"float request id", post(`{"jsonrpc":"2.0","id":1.5,"method":"tools/list"}`)},
	{"null request id", post(`{"jsonrpc":"2.0","id":null,"method":"tools/list"}`)},
	{"huge request id", post(`{"jsonrpc":"2.0","id":123456789012345678901234567890,"method":"tools/list"}`)},
	{"jsonrpc version 1.0", post(`{"jsonrpc":"1.0","id":5,"method":"tools/list"}`)},
	{"jsonrpc missing", post(`{"id":5,"method":"tools/list"}`)},
	{"method missing", post(`{"jsonrpc":"2.0","id":5}`)},
	{"method not a string", post(`{"jsonrpc":"2.0","id":5,"method":7}`)},
	{"deep nesting in params", post(rpc("tools/list", strings.Repeat(`{"a":`, 200)+`1`+strings.Repeat(`}`, 200)))},
	{"mismatching Mcp-Method header", func(t *testing.T, d *h.Daemon, id string) {
		d.Raw(t, h.Req{Session: id, Version: v, Body: rpc("tools/list", ""), Header: map[string]string{"Mcp-Method": "tools/call"}})
	}},
	{"DELETE twice", func(t *testing.T, d *h.Daemon, id string) {
		d.Raw(t, h.Req{Verb: http.MethodDelete, Session: id, Version: v})
		d.Raw(t, h.Req{Verb: http.MethodDelete, Session: id, Version: v})
	}},
	{"six concurrent requests (guard allows four)", func(t *testing.T, d *h.Daemon, id string) {
		d.Reader.Hold.Store(true)
		var wg sync.WaitGroup
		for i := range 6 {
			wg.Go(func() { d.Raw(t, h.Req{Session: id, Version: v, Body: h.ToolCall(10 + i)}) })
		}
		time.Sleep(200 * time.Millisecond)
		for range 6 {
			d.Reader.Release <- struct{}{}
		}
		wg.Wait()
	}},
	{"unknown id re-initialize in a session (router refuses)", post(h.Initialize(v))},
}

// A fresh daemon and an initialized session per input, so one firing is attributed to one input.
func TestAuthenticatedInputs(t *testing.T) {
	var rows []string
	for _, tc := range authenticated {
		d := h.Start(t, h.ProductionLimits())
		id := d.RawSession(t)
		before := d.SDKDispatches.Load()
		tc.run(t, d, id)
		time.Sleep(250 * time.Millisecond)
		fired := d.LatchFired()
		rows = append(rows, fmt.Sprintf("%-55s reached SDK %-5v latch fired: %v", tc.name, d.SDKDispatches.Load() > before, fired))
		if strings.HasPrefix(tc.name, "control") && fired {
			t.Errorf("%s fired the latch", tc.name)
		}
	}
	t.Logf("authenticated inputs (initialized session):\n%s", strings.Join(rows, "\n"))
}

// Inputs before the session finished initialize: the session exists, notifications/initialized has not arrived.
func TestBeforeInitialized(t *testing.T) {
	var rows []string
	for _, tc := range []struct {
		name string
		body string
	}{
		{"tools/list before initialized", rpc("tools/list", "")},
		{"tools/call before initialized", h.ToolCall(5)},
		{"ping before initialized", rpc("ping", "")},
		{"notifications/cancelled before initialized", `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`},
		{"notifications/initialized (the first one)", `{"jsonrpc":"2.0","method":"notifications/initialized"}`},
	} {
		d := h.Start(t, h.ProductionLimits())
		r := d.Raw(t, h.Req{Body: h.Initialize(v)})
		id := r.Header.Get(h.SessionH)
		d.Raw(t, h.Req{Session: id, Version: v, Body: tc.body})
		time.Sleep(250 * time.Millisecond)
		rows = append(rows, fmt.Sprintf("%-50s latch fired: %v", tc.name, d.LatchFired()))
	}
	t.Logf("inputs after initialize and before notifications/initialized:\n%s", strings.Join(rows, "\n"))
}

// Bad initialize requests: each creates a session slot in the router, whatever the SDK answers.
func TestBadInitialize(t *testing.T) {
	var rows []string
	for _, tc := range []struct{ name, body string }{
		{"no params", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`},
		{"params an array", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":[]}`},
		{"protocolVersion a number", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":7,"capabilities":{},"clientInfo":{"name":"p","version":"1"}}}`},
		{"unsupported protocolVersion", h.Initialize("1999-01-01")},
		{"2026-07-28 protocolVersion", h.Initialize("2026-07-28")},
		{"no clientInfo", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{}}}`},
		{"initialize as a notification", `{"jsonrpc":"2.0","method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"p","version":"1"}}}`},
	} {
		d := h.Start(t, h.ProductionLimits())
		r := d.Raw(t, h.Req{Body: tc.body})
		time.Sleep(250 * time.Millisecond)
		rows = append(rows, fmt.Sprintf("%-32s status %d session=%v sessions open %d latch fired: %v", tc.name, r.Status, r.Header.Get(h.SessionH) != "", d.SessionCount(), d.LatchFired()))
	}
	t.Logf("initialize requests:\n%s", strings.Join(rows, "\n"))
}

// Unauthenticated and router-refused requests never reach the SDK and never fire the latch.
func TestRefusedRequestsNeverFireTheLatch(t *testing.T) {
	d := h.Start(t, h.ProductionLimits())
	id := d.RawSession(t)
	before := d.SDKDispatches.Load()
	lifecycle := rpc("tools/list", "")
	for _, tc := range []struct {
		name string
		req  h.Req
	}{
		{"no token", h.Req{Session: id, Version: v, Body: lifecycle, NoToken: true}},
		{"wrong token", h.Req{Session: id, Version: v, Body: lifecycle, Token: "wamcp_wrong"}},
		{"Basic scheme", h.Req{Session: id, Version: v, Body: lifecycle, Header: map[string]string{"Authorization": "Basic " + d.Token}}},
		{"token, foreign Host", h.Req{Session: id, Version: v, Body: lifecycle, Host: "evil.example:" + d.Port}},
		{"token, Origin present", h.Req{Session: id, Version: v, Body: lifecycle, Header: map[string]string{"Origin": "http://localhost"}}},
		{"garbage body, no token", h.Req{Session: id, Version: v, Body: "\x00\xff{{", NoToken: true}},
		{"initialize, no token", h.Req{Body: h.Initialize(v), NoToken: true}},
		{"DELETE, no token", h.Req{Verb: http.MethodDelete, Session: id, NoToken: true}},
		{"GET", h.Req{Verb: http.MethodGet, Session: id}},
		{"PUT", h.Req{Verb: http.MethodPut, Session: id, Body: lifecycle}},
		{"wrong content type", h.Req{Session: id, Version: v, Body: lifecycle, Header: map[string]string{"Content-Type": "text/plain"}}},
		{"no Accept", h.Req{Session: id, Version: v, Body: lifecycle, Header: map[string]string{"Accept": "application/json"}}},
		{"unknown protocol version header", h.Req{Session: id, Version: "1999-01-01", Body: lifecycle}},
		{"2026-07-28 header", h.Req{Session: id, Version: "2026-07-28", Body: lifecycle}},
		{"batch", h.Req{Session: id, Version: v, Body: `[` + lifecycle + `]`}},
		{"not JSON", h.Req{Session: id, Version: v, Body: `{`}},
		{"over-size", h.Req{Session: id, Version: v, Body: `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"x":"` + strings.Repeat("a", 70<<10) + `"}}`}},
		{"no session on a non-initialize request", h.Req{Version: v, Body: lifecycle}},
		{"unknown session", h.Req{Session: "nope", Version: v, Body: lifecycle}},
		{"initialize carrying a session id", h.Req{Session: id, Version: v, Body: h.Initialize(v)}},
	} {
		r := d.Raw(t, tc.req)
		t.Logf("%-40s -> %d", tc.name, r.Status)
		if r.Status < 400 {
			t.Errorf("%s: status %d", tc.name, r.Status)
		}
	}
	time.Sleep(250 * time.Millisecond)
	if d.SDKDispatches.Load() != before {
		t.Errorf("refused requests reached the SDK: %d", d.SDKDispatches.Load()-before)
	}
	if d.LatchFired() {
		t.Error("a refused request fired the latch")
	}
	t.Logf("refusals by reason: %v", d.Refusals())
}

// Positive control: the same duplicate notifications/initialized, sent to an SDK session that has no guard in front
// of it, does fire the latch. So the quiet results above mean the guard absorbed those inputs, not that the probe
// cannot see a firing.
func TestPositiveControlWithoutTheGuard(t *testing.T) {
	latch := mcp.NewSDKErrorLatch()
	server := sdk.NewServer(&sdk.Implementation{Name: "control", Version: "1"}, &sdk.ServerOptions{Logger: latch.Logger()})
	transport := &sdk.StreamableServerTransport{SessionID: rand.Text()}
	ss, err := server.Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	hs := httptest.NewServer(http.HandlerFunc(transport.ServeHTTP))
	defer hs.Close()
	post := func(body string) {
		req, _ := http.NewRequest(http.MethodPost, hs.URL, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set(h.VersionH, v)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}
	post(h.Initialize(v))
	post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	select {
	case <-latch.Done():
		t.Fatal("fired too early")
	case <-time.After(200 * time.Millisecond):
	}
	post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	select {
	case <-latch.Done():
		t.Log("without the guard a duplicate notifications/initialized fires the latch")
	case <-time.After(2 * time.Second):
		t.Fatal("the probe cannot see a firing: the control did not fire the latch")
	}
}

// Sequences: an initialize that fails (the guard answers it itself, so the SDK never records it) followed by a
// request in the session the router created. Found by the design review of 2026-12-17; the single-input probes
// above missed it. The valid initialize rows are the control.
func TestInitializeVariantsThenRequests(t *testing.T) {
	variants := []struct{ name, body string }{
		{"valid initialize", h.Initialize(v)},
		{"no clientInfo", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{}}}`},
		{"params an array", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":[]}`},
		{"protocolVersion a number", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":7,"capabilities":{},"clientInfo":{"name":"p","version":"1"}}}`},
		{"unsupported protocolVersion", h.Initialize("1999-01-01")},
	}
	followUps := []struct{ name, body string }{
		{"tools/list", rpc("tools/list", "")},
		{"tools/call", h.ToolCall(5)},
		{"ping", rpc("ping", "")},
		{"notifications/initialized", `{"jsonrpc":"2.0","method":"notifications/initialized"}`},
		{"notifications/cancelled", `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`},
	}
	var rows []string
	for _, vr := range variants {
		for _, fu := range followUps {
			d := h.Start(t, h.ProductionLimits())
			r := d.Raw(t, h.Req{Body: vr.body})
			id := r.Header.Get(h.SessionH)
			if id == "" {
				rows = append(rows, fmt.Sprintf("%-28s then %-26s no session (%d)", vr.name, fu.name, r.Status))
				continue
			}
			next := d.Raw(t, h.Req{Session: id, Version: v, Body: fu.body})
			time.Sleep(200 * time.Millisecond)
			fired := d.LatchFired()
			other := d.Raw(t, h.Req{Body: h.Initialize(v)})
			rows = append(rows, fmt.Sprintf("%-28s then %-26s next status %d, latch fired: %-5v, a new initialize then: %d", vr.name, fu.name, next.Status, fired, other.Status))
			if vr.name == "valid initialize" && fired && fu.name != "notifications/initialized" {
				t.Errorf("control fired: %s", fu.name)
			}
		}
	}
	t.Logf("failed initialize, then a request in the same session:\n%s", strings.Join(rows, "\n"))
}

// Per-request protocol inputs: a request whose _meta names a protocol version of 2026-07-28 is handled by the SDK
// without the initialize lifecycle. Found by the design review of 2026-12-17, round 2.
const perRequestMeta = `{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}`

func perRequestInputs() []struct{ name, body string } {
	initialize := strings.Replace(h.Initialize(v), `"params":{`,
		`"params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}},`, 1)
	return []struct{ name, body string }{
		{"ping with _meta", rpc("ping", perRequestMeta)},
		{"initialize with _meta", initialize},
		{"tools/list with _meta", rpc("tools/list", perRequestMeta)},
		{"logging/setLevel with _meta", rpc("logging/setLevel", strings.Replace(perRequestMeta, `{"_meta"`, `{"level":"error","_meta"`, 1))},
		{"server/discover with _meta", rpc("server/discover", perRequestMeta)},
	}
}

// Over HTTP: a fresh daemon per input. initialize goes without a session ID, the rest into an initialized session,
// each with and without the version header.
func TestPerRequestMetaOverHTTP(t *testing.T) {
	var rows []string
	for _, tc := range perRequestInputs() {
		for _, header := range []string{v, ""} {
			d := h.Start(t, h.ProductionLimits())
			req := h.Req{Version: header, Body: tc.body}
			if !strings.HasPrefix(tc.name, "initialize") {
				req.Session = d.RawSession(t)
			}
			r := d.Raw(t, req)
			time.Sleep(250 * time.Millisecond)
			rows = append(rows, fmt.Sprintf("%-30s header %-10q status %d, latch fired: %-5v, result: %v", tc.name, header, r.Status, d.LatchFired(), strings.Contains(r.Body, `"result"`)))
		}
	}
	t.Logf("per-request protocol inputs over HTTP:\n%s", strings.Join(rows, "\n"))
}

// Over the guarded in-memory transport, which is the guard embedded stdio uses: each input as the first message.
func TestPerRequestMetaOverGuardedTransport(t *testing.T) {
	var rows []string
	for _, tc := range perRequestInputs() {
		latch := mcp.NewSDKErrorLatch()
		server := sdk.NewServer(&sdk.Implementation{Name: "guarded", Version: "1"}, &sdk.ServerOptions{Logger: latch.Logger()})
		serverSide, clientSide := sdk.NewInMemoryTransports()
		ss, err := server.Connect(t.Context(), mcp.GuardTransport(serverSide), nil)
		if err != nil {
			t.Fatal(err)
		}
		client, err := clientSide.Connect(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		message, err := jsonrpc.DecodeMessage([]byte(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		if err := client.Write(ctx, message); err != nil {
			t.Fatal(err)
		}
		reply := "none"
		if m, err := client.Read(ctx); err == nil {
			encoded, err := jsonrpc.EncodeMessage(m)
			if err != nil {
				t.Fatal(err)
			}
			reply = string(encoded)
			if len(reply) > 110 {
				reply = reply[:110] + "..."
			}
		}
		cancel()
		time.Sleep(250 * time.Millisecond)
		fired := false
		select {
		case <-latch.Done():
			fired = true
		default:
		}
		rows = append(rows, fmt.Sprintf("%-30s latch fired: %-5v reply: %s", tc.name, fired, reply))
		_ = client.Close()
		_ = ss.Close()
	}
	t.Logf("per-request protocol inputs over the guarded transport, before initialize:\n%s", strings.Join(rows, "\n"))
}
