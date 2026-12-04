package wa

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/util/hkdfutil"
)

type downloadTestStage struct {
	*os.File
	resets int
	extent int64
	writes []int64
}

func (s *downloadTestStage) Reset() error {
	s.resets++
	s.writes = append(s.writes, 0)
	if err := s.Truncate(s.extent); err != nil {
		return err
	}
	_, err := s.Seek(0, io.SeekStart)
	return err
}

func (s *downloadTestStage) Write(p []byte) (int, error) {
	n, err := s.File.Write(p)
	if len(s.writes) > 0 {
		s.writes[len(s.writes)-1] += int64(n)
	}
	return n, err
}

func newDownloadTestStage(t *testing.T) *downloadTestStage {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stage-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return &downloadTestStage{File: f}
}

func downloadFixture(t *testing.T, plain []byte) (downloadapi.Source, []byte) {
	t.Helper()
	source := downloadapi.Source{MediaType: "image", DirectPath: "/synthetic?ccb=sim", PlaintextBytes: int64(len(plain))}
	copy(source.MediaKey[:], bytes.Repeat([]byte{0x42}, 32))
	expanded := hkdfutil.SHA256(source.MediaKey[:], nil, []byte("WhatsApp Image Keys"), 112)
	block, err := aes.NewCipher(expanded[16:48])
	if err != nil {
		t.Fatal(err)
	}
	padding := aes.BlockSize - len(plain)%aes.BlockSize
	padded := append(bytes.Clone(plain), bytes.Repeat([]byte{byte(padding)}, padding)...)
	body := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, expanded[:16]).CryptBlocks(body, padded)
	mac := hmac.New(sha256.New, expanded[48:80])
	_, _ = mac.Write(expanded[:16])
	_, _ = mac.Write(body)
	body = append(body, mac.Sum(nil)[:10]...)
	source.PlaintextSHA256 = sha256.Sum256(plain)
	source.EncryptedSHA256 = sha256.Sum256(body)
	return source, body
}

