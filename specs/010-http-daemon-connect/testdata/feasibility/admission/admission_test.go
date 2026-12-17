// Package admission_test is probe F2: a held tool credit and the session, in-flight, body and connection limits
// refuse work before it reaches a handler or the SDK's batch reader. Scratch harness, not production code.
package admission_test

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	h "github.com/tiger-seo/whatsapp-mcp/specs/010-http-daemon-connect/testdata/feasibility/harness"
)

func callAsync(t *testing.T, cs *sdk.ClientSession) chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { _, err := h.GetChat(t.Context(), cs); done <- err }()
	return done
}

func TestHeldCreditGivesBusyWithoutAHandler(t *testing.T) {
	d := h.Start(t, h.ProductionLimits())
	cs := d.Connect(t)
	d.Reader.Hold.Store(true)
	first := callAsync(t, cs)
	<-d.Reader.Started
	for i := range 5 {
		res, err := h.GetChat(t.Context(), cs)
		if err != nil || !res.IsError {
			t.Fatalf("call %d: %+v, %v", i, res, err)
		}
		text, _ := json.Marshal(res.StructuredContent)
		if !strings.Contains(string(text), `"busy"`) {
			t.Fatalf("call %d: %s", i, text)
		}
	}
	if n := d.Reader.Calls.Load(); n != 1 {
		t.Errorf("handler started %d times, want 1", n)
	}
	d.Reader.Release <- struct{}{}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if d.LatchFired() {
		t.Error("SDK error latch fired")
	}
}

// Eight sessions each hold a call: the ninth initialize gets 503 and creates nothing, every further call gets busy
// from the guard, and a call succeeds once one ends.
func TestSessionLimitAndEightHeldCalls(t *testing.T) {
	d := h.Start(t, h.ProductionLimits())
	d.Reader.Hold.Store(true)
	var sessions []*sdk.ClientSession
	var done []chan error
	for range 8 {
		cs := d.Connect(t)
		sessions = append(sessions, cs)
		done = append(done, callAsync(t, cs))
		<-d.Reader.Started
	}
	if got := d.SessionCount(); got != 8 {
		t.Fatalf("sessions = %d", got)
	}
	before := d.SDKDispatches.Load()
	r := d.Raw(t, h.Req{Body: h.Initialize("2025-11-25")})
	t.Logf("ninth initialize: %d Retry-After=%q %q", r.Status, r.Header.Get("Retry-After"), r.Body)
	if r.Status != http.StatusServiceUnavailable || r.Header.Get("Retry-After") != "5" || r.Header.Get(h.SessionH) != "" {
		t.Errorf("ninth initialize: %+v", r)
	}
	if d.SessionCount() != 8 || d.SDKDispatches.Load() != before {
		t.Errorf("sessions %d, SDK dispatches %d -> %d", d.SessionCount(), before, d.SDKDispatches.Load())
	}
	for i, cs := range sessions {
		res, err := h.GetChat(t.Context(), cs)
		if err != nil || !res.IsError {
			t.Fatalf("session %d further call: %+v, %v", i, res, err)
		}
	}
	if n := d.Reader.Calls.Load(); n != 8 {
		t.Errorf("handlers started = %d, want 8", n)
	}
	t.Logf("peak in flight with 8 held calls: %d (limit %d)", d.InFlight(), d.Limits.InFlight)
	d.Reader.Release <- struct{}{}
	if err := <-done[0]; err != nil {
		t.Fatal(err)
	}
	d.Reader.Hold.Store(false)
	res, err := h.GetChat(t.Context(), sessions[0])
	if err != nil || res.IsError {
		t.Fatalf("call after one ended: %+v, %v", res, err)
	}
	for range 7 {
		d.Reader.Release <- struct{}{}
	}
	for _, c := range done[1:] {
		<-c
	}
	if d.LatchFired() {
		t.Error("SDK error latch fired")
	}
}

