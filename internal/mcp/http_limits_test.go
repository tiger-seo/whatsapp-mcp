package mcp

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestHTTPBounds(t *testing.T) {
	for name, got := range map[string]bool{
		"connections":                 maxHTTPConnections == 128,
		"headers":                     httpMaxHeaderBytes == 16<<10 && httpHeaderTimeout == 5*time.Second,
		"body":                        maxInputFrame == 64<<10 && maxSendFrame == 512<<10 && httpBodyTimeout == 15*time.Second,
		"reply":                       maxOutputFrame == 8<<20 && httpWriteTimeout == 2*time.Minute+45*time.Second,
		"keep-alive":                  httpIdleTimeout == 60*time.Second,
		"sessions":                    maxHTTPSessions == 8 && sessionIdleSweeps == 10 && sessionSweepInterval == time.Minute,
		"in flight below connections": maxHTTPInFlight == 12 && maxHTTPInFlight < maxHTTPConnections,
		"write past every tool":       httpWriteTimeout > sendDeadline && httpWriteTimeout > downloadDeadline,
		// Every session can hold its tool call and still leave room for a refusal and a short request.
		"in flight above sessions": maxHTTPInFlight > maxHTTPSessions,
	} {
		if !got {
			t.Errorf("%s: bound differs", name)
		}
	}
}

func TestRefusalSummary(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	var lines []string
	c := newRefusalCounters(func() time.Time { return now }, func(r refusalReason, n uint64) {
		lines = append(lines, fmt.Sprintf("%s=%d", r, n))
	})
	want := func(expected ...string) {
		t.Helper()
		if !slices.Equal(lines, expected) {
			t.Errorf("lines = %q, want %q", lines, expected)
		}
		lines = nil
	}
	for range 10000 {
		c.add(refusedUnauthenticated)
	}
	want("unauthenticated=1")
	c.add(refusedCapacity)
	want("capacity=1")
	now = now.Add(refusalSummaryInterval - time.Nanosecond)
	c.flush()
	c.add(refusedUnauthenticated)
	want()
	now = now.Add(time.Nanosecond)
	c.flush()
	want("unauthenticated=10000")
	// The count starts again, and a reason with nothing to say stays quiet.
	now = now.Add(time.Hour)
	c.flush()
	want()
	c.add(refusedUnauthenticated)
	want("unauthenticated=1")

	names := map[string]bool{}
	for r := range refusalReasons {
		names[r.String()] = true
	}
	for _, name := range []string{"host_origin", "unauthenticated", "not_found", "method", "body", "session", "capacity"} {
		if !names[name] {
			t.Errorf("no reason %q", name)
		}
	}
}