func downloadFixtureTransport(t *testing.T, handler http.Handler) (*http.Transport, *atomic.Int32) {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"media.whatsapp.net", "second.whatsapp.net", "third.whatsapp.net"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	var dials atomic.Int32
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, DialContext: func(ctx context.Context, network, target string) (net.Conn, error) {
		if network != "tcp" || (target != "media.whatsapp.net:443" && target != "second.whatsapp.net:443" && target != "third.whatsapp.net:443") {
			return nil, io.ErrClosedPipe
		}
		dials.Add(1)
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return transport, &dials
}

func downloadRig(t *testing.T, ctx context.Context, hosts []string, transport *http.Transport) *ownerRig {
	t.Helper()
	r := newOwnerRigWith(t, func(cfg *OwnerConfig) {
		inner := cfg.Sessions
		cfg.Sessions = func(sc SessionConfig) (SessionHandle, error) {
			sc.downloadHTTP = transport
			return inner(sc)
		}
	})
	conn := r.pairAndConnect(ctx)
	conn.SetIQHandler(func(node *waBinary.Node) *waBinary.Node {
		if node.AttrGetter().OptionalString("xmlns") != "w:m" || node.GetChildByTag("media_conn").Tag != "media_conn" {
			return nil
		}
		children := make([]waBinary.Node, 0, len(hosts))
		for _, host := range hosts {
			children = append(children, waBinary.Node{Tag: "host", Attrs: waBinary.Attrs{"hostname": host}})
		}
		return &waBinary.Node{Tag: "iq", Attrs: waBinary.Attrs{"from": types.ServerJID, "id": node.Attrs["id"], "type": "result"}, Content: []waBinary.Node{{Tag: "media_conn", Attrs: waBinary.Attrs{"auth": "sim-auth", "ttl": "3600", "auth_ttl": "3600", "max_buckets": "4"}, Content: children}}}
	})
	return r
}

func TestDownloadSimulatorAuthenticationAndRecovery(t *testing.T) {
	plain := bytes.Repeat([]byte("synthetic attachment"), 1024)
	valid, body := downloadFixture(t, plain)
	for _, tc := range []struct {
		name   string
		change func(*downloadapi.Source, []byte) []byte
	}{
		{"encrypted digest", func(s *downloadapi.Source, b []byte) []byte { s.EncryptedSHA256[0] ^= 1; return b }},
		{"plaintext digest", func(s *downloadapi.Source, b []byte) []byte { s.PlaintextSHA256[0] ^= 1; return b }},
		{"mac", func(s *downloadapi.Source, b []byte) []byte {
			b[len(b)-1] ^= 1
			s.EncryptedSHA256 = sha256.Sum256(b)
			return b
		}},
		{"short body", func(_ *downloadapi.Source, b []byte) []byte { return b[:len(b)-1] }},
		{"trailing body", func(_ *downloadapi.Source, b []byte) []byte { return append(b, 0) }},
		{"wrong length", func(s *downloadapi.Source, b []byte) []byte { s.PlaintextBytes++; return b }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			source := valid
			bad := tc.change(&source, bytes.Clone(body))
			var validResponse atomic.Bool
			transport, _ := downloadFixtureTransport(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				payload := bad
				if validResponse.Load() {
					payload = body
				}
				_, _ = w.Write(payload)
			}))
			r := downloadRig(t, ctx, []string{"media.whatsapp.net"}, transport)
			stage := newDownloadTestStage(t)
			lease, err := r.owner.AcquireDownload(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = lease.Download(source, stage)
			lease.Release()
			if err == nil {
				t.Fatal("invalid attachment was accepted")
			}
			if strings.Contains(err.Error(), "synthetic") || strings.Contains(err.Error(), "sim-auth") {
				t.Fatalf("sensitive error: %v", err)
			}
			validResponse.Store(true)
			lease, err = r.owner.AcquireDownload(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = lease.Download(valid, stage)
			lease.Release()
			if err != nil {
				t.Fatalf("valid request after rejection: %v", err)
			}
			got, err := os.ReadFile(stage.Name())
			if err != nil || !bytes.Equal(got, plain) {
				t.Fatalf("recovery returned wrong plaintext: %v", err)
			}
		})
	}
}

func TestDownloadSimulatorNoHostsAndForbiddenDestination(t *testing.T) {
	source, _ := downloadFixture(t, []byte("synthetic"))
	for _, hosts := range [][]string{nil, {"outside.invalid"}, {"whatsapp.net.invalid"}} {
		t.Run(strings.Join(hosts, ","), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			transport, dials := downloadFixtureTransport(t, http.NotFoundHandler())
			r := downloadRig(t, ctx, hosts, transport)
			lease, err := r.owner.AcquireDownload(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = lease.Download(source, newDownloadTestStage(t))
			lease.Release()
			if err == nil || dials.Load() != 0 {
				t.Fatalf("refusal=%v dispatched=%d", err, dials.Load())
			}
		})
	}
}

func TestDownloadSimulatorResponsePolicy(t *testing.T) {
	source, body := downloadFixture(t, []byte("synthetic attachment"))
	for _, mode := range []string{"redirect", "gzip", "oversized headers"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			var valid atomic.Bool
			transport, dials := downloadFixtureTransport(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if valid.Load() {
					_, _ = w.Write(body)
					return
				}
				switch mode {
				case "redirect":
					http.Redirect(w, req, "https://second.whatsapp.net/synthetic", http.StatusFound)
					return
				case "gzip":
					w.Header().Set("Content-Encoding", "gzip")
				case "oversized headers":
					w.Header().Set("X-Pad", strings.Repeat("x", 64<<10))
				}
				_, _ = w.Write(body)
			}))
			r := downloadRig(t, ctx, []string{"media.whatsapp.net"}, transport)
			stage := newDownloadTestStage(t)
			lease, err := r.owner.AcquireDownload(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = lease.Download(source, stage)
			lease.Release()
			if err == nil {
				t.Fatal("invalid response accepted")
			}
			if mode == "redirect" && dials.Load() != 1 {
				t.Fatalf("redirect followed: %d dials", dials.Load())
			}
			valid.Store(true)
			lease, err = r.owner.AcquireDownload(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = lease.Download(source, stage)
			lease.Release()
			if err != nil {
				t.Fatalf("valid request after rejection: %v", err)
			}
			got, err := os.ReadFile(stage.Name())
			if err != nil || !bytes.Equal(got, []byte("synthetic attachment")) {
				t.Fatalf("bad recovered plaintext: %v", err)
			}
		})
	}
}

