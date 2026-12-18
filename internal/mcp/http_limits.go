package mcp

import (
	"sync"
	"time"
)

// The bounds of the HTTP service. Body and reply sizes are those of the stdio frames: maxInputFrame, maxSendFrame
// for a call of a send tool, and maxOutputFrame.
const (
	// maxHTTPConnections is well above what the relays of a full set of sessions open, so they cannot fill it.
	maxHTTPConnections = 128
	httpMaxHeaderBytes = 16 << 10
	httpHeaderTimeout  = 5 * time.Second
	httpBodyTimeout    = 15 * time.Second
	// httpWriteTimeout is past the longest tool deadline, so that it never cuts a reply a tool may still give.
	httpWriteTimeout = sendDeadline + 30*time.Second
	httpIdleTimeout  = 60 * time.Second

	maxHTTPSessions = 8
	// A session is closed at this many sweeps in a row without a request. Counting sweeps, not time, keeps a
	// suspended computer from closing every session on waking.
	sessionIdleSweeps    = 10
	sessionSweepInterval = time.Minute
	// maxHTTPInFlight counts requests, not notifications. It is below the connection limit so that a refusal can be
	// sent.
	maxHTTPInFlight = 12

	refusalSummaryInterval = time.Minute
)

// refusalReason is why the service refused an HTTP request. Nothing of the request is kept with it.
type refusalReason uint8

const (
	refusedHostOrigin refusalReason = iota
	refusedUnauthenticated
	refusedNotFound
	refusedMethod
	refusedBody
	refusedSession
	refusedCapacity
	refusalReasons
)

func (r refusalReason) String() string {
	return [refusalReasons]string{"host_origin", "unauthenticated", "not_found", "method", "body", "session", "capacity"}[r]
}

// refusalCounters turns any number of refusals into at most one line per reason and interval, so that a flood
// cannot fill the log.
type refusalCounters struct {
	now    func() time.Time
	report func(reason refusalReason, count uint64)

	mu     sync.Mutex
	counts [refusalReasons]uint64
	last   [refusalReasons]time.Time
}

func newRefusalCounters(now func() time.Time, report func(refusalReason, uint64)) *refusalCounters {
	return &refusalCounters{now: now, report: report}
}

func (c *refusalCounters) add(reason refusalReason) {
	c.mu.Lock()
	c.counts[reason]++
	count := c.take(reason, c.now())
	c.mu.Unlock()
	if count > 0 {
		c.report(reason, count)
	}
}

// flush reports what waited for its interval to pass. A sweep calls it, so that the last refusals of a burst do
// not wait for another one.
func (c *refusalCounters) flush() {
	for reason := range refusalReasons {
		c.mu.Lock()
		count := c.take(reason, c.now())
		c.mu.Unlock()
		if count > 0 {
			c.report(reason, count)
		}
	}
}

// take returns and resets the count of a reason that is due, and zero otherwise. The caller holds mu.
func (c *refusalCounters) take(reason refusalReason, now time.Time) uint64 {
	count := c.counts[reason]
	if count == 0 || (!c.last[reason].IsZero() && now.Sub(c.last[reason]) < refusalSummaryInterval) {
		return 0
	}
	c.counts[reason], c.last[reason] = 0, now
	return count
}
