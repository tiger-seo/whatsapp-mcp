package main

import (
	"context"
	"log/slog"

	"github.com/tiger-seo/whatsapp-mcp/internal/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/media"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
	"github.com/tiger-seo/whatsapp-mcp/internal/wa"
)

// toolServing is the MCP server over a running owner, with the signals its command has to watch.
type toolServing struct {
	server *mcp.Server
	// latch closes on an internal error of the SDK, which stops the command.
	latch *mcp.SDKErrorLatch
	// deviceWake receives after owner events, so that the command can look for a device storage fault.
	deviceWake <-chan struct{}
	// release ends the owner subscription.
	release func()
}

// startTools prepares sending, starts the owner and builds the server with every tool. It is the only way a
// command gets its tools, so that no command can offer them under another policy. The result is nil when the
// command must not go on to serve; the owner and failed are then what its shell body returns.
func startTools(kind string, ctx context.Context, lc *lifecycle, logger *slog.Logger, st *store.Store, s *streams, from *wa.LIDCursor) (tools *toolServing, oh *ownerHandle, failed bool) {
	// The allowed directories are checked before the owner exists, so a refused one stops the command before any
	// connection.
	cfg := s.config
	dirs, ok := prepareSending(lc, logger, cfg, s)
	if !ok {
		return nil, nil, true
	}
	oh, failed = attachOwner(kind, lc, logger, st, s, from)
	if failed || ctx.Err() != nil {
		return nil, oh, failed
	}
	deviceWake := make(chan struct{}, 1)
	release := oh.owner.Subscribe(func(wa.Event) {
		select {
		case deviceWake <- struct{}{}:
		default:
		}
	})
	defer func() {
		if tools == nil {
			release()
		}
	}()
	if oh.owner.Health().StorageFault {
		return nil, oh, true
	}
	latch := newSDKLatch()
	server := mcp.NewServer(latch, s.toolDiagnostics())
	server.RegisterReadTools(stdioToolReader(st))
	sender, err := newSendService(cfg, st, oh.owner, dirs)
	if err != nil {
		s.toolDiagnostics().ReportHuman(mcp.HumanStartupFailure, 0)
		return nil, oh, true
	}
	server.RegisterSendTools(sender, sendClock)
	downloads := openStdioDownloads(ctx, media.DownloadOptions{Enabled: cfg.MediaDownloadEnabled, RetentionDays: cfg.MediaRetentionDays, DataDir: cfg.DataDir,
		Store: st, Port: wa.DownloadPortOf(oh.owner), Log: logger})
	lc.addStop("downloads", func(context.Context) error { return downloads.Close() })
	server.RegisterDownloadTool(downloads)
	return &toolServing{server: server, latch: latch, deviceWake: deviceWake, release: release}, oh, false
}

// Tests replace this to report an internal error of the SDK, which no request can cause.
var newSDKLatch = mcp.NewSDKErrorLatch