func TestDownloadSimulatorRetryResetsStage(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	plain := []byte("authenticated after retry")
	source, body := downloadFixture(t, plain)
	var requests atomic.Int32
	transport, dials := downloadFixtureTransport(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if requests.Add(1) == 1 {
			_, _ = w.Write(bytes.Repeat([]byte{1}, 1024))
			return
		}
		_, _ = w.Write(body)
	}))
	r := downloadRig(t, ctx, []string{"media.whatsapp.net", "second.whatsapp.net"}, transport)
	stage := newDownloadTestStage(t)
	stage.extent = 4096 // Model a native allocation that extends EOF before each GET.
	lease, err := r.owner.AcquireDownload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = lease.Download(source, stage)
	lease.Release()
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(stage.Name())
	if err != nil || !bytes.Equal(got, plain) || stage.resets != 2 || dials.Load() != 2 {
		t.Fatalf("retry: %v resets=%d dials=%d", err, stage.resets, dials.Load())
	}
}

func TestDownloadSimulatorThreeGETLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	source, body := downloadFixture(t, []byte("synthetic after the refusal"))
	var recoverValid atomic.Bool
	transport, dials := downloadFixtureTransport(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if recoverValid.Load() {
			_, _ = w.Write(body)
			return
		}
		// The exact body shape is rejected by the transport before verification,
		// so the pin goes on to the next advertised host.
		w.Header().Set("Content-Length", "1")
		_, _ = w.Write([]byte("x"))
	}))
	r := downloadRig(t, ctx, []string{"media.whatsapp.net", "second.whatsapp.net", "third.whatsapp.net", "media.whatsapp.net"}, transport)
	stage := newDownloadTestStage(t)
	lease, err := r.owner.AcquireDownload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = lease.Download(source, stage)
	lease.Release()
	if err != downloadapi.CapacityExceeded || dials.Load() != 3 || stage.resets != 3 {
		t.Fatalf("attempt cap: %v, dials=%d resets=%d", err, dials.Load(), stage.resets)
	}
	recoverValid.Store(true)
	lease, err = r.owner.AcquireDownload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = lease.Download(source, stage)
	lease.Release()
	if err != nil || dials.Load() != 4 {
		t.Fatalf("fresh admission: %v dials=%d", err, dials.Load())
	}
}

func TestDownloadSimulatorRetirementHoldsLeaseUntilCleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	entered := make(chan struct{})
	transport, _ := downloadFixtureTransport(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(entered)
		<-req.Context().Done()
	}))
	r := downloadRig(t, ctx, []string{"media.whatsapp.net"}, transport)
	source, _ := downloadFixture(t, []byte("synthetic"))
	lease, err := r.owner.AcquireDownload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stage := newDownloadTestStage(t)
	done := make(chan error, 1)
	go func() { done <- lease.Download(source, stage) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("transfer did not start")
	}
	r.owner.BeginStop()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("retired transfer succeeded")
		}
	case <-ctx.Done():
		t.Fatal("transfer did not cancel")
	}
	select {
	case <-r.owner.Done():
		t.Fatal("owner stopped before lease cleanup")
	default:
	}
	lease.Release()
	select {
	case <-r.owner.Done():
	case <-ctx.Done():
		t.Fatal("owner did not stop after cleanup")
	}
}

