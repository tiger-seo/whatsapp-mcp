package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestHTTPHostAndOrigin(t *testing.T) {
	w := &diagnosticWriter{}
	h := NewHTTPService(newToolServer(t, newHoldReader(t), w), testToken, "127.0.0.1:8000")
	t.Cleanup(h.Stop)
	serve := func(q httpRequest, host string) *httptest.ResponseRecorder {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := buildRequest(ctx, "http://127.0.0.1:8000", q)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for _, host := range []string{"127.0.0.1:8000", "localhost:8000", "127.5.5.5:8000", "[::1]:8000"} {
		if rec := serve(httpRequest{body: initializeBody(testLatest)}, host); rec.Code != http.StatusOK {
			t.Errorf("Host %q: %d %q", host, rec.Code, rec.Body)
		}
	}
	refused := func(name string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusForbidden || rec.Body.String() != "forbidden\n" || rec.Header().Get("Connection") != "close" {
			t.Errorf("%s: %d %q %v", name, rec.Code, rec.Body, rec.Header())
		}
	}
	for _, host := range []string{"", "127.0.0.1", "localhost", "127.0.0.1:8001", "localhost:80", "example.com:8000",
		"192.168.1.10:8000", "0.0.0.0:8000", "[::]:8000", "localhost.example.com:8000", "127.0.0.1.example.com:8000"} {
		// Both with and without the token: the host is checked first.
		refused("Host "+host, serve(httpRequest{body: initializeBody(testLatest)}, host))
		refused("Host "+host+" without token", serve(httpRequest{noToken: true, body: initializeBody(testLatest)}, host))
	}
	for _, origin := range []string{"http://127.0.0.1:8000", "http://localhost:8000", "https://example.com", "null"} {
		q := httpRequest{body: initializeBody(testLatest), header: map[string]string{"Origin": origin}}
		refused("Origin "+origin, serve(q, "127.0.0.1:8000"))
		q.noToken = true
		refused("Origin "+origin+" without token", serve(q, "127.0.0.1:8000"))
	}
}

func TestHTTPAuthentication(t *testing.T) {
	reader := newHoldReader(t)
	r := newHTTPRig(t, reader)
	session := r.open()
	other := "wamcp_" + strings.Repeat("x", 43)
	for name, authorization := range map[string][]string{
		"none":                 {},
		"wrong":                {"Bearer " + other},
		"prefix of the token":  {"Bearer " + testToken[:len(testToken)-1]},
		"longer than it":       {"Bearer " + testToken + "0"},
		"no scheme":            {testToken},
		"no value":             {"Bearer"},
		"empty value":          {"Bearer "},
		"Basic":                {"Basic " + testToken},
		"two values":           {"Bearer " + testToken, "Bearer " + testToken},
		"a second, wrong one":  {"Bearer " + testToken, "Bearer " + other},
		"a list in one header": {"Bearer " + testToken + ", Bearer " + testToken},
	} {
		for _, verb := range []string{http.MethodPost, http.MethodDelete, http.MethodGet, http.MethodPut} {
			for _, path := range []string{"/mcp", "/", "/other", "/mcp/", "/mcp?token=" + testToken} {
				for _, id := range []string{"", session} {
					q := httpRequest{verb: verb, path: path, session: id, noToken: true, body: getChatBody(1)}
					if len(authorization) > 0 {
						q.authorization = authorization
					}
					reply := r.do(q)
					if reply.status != http.StatusUnauthorized || reply.header.Get("WWW-Authenticate") != "Bearer" ||
						reply.body != "unauthorized" || !reply.closed || reply.header.Get(testSessionHeader) != "" {
						t.Fatalf("%s %s %s: %d %q closed=%v %v", name, verb, path, reply.status, reply.body, reply.closed, reply.header)
					}
				}
			}
		}
		if reply := r.do(httpRequest{authorization: append([]string{}, authorization...), noToken: true, body: initializeBody(testLatest)}); reply.status != http.StatusUnauthorized {
			t.Errorf("%s initialize: %d", name, reply.status)
		}
	}
	if reader.calls.Load() != 0 || r.h.sessionCount() != 1 {
		t.Fatalf("refused requests read %d times and left %d sessions", reader.calls.Load(), r.h.sessionCount())
	}
	// The scheme's case does not matter.
	for _, scheme := range []string{"bearer ", "BEARER "} {
		if reply := r.do(httpRequest{authorization: []string{scheme + testToken}, session: session, version: testLatest, body: pingBody}); reply.status != http.StatusOK {
			t.Errorf("%q: %d %q", scheme, reply.status, reply.body)
		}
	}
	r.served(session)
}

func TestHTTPPathMethodAndHeaders(t *testing.T) {
	reader := newHoldReader(t)
	r := newHTTPRig(t, reader)
	session := r.open()
	for _, path := range []string{"/", "/mcp/", "/MCP", "/mcp/extra", "/health", "//mcp"} {
		if reply := r.do(httpRequest{path: path, session: session, body: getChatBody(1)}); reply.status != http.StatusNotFound || reply.body != "not found" {
			t.Errorf("path %q: %d %q", path, reply.status, reply.body)
		}
	}
	for _, verb := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodHead, http.MethodOptions} {
		reply := r.do(httpRequest{verb: verb, session: session})
		if reply.status != http.StatusMethodNotAllowed || reply.header.Get("Allow") != "POST, DELETE" {
			t.Errorf("%s: %d %v", verb, reply.status, reply.header)
		}
	}
	for name, test := range map[string]struct {
		header map[string]string
		want   int
	}{
		"no content type":      {map[string]string{"Content-Type": ""}, http.StatusUnsupportedMediaType},
		"text":                 {map[string]string{"Content-Type": "text/plain"}, http.StatusUnsupportedMediaType},
		"a longer type":        {map[string]string{"Content-Type": "application/jsonl"}, http.StatusUnsupportedMediaType},
		"no accept":            {map[string]string{"Accept": ""}, http.StatusBadRequest},
		"accept without SSE":   {map[string]string{"Accept": "application/json"}, http.StatusBadRequest},
		"accept without JSON":  {map[string]string{"Accept": "text/event-stream"}, http.StatusBadRequest},
		"a resumed stream":     {map[string]string{"Last-Event-ID": "1_1"}, http.StatusBadRequest},
		"the stateless kind":   {map[string]string{testVersionHeader: "2026-07-28"}, http.StatusBadRequest},
		"an unknown version":   {map[string]string{testVersionHeader: "2023-01-01"}, http.StatusBadRequest},
		"not a version at all": {map[string]string{testVersionHeader: "banana"}, http.StatusBadRequest},
	} {
		reply := r.do(httpRequest{session: session, header: test.header, body: getChatBody(1)})
		if reply.status != test.want {
			t.Errorf("%s: %d %q", name, reply.status, reply.body)
		}
		for _, value := range test.header {
			if value != "" && strings.Contains(reply.body, value) {
				t.Errorf("%s: the refusal echoes %q", name, value)
			}
		}
	}
	if reader.calls.Load() != 0 {
		t.Fatalf("refused requests read %d times", reader.calls.Load())
	}
	reply := r.do(httpRequest{session: session, version: testLatest, header: map[string]string{"Content-Type": "application/json; charset=utf-8"}, body: pingBody})
	if reply.status != http.StatusOK {
		t.Errorf("a charset parameter: %d %q", reply.status, reply.body)
	}
	for _, version := range []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"} {
		if reply := r.do(httpRequest{session: session, version: version, body: pingBody}); reply.status != http.StatusOK {
			t.Errorf("version %s: %d %q", version, reply.status, reply.body)
		}
	}
	r.served(session)
}

