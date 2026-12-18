package mcp

import (
	"log"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	// The wait for handlers at a stop.
	httpStopWait = 5 * time.Second
	// net/http reads this much more than MaxHeaderBytes before it refuses a request.
	httpHeaderSlack = 4 << 10
)

// Serve accepts connections from l until Stop, and closes l.
func (h *HTTPService) Serve(l net.Listener) error {
	server := &http.Server{
		Handler:           h,
		MaxHeaderBytes:    httpMaxHeaderBytes - httpHeaderSlack,
		ReadHeaderTimeout: httpHeaderTimeout,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       httpIdleTimeout,
		// Otherwise "OPTIONS *" is answered without any of the checks.
		DisableGeneralOptionsHandler: true,
		// The default log names client addresses.
		ErrorLog: log.New(serverErrorLog{h.server.diagnostics}, "", 0),
	}
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		return l.Close()
	}
	h.httpServer, h.listener = server, l
	h.work.Add(1)
	h.mu.Unlock()
	go func() {
		defer h.work.Done()
		tick := time.NewTicker(sessionSweepInterval)
		defer tick.Stop()
		for {
			select {
			case <-h.stop:
				return
			case <-tick.C:
				h.sweep()
			}
		}
	}()
	h.server.diagnostics.reportHTTPListening(l.Addr().String())
	err := server.Serve(&limitListener{Listener: l, places: make(chan struct{}, maxHTTPConnections)})
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopping {
		return nil
	}
	return err
}

// Stop closes the listener, ends every session, which cancels its running calls, waits a bounded time for the
// handlers and then closes the connections. A handler that outlives the wait keeps its leases on the store and the
// owner until it returns.
//
// http.Server.Shutdown is not used: it counts a connection that never sent a request as active for longer than the
// whole wait.
func (h *HTTPService) Stop() {
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		return
	}
	h.stopping = true
	server, listener := h.httpServer, h.listener
	sessions := make([]*httpSession, 0, len(h.sessions))
	for _, s := range h.sessions {
		sessions = append(sessions, s)
	}
	h.mu.Unlock()
	close(h.stop)
	if listener != nil {
		_ = listener.Close()
	}
	for _, s := range sessions {
		h.end(s)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.work.Wait()
	}()
	select {
	case <-done:
	case <-time.After(httpStopWait):
	}
	if server != nil {
		_ = server.Close()
	}
	h.refusals.flush()
}

// limitListener closes a connection over the limit as it is accepted, without reading from it.
type limitListener struct {
	net.Listener
	places chan struct{}
}

func (l *limitListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case l.places <- struct{}{}:
			return &limitConn{Conn: c, release: sync.OnceFunc(func() { <-l.places })}, nil
		default:
			_ = c.Close()
		}
	}
}

type limitConn struct {
	net.Conn
	release func()
}

func (c *limitConn) Close() error {
	c.release()
	return c.Conn.Close()
}

// CloseWrite lets the server end a connection without losing the refusal it has just written.
func (c *limitConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return nil
}

// serverErrorLog records that net/http reported an error, without its text.
type serverErrorLog struct{ diagnostics *Diagnostics }

func (l serverErrorLog) Write(p []byte) (int, error) {
	l.diagnostics.reportHTTPError()
	return len(p), nil
}
