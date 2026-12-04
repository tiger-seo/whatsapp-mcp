package network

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
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
	"github.com/tiger-seo/whatsapp-mcp/internal/wasim"
	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/util/hkdfutil"
)

// wrappedStage prevents the pin's *os.File preallocation fast path.
type wrappedStage struct{ *os.File }

func syntheticMedia(t *testing.T, plain, key []byte) []byte {
	t.Helper()
	expanded := hkdfutil.SHA256(key, nil, []byte(whatsmeow.MediaImage), 112)
	block, err := aes.NewCipher(expanded[16:48])
	if err != nil {
		t.Fatal(err)
	}
	padding := aes.BlockSize - len(plain)%aes.BlockSize
	padded := append(bytes.Clone(plain), bytes.Repeat([]byte{byte(padding)}, padding)...)
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, expanded[:16]).CryptBlocks(ciphertext, padded)
	mac := hmac.New(sha256.New, expanded[48:80])
	_, _ = mac.Write(expanded[:16])
	_, _ = mac.Write(ciphertext)
	return append(ciphertext, mac.Sum(nil)[:10]...)
}

func streamClient(t *testing.T, hosts []string, media *http.Client) *whatsmeow.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	sim := wasim.Start(t)
	dir := filepath.Join(t.TempDir(), "data")
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	dev, _, err := st.LoadDevice(ctx)
	if err != nil {
		t.Fatal(err)
	}
	client := whatsmeow.NewClient(dev, nil)
	client.EnableAutoReconnect = false
	client.InitialAutoReconnect = false
	client.DisableLoginAutoReconnect = true
	client.SetPreLoginHTTPClient(sim.Client())
	client.SetWebsocketHTTPClient(sim.Client())
	client.SetMediaHTTPClient(media)
	if err := client.ConnectContext(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Disconnect)
	conn, err := sim.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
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
	return client
}

// The fixture maps an approved-looking name to exactly one loopback listener.
// TLS verifies the fixture certificate against the requested DNS name.
func loopbackMedia(t *testing.T, handler http.Handler) (*http.Client, *atomic.Int32) {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"media.whatsapp.net", "second.whatsapp.net", "third.whatsapp.net"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	addr := server.Listener.Addr().String()
	host, _, err := net.SplitHostPort(addr)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		t.Fatalf("not a loopback listener: %q (%v)", addr, err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	var dials atomic.Int32
	transport := &http.Transport{
		Proxy:                  nil,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 64 << 10,
		TLSClientConfig:        &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, target string) (net.Conn, error) {
			if network != "tcp" || target != "media.whatsapp.net:443" && target != "second.whatsapp.net:443" && target != "third.whatsapp.net:443" {
				return nil, errors.New("fixture refused destination")
			}
			dials.Add(1)
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, &dials
}

func TestPinnedStreamingAuthentication(t *testing.T) {
	plain := bytes.Repeat([]byte("synthetic media data"), 4097)
	key := bytes.Repeat([]byte{0x42}, 32)
	valid := syntheticMedia(t, plain, key)
	for _, tc := range []struct {
		name    string
		corrupt string
		want    error
	}{
		{name: "valid"},
		{name: "encrypted digest", corrupt: "encrypted", want: whatsmeow.ErrInvalidMediaEncSHA256},
		{name: "mac", corrupt: "mac", want: whatsmeow.ErrInvalidMediaHMAC},
		{name: "plaintext digest", corrupt: "plain", want: whatsmeow.ErrInvalidMediaSHA256},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := bytes.Clone(valid)
			if tc.corrupt == "mac" {
				body[len(body)-1] ^= 1
			}
			encHash := sha256.Sum256(body)
			plainHash := sha256.Sum256(plain)
			if tc.corrupt == "encrypted" {
				encHash[0] ^= 1
			}
			if tc.corrupt == "plain" {
				plainHash[0] ^= 1
			}
			media, dials := loopbackMedia(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/synthetic" || !strings.HasPrefix(r.URL.RawQuery, "ccb=sim&hash=") {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
				}
				_, _ = w.Write(body)
			}))
			client := streamClient(t, []string{"media.whatsapp.net"}, media)
			stage, err := os.CreateTemp(t.TempDir(), "stage-")
			if err != nil {
				t.Fatal(err)
			}
			defer stage.Close()
			err = client.DownloadMediaWithPathToFile(t.Context(), "/synthetic?ccb=sim", encHash[:], plainHash[:], key, whatsmeow.MediaImage, "", false, wrappedStage{stage})
			if !errors.Is(err, tc.want) {
				t.Fatalf("download: %v, want %v", err, tc.want)
			}
			if dials.Load() != 1 {
				t.Fatalf("dials = %d, want 1", dials.Load())
			}
			if tc.want == nil {
				if _, err := stage.Seek(0, io.SeekStart); err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(stage)
				if err != nil || !bytes.Equal(got, plain) {
					t.Fatalf("plaintext mismatch: %v", err)
				}
			}
		})
	}
}

func TestPinnedNoMediaHosts(t *testing.T) {
	media, dials := loopbackMedia(t, http.NotFoundHandler())
	client := streamClient(t, nil, media)
	stage, err := os.CreateTemp(t.TempDir(), "stage-")
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	var hash, key [32]byte
	err = client.DownloadMediaWithPathToFile(t.Context(), "/synthetic?ccb=sim", hash[:], hash[:], key[:], whatsmeow.MediaImage, "", false, wrappedStage{stage})
	if err != nil {
		t.Fatalf("pin no-host behavior changed: %v", err)
	}
	if dials.Load() != 0 {
		t.Fatal("no-host download dialed")
	}
	info, err := stage.Stat()
	if err != nil || info.Size() != 0 {
		t.Fatalf("stage after no hosts: %v, %v", info, err)
	}
}

func TestLoopbackFixtureRefusesOtherDestinations(t *testing.T) {
	media, dials := loopbackMedia(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://outside.invalid/", http.StatusFound)
	}))
	for _, target := range []string{"https://outside.invalid/file", "https://media.whatsapp.net:444/file"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := media.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if err == nil {
			t.Fatalf("destination %q unexpectedly accepted", target)
		}
	}
	if dials.Load() != 0 {
		t.Fatalf("forbidden destinations reached listener: %d", dials.Load())
	}
	resp, err := media.Get("https://media.whatsapp.net/file")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || dials.Load() != 1 {
		t.Fatalf("redirect followed or unexpected response: status %d, dials %d", resp.StatusCode, dials.Load())
	}
}

func TestPinnedStreamingCancellation(t *testing.T) {
	started := make(chan struct{})
	media, _ := loopbackMedia(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	client := streamClient(t, []string{"media.whatsapp.net"}, media)
	stage, err := os.CreateTemp(t.TempDir(), "stage-")
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		var hash, key [32]byte
		done <- client.DownloadMediaWithPathToFile(ctx, "/synthetic?ccb=sim", hash[:], hash[:], key[:], whatsmeow.MediaImage, "", false, wrappedStage{stage})
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("transfer did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("download returned %v after cancel", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("download did not drain after cancellation")
	}
}