func TestHTTPBodyShape(t *testing.T) {
	reader := newHoldReader(t)
	r := newHTTPRig(t, reader)
	session := r.open()
	for name, test := range map[string]struct {
		body string
		want int
	}{
		"empty":            {"", http.StatusBadRequest},
		"not JSON":         {"hello", http.StatusBadRequest},
		"cut short":        {getChatBody(1)[:40], http.StatusBadRequest},
		"a batch":          {"[" + getChatBody(1) + "," + getChatBody(2) + "]", http.StatusBadRequest},
		"a batch of one":   {"[" + getChatBody(1) + "]", http.StatusBadRequest},
		"two messages":     {getChatBody(1) + getChatBody(2), http.StatusBadRequest},
		"two lines":        {getChatBody(1) + "\n" + getChatBody(2), http.StatusBadRequest},
		"deep nesting":     {callBody(1, "get_chat", strings.Repeat(`{"a":`, 20)+"1"+strings.Repeat("}", 20)), http.StatusBadRequest},
		"a duplicate key":  {`{"jsonrpc":"2.0","id":1,"method":"ping","method":"tools/list"}`, http.StatusBadRequest},
		"a duplicate deep": {callBody(1, "get_chat", `{"chat_jid":"a","chat_jid":"b"}`), http.StatusBadRequest},
		"a reserved name":  {`{"jsonrpc":"2.0","id":1,"Method":"ping"}`, http.StatusBadRequest},
		"a fractional id":  {`{"jsonrpc":"2.0","id":1.5,"method":"ping"}`, http.StatusBadRequest},
		"over the size":    {callBody(1, "get_chat", `{"chat_jid":"`+strings.Repeat("a", 65<<10)+`"}`), http.StatusRequestEntityTooLarge},
		"over a send's":    {callBody(1, "send_message", `{"recipient":"1","message":"`+strings.Repeat("a", 513<<10)+`"}`), http.StatusRequestEntityTooLarge},
	} {
		reply := r.do(httpRequest{session: session, version: testLatest, body: test.body})
		if reply.status != test.want || len(reply.body) > 64 || strings.Contains(reply.body, "aaaa") {
			t.Errorf("%s: %d %.80q", name, reply.status, reply.body)
		}
	}
	if reader.calls.Load() != 0 {
		t.Fatalf("refused bodies read %d times", reader.calls.Load())
	}
	r.served(session)
}

