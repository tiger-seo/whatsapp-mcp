package wa

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
)

const (
	downloadAttempts    = 3
	downloadHeaderLimit = 64 << 10
	downloadTotalLimit  = downloadAttempts * mediaBodyLimit
)

type attachmentContextKey struct{}
type attachmentDialContextKey struct{}

// attachmentTransfer belongs to one synchronous call to the pinned client.
type attachmentTransfer struct {
	path, query string
	expected    int64
	stage       downloadapi.Stage
	attempts    int
	total       int64
	complete    bool
	fatal       error
}

func newDownloadHTTP(f *fence, fixture *http.Transport) http.RoundTripper {
	t := newDirectTransport()
	t.DisableKeepAlives = true
	t.ForceAttemptHTTP2 = false
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	t.MaxResponseHeaderBytes = downloadHeaderLimit
	t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if fixture != nil {
		t.DialContext = fixture.DialContext
		if fixture.TLSClientConfig != nil {
			t.TLSClientConfig.RootCAs = fixture.TLSClientConfig.RootCAs
		}
	}
	dial := t.DialContext
	t.DialContext = func(ctx context.Context, network, host string) (net.Conn, error) {
		// net/http detaches dial cancellation for connection reuse. Attachment
		// connections are never reused, so the original attempt owns the dial.
		attempt, ok := ctx.Value(attachmentDialContextKey{}).(context.Context)
		if !ok || dial == nil {
			return nil, ErrHTTPPolicy
		}
		return dial(attempt, network, host)
	}
	return f.RoundTripper(t)
}

func downloadHost(host string) bool {
	if len(host) > 253 || (host != "whatsapp.net" && !strings.HasSuffix(host, ".whatsapp.net")) {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return true
}

func (a *attachmentTransfer) roundTrip(base http.RoundTripper, req *http.Request) (*http.Response, error) {
	if a.fatal != nil {
		return nil, context.Canceled // End the pin's retries; the adapter returns the safe cause.
	}
	u := req.URL
	if req.Method != http.MethodGet || req.Body != nil || u == nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Fragment != "" ||
		!downloadHost(strings.ToLower(u.Hostname())) || (u.Host != u.Hostname() && u.Host != u.Hostname()+":443") ||
		(req.Host != "" && !strings.EqualFold(req.Host, u.Host)) || u.EscapedPath() != a.path || u.RawQuery != a.query {
		a.fatal = downloadapi.AttachmentUnavailable
		return nil, context.Canceled
	}
	for name := range req.Header {
		switch strings.ToLower(name) {
		case "authorization", "proxy-authorization", "cookie", "accept-encoding":
			a.fatal = downloadapi.AttachmentUnavailable
			return nil, context.Canceled
		}
	}
	if a.attempts >= downloadAttempts || a.total >= downloadTotalLimit {
		a.fatal = downloadapi.CapacityExceeded
		return nil, context.Canceled
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	if err := a.stage.Reset(); err != nil {
		a.fatal = err
		return nil, context.Canceled
	}
	a.attempts++
	a.complete = false
	ctx, cancel := context.WithTimeout(req.Context(), mediaRequestLimit)
	resp, err := base.RoundTrip(req.WithContext(context.WithValue(ctx, attachmentDialContextKey{}, ctx)))
	if err != nil {
		cancel()
		return nil, err
	}
	fail := func(code downloadapi.Code) (*http.Response, error) {
		cancel()
		_ = resp.Body.Close()
		a.fatal = code
		return nil, context.Canceled
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fail(downloadapi.AttachmentUnavailable)
	}
	for _, v := range resp.Header.Values("Content-Encoding") {
		if !strings.EqualFold(strings.TrimSpace(v), "identity") {
			return fail(downloadapi.VerificationFailed)
		}
	}
	if resp.ContentLength > mediaBodyLimit || resp.ContentLength > downloadTotalLimit-a.total {
		return fail(downloadapi.CapacityExceeded)
	}
	if resp.StatusCode != http.StatusOK {
		// The pin closes non-success bodies before retrying. Give it the status
		// and bounded headers, without allowing any error-body reads.
		cancel()
		_ = resp.Body.Close()
		resp.Body = http.NoBody
		return resp, nil
	}
	if resp.ContentLength >= 0 && resp.ContentLength != a.expected {
		cancel()
		_ = resp.Body.Close()
		return nil, downloadapi.VerificationFailed
	}
	resp.Body = &attachmentBody{releasingBody: releasingBody{ReadCloser: resp.Body, release: cancel}, transfer: a}
	return resp, nil
}

type attachmentBody struct {
	releasingBody
	transfer *attachmentTransfer
	consumed int64
}

func (b *attachmentBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	a := b.transfer
	remaining := min(mediaBodyLimit-b.consumed, downloadTotalLimit-a.total)
	if remaining <= 0 {
		return 0, downloadapi.CapacityExceeded
	}
	// Probe one additional byte for chunked responses, without writing it to disk.
	if b.consumed == a.expected {
		var extra [1]byte
		n, err := b.ReadCloser.Read(extra[:])
		b.consumed += int64(n)
		a.total += int64(n)
		if n != 0 {
			return 0, downloadapi.VerificationFailed
		}
		if errors.Is(err, io.EOF) {
			a.complete = true
		}
		return 0, err
	}
	p = p[:min(int64(len(p)), remaining, a.expected-b.consumed, 32<<10)]
	n, err := b.ReadCloser.Read(p)
	b.consumed += int64(n)
	a.total += int64(n)
	if errors.Is(err, io.EOF) {
		if b.consumed != a.expected {
			return n, downloadapi.VerificationFailed
		}
		a.complete = true
	}
	return n, err
}