func TestDownloadSimulatorHeaderBoundary(t *testing.T) {
	for _, size := range []int{downloadHeaderLimit, downloadHeaderLimit + 1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			source, body := downloadFixture(t, []byte("header boundary"))
			var valid atomic.Bool
			transport, _ := downloadFixtureTransport(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if valid.Load() {
					_, _ = w.Write(body)
					return
				}
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				head := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\nX-Pad: ", len(body))
				const tail = "\r\n\r\n"
				_, _ = rw.WriteString(head + strings.Repeat("x", size-len(head)-len(tail)) + tail)
				_ = rw.Flush()
				// Keep body bytes out of the header read-ahead accounting.
				time.Sleep(50 * time.Millisecond)
				_, _ = rw.Write(body)
				_ = rw.Flush()
			}))
			r := downloadRig(t, ctx, []string{"media.whatsapp.net"}, transport)
			stage := newDownloadTestStage(t)
			lease, err := r.owner.AcquireDownload(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = lease.Download(source, stage)
			lease.Release()
			if (err == nil) != (size == downloadHeaderLimit) {
				t.Fatalf("header bytes=%d: %v", size, err)
			}
			valid.Store(true)
			lease, err = r.owner.AcquireDownload(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = lease.Download(source, stage)
			lease.Release()
			got, readErr := os.ReadFile(stage.Name())
			if err != nil || readErr != nil || !bytes.Equal(got, []byte("header boundary")) {
				t.Fatalf("recovery: %v, read: %v", err, readErr)
			}
		})
	}
}

func TestDownloadBodyAccountingBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		consumed, total, expected, want int64
		wantErr                         error
	}{
		{"attempt last byte", mediaBodyLimit - 1, mediaBodyLimit - 1, mediaBodyLimit, 1, nil},
		{"attempt exhausted", mediaBodyLimit, mediaBodyLimit, mediaBodyLimit, 0, downloadapi.CapacityExceeded},
		{"aggregate last byte", 0, downloadTotalLimit - 1, 1, 1, nil},
		{"aggregate exhausted", 0, downloadTotalLimit, 1, 0, downloadapi.CapacityExceeded},
		{"overflow probe counted", 1, 7, 1, 0, downloadapi.VerificationFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &attachmentTransfer{total: tc.total, expected: tc.expected}
			b := &attachmentBody{releasingBody: releasingBody{ReadCloser: io.NopCloser(strings.NewReader("xx"))}, transfer: a, consumed: tc.consumed}
			n, err := b.Read(make([]byte, 8))
			charged := int64(n)
			if tc.name == "overflow probe counted" {
				charged = 1
			}
			if int64(n) != tc.want || !errors.Is(err, tc.wantErr) || a.total != tc.total+charged || b.consumed != tc.consumed+charged {
				t.Fatalf("read=%d err=%v total=%d consumed=%d", n, err, a.total, b.consumed)
			}
		})
	}
}

func TestDownloadSimulatorFailedRetryHeap(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	source, _ := downloadFixture(t, bytes.Repeat([]byte{1}, 15<<20))
	recovery, validBody := downloadFixture(t, []byte("retry recovery"))
	expected := 16*(source.PlaintextBytes/16+1) + 10
	var requests atomic.Int32
	var valid atomic.Bool
	chunk := make([]byte, 32<<10)
	transport, dials := downloadFixtureTransport(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		if valid.Load() {
			_, _ = w.Write(validBody)
			return
		}
		w.(http.Flusher).Flush() // chunked: no declared length shortcut
		for left := expected + 1; left > 0; {
			n, err := w.Write(chunk[:min(int64(len(chunk)), left)])
			left -= int64(n)
			if err != nil {
				return
			}
		}
	}))
	r := downloadRig(t, ctx, []string{"media.whatsapp.net", "second.whatsapp.net", "third.whatsapp.net", "media.whatsapp.net"}, transport)
	stage := newDownloadTestStage(t)
	lease, err := r.owner.AcquireDownload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	base, peak := mem.HeapAlloc, mem.HeapAlloc
	done := make(chan error, 1)
	go func() { done <- lease.Download(source, stage) }()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err = <-done:
			goto finished
		case <-ticker.C:
			runtime.ReadMemStats(&mem)
			peak = max(peak, mem.HeapAlloc)
		case <-ctx.Done():
			t.Fatal("retry did not finish")
		}
	}