func TestHTTPSessionLifecycle(t *testing.T) {
	r := newHTTPRig(t, newHoldReader(t))
	if reply := r.do(httpRequest{body: getChatBody(1)}); reply.status != http.StatusBadRequest {
		t.Errorf("a call without a session: %d %q", reply.status, reply.body)
	}
	for _, body := range []string{pingBody, initializedBody, `{"jsonrpc":"2.0","id":1,"method":"server/discover"}`} {
		if reply := r.do(httpRequest{body: body}); reply.status != http.StatusBadRequest {
			t.Errorf("%s without a session: %d", body, reply.status)
		}
	}
	if reply := r.do(httpRequest{verb: http.MethodDelete}); reply.status != http.StatusBadRequest {
		t.Errorf("DELETE without a session: %d", reply.status)
	}
	if r.h.sessionCount() != 0 {
		t.Fatal("a refused request created a session")
	}
	a, b := r.open(), r.open()
	if a == b || len(a) < 20 {
		t.Fatalf("session IDs %q and %q", a, b)
	}
	if reply := r.in(a, initializeBody(testLatest)); reply.status != http.StatusBadRequest {
		t.Errorf("initialize in a session: %d %q", reply.status, reply.body)
	}
	for _, id := range []string{"unknown", a + "x", strings.ToLower(a)} {
		if reply := r.in(id, getChatBody(1)); reply.status != http.StatusNotFound {
			t.Errorf("session %q: %d", id, reply.status)
		}
		if reply := r.do(httpRequest{verb: http.MethodDelete, session: id}); reply.status != http.StatusNotFound {
			t.Errorf("DELETE %q: %d", id, reply.status)
		}
	}
	if reply := r.do(httpRequest{session: a, noToken: true, body: getChatBody(1)}); reply.status != http.StatusUnauthorized {
		t.Errorf("a session ID without the token: %d", reply.status)
	}
	if reply := r.do(httpRequest{verb: http.MethodDelete, session: a}); reply.status != http.StatusNoContent || reply.body != "" {
		t.Fatalf("DELETE: %d %q", reply.status, reply.body)
	}
	for _, q := range []httpRequest{{session: a, version: testLatest, body: getChatBody(1)}, {verb: http.MethodDelete, session: a}} {
		if reply := r.do(q); reply.status != http.StatusNotFound {
			t.Errorf("a deleted session: %d %q", reply.status, reply.body)
		}
	}
	if r.h.sessionCount() != 1 {
		t.Errorf("%d sessions", r.h.sessionCount())
	}
	for range sessionIdleSweeps {
		r.h.sweep()
	}
	if reply := r.in(b, getChatBody(1)); reply.status != http.StatusNotFound {
		t.Errorf("an idle-closed session: %d %q", reply.status, reply.body)
	}
	// A new service over the same server, as after a restart, knows none of the old sessions.
	c := r.open()
	restarted := serveHTTPRig(t, r.server, r.log)
	if reply := restarted.in(c, getChatBody(1)); reply.status != http.StatusNotFound {
		t.Errorf("a session from before a restart: %d %q", reply.status, reply.body)
	}
}