// With the in-flight limit reached, a request is refused before the SDK and the next one succeeds. A held call is
// the only way to keep a request in flight, and the guard allows one per session, so the production limit of 16
// is reached only by 8 held calls plus other requests in the same instant; the probe lowers the limit to 8.
func TestInFlightLimitRefusesBeforeTheSDK(t *testing.T) {
	lim := h.ProductionLimits()
	lim.InFlight = 8
	d := h.Start(t, lim)
	d.Reader.Hold.Store(true)
	var ids []string
	var done []chan error
	for range 8 {
		cs := d.Connect(t)
		ids = append(ids, cs.ID())
		done = append(done, callAsync(t, cs))
		<-d.Reader.Started
	}
	h.Await(t, "8 in flight", func() bool { return d.InFlight() == 8 })
	before := d.SDKDispatches.Load()
	r := d.Raw(t, h.Req{Session: ids[0], Version: "2025-11-25", Body: `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`})
	t.Logf("request over the in-flight limit: %d Retry-After=%q %q", r.Status, r.Header.Get("Retry-After"), r.Body)
	if r.Status != http.StatusServiceUnavailable || r.Header.Get("Retry-After") != "1" {
		t.Errorf("status %d", r.Status)
	}
	if d.SDKDispatches.Load() != before {
		t.Errorf("the refused request reached the SDK")
	}
	d.Reader.Release <- struct{}{}
	if err := <-done[0]; err != nil {
		t.Fatal(err)
	}
	h.Await(t, "a free slot", func() bool { return d.InFlight() < 8 })
	r = d.Raw(t, h.Req{Session: ids[1], Version: "2025-11-25", Body: `{"jsonrpc":"2.0","id":8,"method":"tools/list"}`})
	if r.Status != http.StatusOK {
		t.Errorf("request after a slot freed: %d %q", r.Status, r.Body)
	}
	for range 7 {
		d.Reader.Release <- struct{}{}
	}
	for _, c := range done[1:] {
		<-c
	}
	if d.LatchFired() {
		t.Error("SDK error latch fired")
	}
}

// padded returns a tools/call body of exactly size bytes.
func padded(tool string, size int) string {
	head := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + tool + `","arguments":{"chat_jid":"`
	tail := `"}}}`
	return head + strings.Repeat("a", size-len(head)-len(tail)) + tail
}

func TestBodyLimitsRefuseBeforeTheSDK(t *testing.T) {
	d := h.Start(t, h.ProductionLimits())
	id := d.RawSession(t)
	send := func(body string) (int, int64) {
		before := d.SDKDispatches.Load()
		r := d.Raw(t, h.Req{Session: id, Version: "2025-11-25", Body: body})
		return r.Status, d.SDKDispatches.Load() - before
	}
	for _, tc := range []struct {
		name       string
		body       string
		wantStatus int
		wantSDK    int64
	}{
		{"non-send call, exactly 64 KiB", padded("get_chat", 64<<10), http.StatusOK, 1},
		{"non-send call, 64 KiB + 1", padded("get_chat", 64<<10+1), http.StatusRequestEntityTooLarge, 0},
		{"non-send call, 65 KiB", padded("get_chat", 65<<10), http.StatusRequestEntityTooLarge, 0},
		{"send call, exactly 512 KiB", padded("send_message", 512<<10), http.StatusOK, 1},
		{"send call, 512 KiB + 1", padded("send_message", 512<<10+1), http.StatusRequestEntityTooLarge, 0},
		{"send call, 513 KiB", padded("send_message", 513<<10), http.StatusRequestEntityTooLarge, 0},
		{"batch of one", `[` + h.ToolCall(3) + `]`, http.StatusBadRequest, 0},
		{"batch of two", `[` + h.ToolCall(3) + `,` + h.ToolCall(4) + `]`, http.StatusBadRequest, 0},
		{"two messages", h.ToolCall(3) + h.ToolCall(4), http.StatusBadRequest, 0},
		{"not JSON", `{"jsonrpc":`, http.StatusBadRequest, 0},
		{"empty body", ``, http.StatusBadRequest, 0},
	} {
		status, sdkCalls := send(tc.body)
		t.Logf("%-32s -> %d, SDK dispatches %d", tc.name, status, sdkCalls)
		if status != tc.wantStatus || sdkCalls != tc.wantSDK {
			t.Errorf("%s: status %d (want %d), SDK dispatches %d (want %d)", tc.name, status, tc.wantStatus, sdkCalls, tc.wantSDK)
		}
		// One valid call in the same session right after each case.
		if r := d.Raw(t, h.Req{Session: id, Version: "2025-11-25", Body: `{"jsonrpc":"2.0","id":9,"method":"tools/list"}`}); r.Status != http.StatusOK {
			t.Errorf("%s: the next valid request got %d", tc.name, r.Status)
		}
	}
	if d.LatchFired() {
		t.Error("SDK error latch fired")
	}
}