finished:
	lease.Release()
	runtime.ReadMemStats(&mem)
	peak = max(peak, mem.HeapAlloc)
	t.Logf("three failed chunked attempts: expected=%d, sampled incremental HeapAlloc=%d bytes", expected, peak-base)
	if err != downloadapi.CapacityExceeded || requests.Load() != 3 || dials.Load() != 3 || stage.resets != 3 || peak-base > 8<<20 {
		t.Fatalf("error=%v requests=%d dials=%d resets=%d heap=%d", err, requests.Load(), dials.Load(), stage.resets, peak-base)
	}
	for i, written := range stage.writes {
		if written != expected {
			t.Fatalf("attempt %d staged %d bytes, want %d", i+1, written, expected)
		}
	}
	valid.Store(true)
	lease, err = r.owner.AcquireDownload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = lease.Download(recovery, stage)
	lease.Release()
	got, readErr := os.ReadFile(stage.Name())
	if err != nil || readErr != nil || !bytes.Equal(got, []byte("retry recovery")) {
		t.Fatalf("recovery: %v, read: %v", err, readErr)
	}
}

func TestDownloadSimulatorStalledAttempt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	source, body := downloadFixture(t, []byte("after stall"))
	var requests atomic.Int32
	transport, _ := downloadFixtureTransport(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-req.Context().Done()
			return
		}
		_, _ = w.Write(body)
	}))
	r := downloadRig(t, ctx, []string{"media.whatsapp.net", "second.whatsapp.net"}, transport)
	lease, err := r.owner.AcquireDownload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stage := newDownloadTestStage(t)
	start := time.Now()
	err = lease.Download(source, stage)
	elapsed := time.Since(start)
	lease.Release()
	got, readErr := os.ReadFile(stage.Name())
	if err != nil || readErr != nil || !bytes.Equal(got, []byte("after stall")) || requests.Load() != 2 || elapsed < 9*time.Second || elapsed > 20*time.Second {
		t.Fatalf("stall: err=%v read=%v requests=%d elapsed=%s", err, readErr, requests.Load(), elapsed)
	}
	t.Logf("stalled attempt timed out and retried in %s", elapsed)
}

func TestDownloadSimulatorRetirementDuringDiscovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	transport, dials := downloadFixtureTransport(t, http.NotFoundHandler())
	r := newOwnerRigWith(t, func(cfg *OwnerConfig) {
		inner := cfg.Sessions
		cfg.Sessions = func(sc SessionConfig) (SessionHandle, error) { sc.downloadHTTP = transport; return inner(sc) }
	})
	conn := r.pairAndConnect(ctx)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	conn.SetIQHandler(func(node *waBinary.Node) *waBinary.Node {
		if node.AttrGetter().OptionalString("xmlns") == "w:m" && node.GetChildByTag("media_conn").Tag == "media_conn" {
			close(entered)
			<-release
		}
		return nil
	})
	source, _ := downloadFixture(t, []byte("discovery"))
	lease, err := r.owner.AcquireDownload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stage := newDownloadTestStage(t)
	done := make(chan error, 1)
	go func() { done <- lease.Download(source, stage) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("discovery did not start")
	}
	r.owner.BeginStop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("discovery retirement: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("discovery did not cancel")
	}
	select {
	case <-r.owner.Done():
		t.Fatal("stopped before lease cleanup")
	default:
	}
	if dials.Load() != 0 || stage.resets != 0 {
		t.Fatalf("discovery dispatched: dials=%d resets=%d", dials.Load(), stage.resets)
	}
	lease.Release()
	select {
	case <-r.owner.Done():
	case <-ctx.Done():
		t.Fatal("owner did not stop")
	}
}