// A refused initialize still creates a session, which the guard keeps from doing anything: an SDK error there would
// stop the process.
func TestHTTPRefusedInitialize(t *testing.T) {
	reader := newHoldReader(t)
	r := newHTTPRig(t, reader)
	other := r.open()
	for name, params := range map[string]string{
		"no clientInfo":             `{"protocolVersion":"2025-11-25","capabilities":{}}`,
		"array params":              `["2025-11-25"]`,
		"numeric protocol version":  `{"protocolVersion":1,"capabilities":{},"clientInfo":{"name":"a","version":"1"}}`,
		"no capabilities":           `{"protocolVersion":"2025-11-25","clientInfo":{"name":"a","version":"1"}}`,
		"an empty protocol version": `{"protocolVersion":"","capabilities":{},"clientInfo":{"name":"a","version":"1"}}`,
	} {
		reply := r.do(httpRequest{body: `{"jsonrpc":"2.0","id":1,"method":"initialize","params":` + params + `}`})
		id := reply.header.Get(testSessionHeader)
		if reply.status != http.StatusOK || reply.rpcCode() != -32602 || id == "" {
			t.Fatalf("%s: %d %q", name, reply.status, reply.body)
		}
		for _, body := range []string{getChatBody(2), `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`} {
			if reply := r.in(id, body); reply.rpcCode() != -32600 {
				t.Errorf("%s, then %s: %d %q", name, body, reply.status, reply.body)
			}
		}
		if reply := r.in(id, pingBody); reply.status != http.StatusOK || reply.rpcCode() != 0 {
			t.Errorf("%s, then ping: %d %q", name, reply.status, reply.body)
		}
		if reply := r.do(httpRequest{verb: http.MethodDelete, session: id}); reply.status != http.StatusNoContent {
			t.Errorf("%s, then DELETE: %d", name, reply.status)
		}
	}
	if reader.calls.Load() != 0 {
		t.Fatalf("a refused session read %d times", reader.calls.Load())
	}
	select {
	case <-r.server.latch.Done():
		t.Fatal("the SDK error latch fired")
	default:
	}
	r.served(other)
}

func TestHTTPProtocolWithoutHandshake(t *testing.T) {
	reader := newHoldReader(t)
	r := newHTTPRig(t, reader)
	session := r.open()
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"ping","params":{"_meta":{` + versionKey + `}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"_meta":{` + versionKey + `}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"logging/setLevel","params":{"level":"debug","_meta":{` + versionKey + `}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_chat","arguments":{},"_meta":{` + versionKey + `}}}`,
	} {
		for _, q := range []httpRequest{{session: session, version: testLatest, body: body}, {session: session, body: body}} {
			if reply := r.do(q); reply.status != http.StatusBadRequest {
				t.Errorf("%s: %d %q", body, reply.status, reply.body)
			}
		}
	}
	reply := r.in(session, `{"jsonrpc":"2.0","id":5,"method":"server/discover"}`)
	if reply.status != http.StatusOK || reply.rpcCode() != -32601 || !strings.Contains(reply.body, `"method not found"`) {
		t.Errorf("server/discover: %d %q", reply.status, reply.body)
	}
	select {
	case <-r.server.latch.Done():
		t.Fatal("the SDK error latch fired")
	default:
	}
	if reader.calls.Load() != 0 {
		t.Fatalf("refused requests read %d times", reader.calls.Load())
	}
	r.served(session)
}

func TestHTTPDefaultSDKClient(t *testing.T) {
	reader := newHoldReader(t)
	r := newHTTPRig(t, reader)
	cs := r.client()
	if got := cs.InitializeResult().ProtocolVersion; got != testLatest {
		t.Errorf("negotiated %s", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	list, err := cs.ListTools(ctx, nil)
	if err != nil || len(list.Tools) == 0 {
		t.Fatalf("tools: %v, %v", list, err)
	}
	result, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "get_chat", Arguments: map[string]any{"chat_jid": testChat}})
	if err != nil || result.IsError || reader.calls.Load() != 1 {
		t.Fatalf("call: %+v, %v", result, err)
	}
	if err := cs.Close(); err != nil {
		t.Errorf("close: %v", err)
	}
	awaitSend(t, "the closed session", func() bool { return r.h.sessionCount() == 0 })
}
