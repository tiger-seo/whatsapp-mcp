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
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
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
}

func (s *downloadTestStage) Reset() error {
	s.resets++
	if err := s.Truncate(s.extent); err != nil {
		return err
	}
	_, err := s.Seek(0, io.SeekStart)
	return err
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
