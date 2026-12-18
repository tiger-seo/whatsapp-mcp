package mcp

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The lines of the service. Session lines name no session, and refusals are only counted.
const (
	lineListening = `msg="http listening"`
	lineOpened    = `msg="http session opened"`
	lineClosed    = `msg="http session closed"`
	lineRefused   = `msg="http requests refused"`
)

// refusedCount adds up the counts of the summary lines of a reason, and returns how many lines there are.
func refusedCount(t *testing.T, log, reason string) (lines, count int) {
	t.Helper()
	for line := range strings.SplitSeq(log, "\n") {
		if !strings.Contains(line, lineRefused) || !strings.Contains(line+" ", " reason="+reason+" ") {
			continue
		}
		_, rest, ok := strings.Cut(line, " count=")
		n, err := strconv.Atoi(strings.Fields(rest + " x")[0])
		if !ok || err != nil {
			t.Fatalf("summary without a count: %s", line)
		}
		lines, count = lines+1, count+n
	}
	return lines, count
}

func TestHTTPRefusalFlood(t *testing.T) {
	const flood = 10_000
	w := &diagnosticWriter{}
	server := newToolServer(t, newHoldReader(t), w)
	h := NewHTTPService(server, testToken, "127.0.0.1:8000")
	t.Cleanup(h.Stop)
	clock := newManualClock()
	h.refusals.now = clock.Now
	send := func(q httpRequest) int {
		req, err := buildRequest(context.Background(), "http://127.0.0.1:8000", q)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for range flood {
		if code := send(httpRequest{noToken: true, body: pingBody}); code != http.StatusUnauthorized {
			t.Fatalf("status %d", code)
		}
	}
	awaitDiagnostic(t, func() bool { return countLines(w.String(), lineRefused) > 0 })
	if lines, _ := refusedCount(t, w.String(), "unauthenticated"); lines != 1 {
		t.Fatalf("%d summaries in one interval", lines)
	}
	clock.Advance(refusalSummaryInterval + time.Second)
	// The sweep reports what waited, so the end of a burst is not held back.
	h.sweep()
	awaitDiagnostic(t, func() bool { _, n := refusedCount(t, w.String(), "unauthenticated"); return n == flood })
	if lines, _ := refusedCount(t, w.String(), "unauthenticated"); lines != 2 {
		t.Errorf("%d summaries in two intervals", lines)
	}
	if server.diagnostics.Failed() {
		t.Error("the flood failed the diagnostics")
	}

	// Each reason has its own summary.
	for reason, q := range map[string]httpRequest{
		"host_origin": {header: map[string]string{"Origin": "null"}},
		"not_found":   {path: "/other"},
		"method":      {verb: http.MethodGet},
		"body":        {body: "not JSON"},
		"session":     {body: pingBody},
	} {
		send(q)
		awaitDiagnostic(t, func() bool { lines, n := refusedCount(t, w.String(), reason); return lines == 1 && n == 1 })
	}
}

// slowWriter delays every diagnostic write, as a slow stderr does.
type slowWriter struct {
	diagnosticWriter
	delay time.Duration
}

func (w *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(w.delay)
	return w.diagnosticWriter.Write(p)
}

func slowRig(t *testing.T, delay time.Duration) (*httpRig, *slowWriter) {
	t.Helper()
	w := &slowWriter{delay: delay}
	d := NewDiagnostics(w, 0)
	t.Cleanup(func() { d.Finish() })
	server := NewServer(NewSDKErrorLatch(), d)
	server.RegisterReadTools(newHoldReader(t))
	return serveHTTPRig(t, server, &w.diagnosticWriter), w
}

// Session lines are ordinary records: opening and closing sessions cannot stop the daemon, however slow stderr is.
func TestHTTPSessionChurnAgainstSlowStderr(t *testing.T) {
	r, _ := slowRig(t, 100*time.Millisecond)
	for range 200 {
		session := r.open()
		if reply := r.do(httpRequest{verb: http.MethodDelete, session: session}); reply.status != http.StatusNoContent {
			t.Fatalf("DELETE: %d", reply.status)
		}
	}
	if r.server.diagnostics.Failed() {
		t.Fatal("session churn failed the diagnostics")
	}
	r.served(r.open())
}

// A burst of denials from several sessions can fill the queue of mandatory records, which stops the daemon. That
// is the known behaviour of stdio too, so the outcome is only recorded.
func TestHTTPDenialBurstAgainstSlowStderr(t *testing.T) {
	r, _ := slowRig(t, 100*time.Millisecond)
	sessions := []string{r.open(), r.open(), r.open(), r.open()}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for _, session := range sessions {
		wg.Go(func() {
			for i := range 20 {
				body := `{"jsonrpc":"2.0","id":` + strconv.Itoa(i) + `,"method":"resources/list"}`
				if i%2 == 1 {
					body = callBody(i, "get_chat", `{}`)
				}
				_, _ = r.try(ctx, httpRequest{session: session, version: testLatest, body: body})
			}
		})
	}
	wg.Wait()
	t.Logf("after the burst: diagnostics failed=%v", r.server.diagnostics.Failed())
}

func TestHTTPDiagnosticsKeepNothingOfTheClient(t *testing.T) {
	r := newHTTPRig(t, newHoldReader(t))
	other := "wamcp_" + strings.Repeat("m", 43)
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + testLatest + `","capabilities":{},"clientInfo":{"name":"marker-client","version":"1"}}}`
	reply := r.do(httpRequest{header: map[string]string{"User-Agent": "marker-agent", "X-Marker": "marker-header"}, body: body})
	session := reply.header.Get(testSessionHeader)
	if reply.status != http.StatusOK || session == "" {
		t.Fatalf("initialize: %d %q", reply.status, reply.body)
	}
	r.do(httpRequest{authorization: []string{"Bearer " + other}, path: "/marker-path", header: map[string]string{"X-Marker": "marker-header"}, body: "marker-body"})
	c := r.dial()
	if _, err := io.WriteString(c, "GET /marker-path HTTP/1.1\r\nHost: "+r.addr+"\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	client := c.LocalAddr().(*net.TCPAddr)
	readResponse(t, c)
	r.do(httpRequest{verb: http.MethodDelete, session: session})
	awaitDiagnostic(t, func() bool {
		return r.logged(lineListening, r.addr) == 1 && r.logged(lineOpened) == 1 && r.logged(lineClosed) == 1 && r.logged(lineRefused) > 0
	})
	log := r.log.String()
	for name, secret := range map[string]string{
		"the session ID": session, "the token": testToken, "a wrong token": other, "a header": "marker-header",
		"a user agent": "marker-agent", "a path": "marker-path", "a body": "marker-body", "a client name": "marker-client",
		"the client's address": ":" + strconv.Itoa(client.Port),
	} {
		if strings.Contains(log, secret) {
			t.Errorf("the diagnostics hold %s:\n%s", name, log)
		}
	}
}

func TestHTTPGuardFailureClosesOneSession(t *testing.T) {
	r := newHTTPRig(t, newHoldReader(t))
	broken, other := r.open(), r.open()
	// A second notifications/initialized is a protocol violation, which ends the session it came in.
	r.in(broken, initializedBody)
	awaitSend(t, "the broken session to close", func() bool { return r.h.sessionCount() == 1 })
	if reply := r.in(broken, pingBody); reply.status != http.StatusNotFound {
		t.Errorf("the broken session: %d %q", reply.status, reply.body)
	}
	r.served(other)
	select {
	case <-r.server.latch.Done():
		t.Error("the SDK error latch fired")
	default:
	}
}
