// Package relay is the scratch relay of probe F4: newline-delimited JSON-RPC on stdin and stdout on one side, the
// SDK's streamable client transport on the other. It copies the production plan (research R5) except for the
// stdio framing, which stays in internal/mcp (framedTransport is unexported). Not production code.
package relay

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const MaxResponse = 8<<20 + 64<<10

var (
	ErrRedirect    = errors.New("the daemon answered with a redirect")
	ErrNotLoopback = errors.New("the peer is not a loopback address")
	ErrTerminated  = errors.New("a request ended without a reply from the daemon")
	ErrBusy        = errors.New("the daemon is busy")
	ErrTooLarge    = errors.New("the daemon's response is over the size limit")
)

// Options configure one relay.
type Options struct {
	Endpoint string
	Token    string
	// Dial replaces the network dialer; the loopback check still runs on the connected peer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// BodyCap wraps each response body in a reader that fails over MaxResponse.
	BodyCap bool
	// EventCap sets the SDK client's MaxEventSize to MaxResponse.
	EventCap bool
	// EndOnTerminated ends the relay after a request that ended without a reply.
	EndOnTerminated bool
	// LocalDiscover answers server/discover with method-not-found in the relay, without asking the daemon.
	LocalDiscover bool
	// ContinueOnWriteError answers a request the daemon refused with a JSON-RPC error and keeps relaying.
	ContinueOnWriteError bool
}

type guardedTransport struct {
	token string
	base  http.RoundTripper
	cap   bool
}

func (g guardedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+g.token)
	resp, err := g.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		_ = resp.Body.Close()
		return nil, ErrBusy
	}
	if g.cap {
		resp.Body = &capped{rc: resp.Body, left: MaxResponse}
	}
	return resp, nil
}

type capped struct {
	rc   io.ReadCloser
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, ErrTooLarge
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.rc.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return n, ErrTooLarge
	}
	return n, err
}
func (c *capped) Close() error { return c.rc.Close() }

// Client builds the HTTP client: no proxy, loopback peers only, no redirects, the token on every request.
func Client(o Options) *http.Client {
	dial := o.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := dial(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			tcp, ok := c.RemoteAddr().(*net.TCPAddr)
			if !ok || !tcp.IP.IsLoopback() {
				_ = c.Close()
				return nil, ErrNotLoopback
			}
			return c, nil
		},
	}
	return &http.Client{
		Transport:     guardedTransport{token: o.Token, base: tr, cap: o.BodyCap},
		CheckRedirect: func(*http.Request, []*http.Request) error { return ErrRedirect },
	}
}

// Run relays until stdin ends (nil) or an HTTP or frame failure (the reason). Nothing but JSON-RPC lines is written to out.
func Run(ctx context.Context, in io.Reader, out io.Writer, o Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tr := &sdk.StreamableClientTransport{Endpoint: o.Endpoint, HTTPClient: Client(o), MaxRetries: -1, DisableStandaloneSSE: true}
	if o.EventCap {
		tr.MaxEventSize = MaxResponse
	}
	conn, err := tr.Connect(ctx)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	var outMu sync.Mutex
	emit := func(m jsonrpc.Message) error {
		data, err := jsonrpc.EncodeMessage(m)
		if err != nil {
			return err
		}
		outMu.Lock()
		defer outMu.Unlock()
		_, err = out.Write(append(data, '\n'))
		return err
	}
	fail := make(chan error, 2)
	go func() {
		for {
			m, err := conn.Read(ctx)
			if err != nil {
				fail <- fmt.Errorf("daemon: %w", err)
				return
			}
			if err := emit(m); err != nil {
				fail <- err
				return
			}
			// The SDK client answers a request whose stream ended without a reply with a plain Go error. An error that
			// came from the daemon is decoded as a wire error, so this one is local: the daemon or the stream is gone.
			// The relay passes it on, then ends.
			if resp, ok := m.(*jsonrpc.Response); ok && resp.Error != nil && o.EndOnTerminated {
				var wire *jsonrpc.Error
				if !errors.As(resp.Error, &wire) {
					fail <- ErrTerminated
					return
				}
			}
		}
	}()
	stdin := make(chan error, 1)
	// A request blocks in Write until the daemon's reply headers arrive, which for a tool call is the reply itself.
	// So every request is written on its own goroutine, at most eight at once, and notifications are written in
	// order on the reading goroutine: a cancellation or a ping must not wait for a running call.
	slots := make(chan struct{}, 8)
	var writes sync.WaitGroup
	reply := func(req *jsonrpc.Request, code int64, msg string) bool {
		return emit(&jsonrpc.Response{ID: req.ID, Error: &jsonrpc.Error{Code: code, Message: msg}}) == nil
	}
	write := func(m jsonrpc.Message) {
		err := conn.Write(ctx, m)
		if err == nil {
			return
		}
		req, isReq := m.(*jsonrpc.Request)
		if isReq && req.ID.IsValid() {
			if errors.Is(err, ErrBusy) {
				if !reply(req, -32001, "daemon busy; retry") {
					stdin <- errors.New("stdout closed")
				}
				return
			}
			if o.ContinueOnWriteError && reply(req, jsonrpc.CodeMethodNotFound, "request failed") {
				return
			}
		}
		select {
		case stdin <- fmt.Errorf("daemon: %w", err):
		default:
		}
	}
	go func() {
		sc := bufio.NewScanner(in)
		sc.Buffer(make([]byte, 64<<10), 512<<10+1)
		for sc.Scan() {
			m, err := jsonrpc.DecodeMessage(sc.Bytes())
			if err != nil {
				stdin <- fmt.Errorf("frame: %w", err)
				return
			}
			req, isReq := m.(*jsonrpc.Request)
			if isReq && o.LocalDiscover && req.Method == "server/discover" && req.ID.IsValid() {
				if !reply(req, jsonrpc.CodeMethodNotFound, "method not found") {
					stdin <- errors.New("stdout closed")
					return
				}
				continue
			}
			if isReq && req.ID.IsValid() {
				slots <- struct{}{}
				writes.Go(func() { defer func() { <-slots }(); write(m) })
				continue
			}
			write(m)
		}
		stdin <- sc.Err()
	}()
	select {
	case err := <-fail:
		_ = conn.Close()
		return err
	case err := <-stdin:
		closeErr := conn.Close() // sends DELETE
		if err != nil {
			return err
		}
		if closeErr != nil {
			return fmt.Errorf("close: %w", closeErr)
		}
		return nil
	}
}
