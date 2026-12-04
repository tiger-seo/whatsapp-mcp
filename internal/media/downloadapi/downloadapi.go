// Package downloadapi defines the download-only account boundary, without a client or filesystem dependency.
package downloadapi

import (
	"context"
	"io"
	"io/fs"
)

// Code is a safe, stable classification of an unsuccessful download.
type Code string

const (
	InvalidInput          Code = "invalid_input"
	DownloadDisabled      Code = "download_disabled"
	MessageNotFound       Code = "message_not_found"
	NotMedia              Code = "not_media"
	InvalidMediaInfo      Code = "invalid_media_info"
	MediaChanged          Code = "media_changed"
	ConnectionUnavailable Code = "connection_unavailable"
	AttachmentUnavailable Code = "attachment_unavailable"
	VerificationFailed    Code = "verification_failed"
	CapacityExceeded      Code = "capacity_exceeded"
	LocalIO               Code = "local_io"
	Busy                  Code = "busy"
	Cancelled             Code = "cancelled"
	DeadlineExceeded      Code = "deadline_exceeded"
)

// Error returns only the classification, never a cause containing source metadata.
func (code Code) Error() string { return string(code) }

// Source is the validated metadata of the stored attachment, not input from the tool caller.
type Source struct {
	MediaType       string
	DirectPath      string
	MediaKey        [32]byte
	PlaintextSHA256 [32]byte
	EncryptedSHA256 [32]byte
	PlaintextBytes  int64
}

// Stage is the already-owned scratch file. Reset prepares it for a new attempt,
// including reestablishing a reservation if truncation released it. The caller
// owns the handle and bounds all operations on it.
type Stage interface {
	io.ReadWriteSeeker
	io.ReaderAt
	io.WriterAt
	Truncate(int64) error
	Stat() (fs.FileInfo, error)
	Reset() error
}

// Port admits work on the currently connected, nonretiring generation only. It
// does not start, reconnect, recover or request anything from the phone. On
// failure it returns no lease and a safe Code or a context error.
type Port interface {
	AcquireDownload(context.Context) (Lease, error)
}

// Lease accounts for generation work through actual completion, even if the
// request or generation context is cancelled first.
type Lease interface {
	// Context is cancelled on either request cancellation or generation retirement.
	Context() context.Context
	// Download returns nil only for a completed, authenticated transfer. It resets
	// the stage before each admitted GET, leaves plaintext in the stage on success,
	// and retains no access to the stage after returning. On error the caller
	// must not publish any bytes from the stage.
	Download(Source, Stage) error
	// Release must be called exactly once, after publication or abort cleanup has
	// returned, not merely when the context is cancelled.
	Release()
}