// A body far over the cap is refused without being read to the end, so the client may see 413 or a reset of its
// upload. Either way nothing reaches the SDK and the daemon keeps serving.
func TestHugeBodyNeverReachesTheSDK(t *testing.T) {
	d := h.Start(t, h.ProductionLimits())
	id := d.RawSession(t)
	before := d.SDKDispatches.Load()
	for _, size := range []int{1 << 20, 8 << 20, 64 << 20} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, d.URL, strings.NewReader(padded("get_chat", size)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+d.Token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set(h.SessionH, id)
		req.Header.Set(h.VersionH, "2025-11-25")
		resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
		if err == nil {
			t.Logf("%d MiB body: status %d", size>>20, resp.StatusCode)
			if resp.StatusCode != http.StatusRequestEntityTooLarge {
				t.Errorf("%d MiB body: status %d", size>>20, resp.StatusCode)
			}
			_ = resp.Body.Close()
		} else {
			t.Logf("%d MiB body: the upload was reset: %v", size>>20, err)
		}
	}
	if d.SDKDispatches.Load() != before {
		t.Errorf("an over-size body reached the SDK")
	}
	if r := d.Raw(t, h.Req{Session: id, Version: "2025-11-25", Body: `{"jsonrpc":"2.0","id":9,"method":"tools/list"}`}); r.Status != http.StatusOK {
		t.Errorf("the next valid request got %d", r.Status)
	}
}

// Without the router's body check a batch reaches the SDK's batch reader. This records what the check prevents.
func TestWithoutTheBodyCheckABatchReachesTheSDK(t *testing.T) {
	d := h.Start(t, h.ProductionLimits())
	id := d.RawSession(t)
	d.SkipBodyChecks = true
	before := d.SDKDispatches.Load()
	r := d.Raw(t, h.Req{Session: id, Version: "2025-11-25", Body: `[` + h.ToolCall(3) + `,` + h.ToolCall(4) + `]`})
	body := r.Body
	if len(body) > 300 {
		body = body[:300]
	}
	t.Logf("batch without the check: %d, SDK dispatches +%d, latch fired %v: %s", r.Status, d.SDKDispatches.Load()-before, d.LatchFired(), body)
	if d.SDKDispatches.Load()-before != 1 {
		t.Errorf("expected the batch to reach the SDK when unchecked")
	}
}

// Connections over the limit are closed at accept without being read; a freed slot works.
func TestConnectionLimitClosesAtAccept(t *testing.T) {
	d := h.Start(t, h.ProductionLimits())
	var held []net.Conn
	for i := range 16 {
		c, err := net.Dial("tcp", d.Addr)
		if err != nil {
			t.Fatal(i, err)
		}
		held = append(held, c)
	}
	// The 17th connects at TCP level and is closed by the server before anything is read.
	extra, err := net.Dial("tcp", d.Addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = extra.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, err := extra.Read(make([]byte, 1))
	t.Logf("17th connection read: %d bytes, %v; closed at accept %d", n, err, d.ClosedAtAccept.Load())
	if err == nil || strings.Contains(err.Error(), "timeout") {
		t.Errorf("the 17th connection was not closed: %v", err)
	}
	if d.ClosedAtAccept.Load() != 1 {
		t.Errorf("closed at accept = %d", d.ClosedAtAccept.Load())
	}
	_ = extra.Close()
	_ = held[0].Close()
	h.Await(t, "a freed connection slot", func() bool {
		c, err := net.Dial("tcp", d.Addr)
		if err != nil {
			return false
		}
		defer c.Close()
		_, _ = fmt.Fprintf(c, "GET /mcp HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: close\r\n\r\n", d.Addr, d.Token)
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		buf := make([]byte, 64)
		n, _ := c.Read(buf)
		return strings.HasPrefix(string(buf[:n]), "HTTP/1.1 405")
	})
	for _, c := range held[1:] {
		_ = c.Close()
	}
}
