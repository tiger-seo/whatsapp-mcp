package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"

	"github.com/tiger-seo/whatsapp-mcp/internal/config"
	"github.com/tiger-seo/whatsapp-mcp/internal/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
	"github.com/tiger-seo/whatsapp-mcp/internal/token"
	"github.com/tiger-seo/whatsapp-mcp/internal/wa"
)

// serveEndpoint is what serve takes before the owner exists: the token and the bound address.
type serveEndpoint struct {
	token    string
	listener net.Listener
}

// open loads or creates the token and binds the address. It runs under the data directory lock and before anything
// that can connect, so that a refused token or address ends the command without a connection.
func (e *serveEndpoint) open(lc *lifecycle, logger *slog.Logger, s *streams) bool {
	lc.timeout = serveShutdownTimeout
	refused := func(format string, args ...any) bool {
		// The remedy for an unsafe file is a long command, which must not be cut short.
		fmt.Fprintf(s.stderr, "whatsapp-mcp: serve: %s\n", config.Printable(fmt.Sprintf(format, args...)))
		return false
	}
	dir := s.config.DataDir
	removed, err := token.RemoveLeftovers(dir)
	if removed > 0 {
		logger.Info("removed leftover token files", "count", removed)
	}
	if err != nil {
		logger.Warn("leftover token files could not be removed", "error", err)
	}
	value, err := token.Load(dir)
	if errors.Is(err, fs.ErrNotExist) {
		value, err = token.Create(dir)
	}
	if err != nil {
		return refused("%v", err)
	}
	listener, err := net.Listen("tcp", s.config.Listen)
	if err != nil {
		return refused("cannot listen on %s: %v", s.config.Listen, err)
	}
	e.token, e.listener = value, listener
	return true
}

// close releases the address when the command ends before it serves; serving closes it by itself.
func (e *serveEndpoint) close() {
	if e.listener != nil {
		_ = e.listener.Close()
	}
}

// runServe serves the tools to HTTP clients until a stop. Its log and its startup errors are text, as for the other
// commands; the MCP server's own records go through the bounded diagnostics, as in stdio.
func runServe(cmd *command, args []string, s *streams) int {
	mcp.SetupDiagnosticSignals()
	local := *s
	local.audit = mcp.NewDiagnostics(s.stderr, slog.LevelInfo)
	s = &local
	var endpoint serveEndpoint
	defer endpoint.close()
	return runShell("serve", cmd, args, s, endpoint.open, func(ctx context.Context, lc *lifecycle, logger *slog.Logger, st *store.Store, s *streams, from *wa.LIDCursor) (*ownerHandle, bool) {
		tools, oh, failed := startTools("serve", ctx, lc, logger, st, s, from)
		if tools == nil {
			return oh, failed
		}
		defer tools.release()
		service := mcp.NewHTTPService(tools.server, endpoint.token, endpoint.listener.Addr().String())
		served := make(chan error, 1)
		go func() { served <- service.Serve(endpoint.listener) }()
		// Registered last, so that a stop ends the sessions and their calls before the owner and the store stop.
		lc.addStop("http", func(context.Context) error {
			service.Stop()
			return nil
		})
		for {
			select {
			case <-ctx.Done():
				return oh, false
			case <-oh.owner.Terminal():
				return oh, true
			case <-tools.latch.Done():
				s.audit.ReportTransportFailure()
				return oh, true
			case err := <-served:
				// Only the stop step ends the service, so it has failed.
				logger.Error("serve: the HTTP server failed", "error", err)
				return oh, true
			case <-tools.deviceWake:
				if oh.owner.Health().StorageFault {
					return oh, true
				}
			}
		}
	})
}
