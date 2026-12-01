package wa

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"sync"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"go.mau.fi/whatsmeow"
)

// DownloadPortOf exposes only the existing-generation attachment port.
func DownloadPortOf(owner Owner) downloadapi.Port {
	port, _ := owner.(downloadapi.Port)
	return port
}

type downloadLease struct {
	ctx     context.Context
	session *Session
	release func()
	used    bool
}

func (l *downloadLease) Context() context.Context { return l.ctx }
func (l *downloadLease) Release()                 { l.release() }
func (l *downloadLease) Download(src downloadapi.Source, stage downloadapi.Stage) error {
	if l.used {
		return downloadapi.LocalIO
	}
	l.used = true
	return l.session.download(l.ctx, src, stage)
}

func (o *connectionOwner) AcquireDownload(caller context.Context) (downloadapi.Lease, error) {
	if err := caller.Err(); err != nil {
		return nil, err
	}
	o.mu.Lock()
	gen := o.gen
	if o.stopping || gen == nil || gen.retiring || !o.connected || o.health.StorageFault || o.phase != PhaseConnected {
		o.mu.Unlock()
		return nil, downloadapi.ConnectionUnavailable
	}
	session, ok := gen.handle.(*Session)
	if !ok {
		o.mu.Unlock()
		return nil, downloadapi.ConnectionUnavailable
	}
	gen.sendsRunning++
	gen.sends.Add(1)
	o.mu.Unlock()

	ctx, cancel := context.WithCancel(gen.work)
	if deadline, ok := caller.Deadline(); ok {
		var stop context.CancelFunc
		ctx, stop = context.WithDeadline(ctx, deadline)
		inner := cancel
		cancel = func() { stop(); inner() }
	}
	unfollow := context.AfterFunc(caller, cancel)
	if caller.Err() != nil {
		cancel()
	}
	return &downloadLease{ctx: ctx, session: session, release: sync.OnceFunc(func() {
		unfollow()
		cancel()
		o.mu.Lock()
		gen.sendsRunning--
		o.mu.Unlock()
		gen.sends.Done()
	})}, nil
}

// Keep the pin on its streaming path: it must not derive a native allocation
// from response headers or use an os.File's unbounded fast paths.
type attachmentScratch struct{ downloadapi.Stage }

func (s *Session) download(ctx context.Context, src downloadapi.Source, stage downloadapi.Stage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	u, err := downloadapi.DirectPath(src.DirectPath)
	if err != nil || src.PlaintextBytes <= 0 || src.PlaintextBytes > 15<<20 {
		return downloadapi.InvalidMediaInfo
	}
	var mediaType whatsmeow.MediaType
	switch src.MediaType {
	case "image":
		mediaType = whatsmeow.MediaImage
	case "video":
		mediaType = whatsmeow.MediaVideo
	case "audio":
		mediaType = whatsmeow.MediaAudio
	case "document":
		mediaType = whatsmeow.MediaDocument
	default:
		return downloadapi.NotMedia
	}
	direct := src.DirectPath
	if !strings.ContainsRune(direct, '?') {
		direct += "?"
	}
	transfer := &attachmentTransfer{path: u.EscapedPath(), query: u.RawQuery + "&hash=" + base64.URLEncoding.EncodeToString(src.EncryptedSHA256[:]) + "&mms-type=" + src.MediaType + "&__wa-mms=",
		expected: 16*(src.PlaintextBytes/16+1) + 10, stage: stage}
	err = s.client.DownloadMediaWithPathToFile(context.WithValue(ctx, attachmentContextKey{}, transfer), direct,
		src.EncryptedSHA256[:], src.PlaintextSHA256[:], src.MediaKey[:], mediaType, src.MediaType, false, attachmentScratch{stage})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if transfer.fatal != nil {
		return transfer.fatal
	}
	if err == nil && transfer.complete {
		info, statErr := stage.Stat()
		if statErr != nil {
			return downloadapi.LocalIO
		}
		if info.Size() != src.PlaintextBytes {
			return downloadapi.VerificationFailed
		}
		return nil
	}
	var code downloadapi.Code
	if errors.As(err, &code) {
		return code
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return downloadapi.DeadlineExceeded
	case errors.Is(err, whatsmeow.ErrInvalidMediaSHA256), errors.Is(err, whatsmeow.ErrInvalidMediaEncSHA256), errors.Is(err, whatsmeow.ErrInvalidMediaHMAC), transfer.complete:
		return downloadapi.VerificationFailed
	default:
		return downloadapi.AttachmentUnavailable
	}
}
