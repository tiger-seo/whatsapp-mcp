package network

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
)

const attemptBytes = 16 << 20

var errBodyBudget = errors.New("attachment body limit")

type attachmentProbe struct {
	base  http.RoundTripper
	stage *os.File
	// extend moves the end of file after each reset, as a reservation does where it also grows the file.
	extend       int64
	gets, resets int
	bytes        int64
	perAttempt   [3]int64
	beforeReset  []int64
}

func (p *attachmentProbe) RoundTrip(req *http.Request) (*http.Response, error) {
	u := req.URL
	h := u.Hostname()
	if req.Method != http.MethodGet || u.Scheme != "https" || u.User != nil || u.Fragment != "" ||
		(u.Port() != "" && u.Port() != "443") || (h != "whatsapp.net" && !strings.HasSuffix(h, ".whatsapp.net")) ||
		(req.Host != "" && req.Host != u.Host) || u.EscapedPath() != "/synthetic" ||
		req.Header.Get("Authorization") != "" || req.Header.Get("Proxy-Authorization") != "" || req.Header.Get("Cookie") != "" {
		return nil, errors.New("attachment request refused")
	}
	if h != "media.whatsapp.net" && h != "second.whatsapp.net" && h != "third.whatsapp.net" {
		return nil, errors.New("unknown fixture host")
	}
	if p.gets == len(p.perAttempt) {
		return nil, context.Canceled
	}
	if p.stage != nil {
		i, err := p.stage.Stat()
		if err != nil {
			return nil, err
		}
		p.beforeReset = append(p.beforeReset, i.Size())
		if err := p.stage.Truncate(0); err != nil {
			return nil, err
		}
		if err := p.stage.Truncate(p.extend); err != nil {
			return nil, err
		}
		if _, err := p.stage.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		p.resets++
	}
	idx := p.gets
	p.gets++
	resp, err := p.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	encoding := resp.Header.Values("Content-Encoding")
	if len(encoding) > 1 || len(encoding) == 1 && !strings.EqualFold(encoding[0], "identity") ||
		resp.StatusCode >= 300 && resp.StatusCode < 400 || resp.ContentLength >= attemptBytes {
		_ = resp.Body.Close()
		return nil, errors.New("attachment response refused")
	}
	resp.Body = &probeBody{ReadCloser: resp.Body, budget: p, idx: idx}
	return resp, nil
}

type probeBody struct {
	io.ReadCloser
	budget *attachmentProbe
	idx    int
}

func (b *probeBody) Read(p []byte) (int, error) {
	remaining := min(attemptBytes-b.budget.perAttempt[b.idx], 3*attemptBytes-b.budget.bytes)
	if remaining == 0 {
		return 0, errBodyBudget
	}
	n, err := b.ReadCloser.Read(p[:min(int64(len(p)), remaining)])
	b.budget.perAttempt[b.idx] += int64(n)
	b.budget.bytes += int64(n)
	return n, err
}

func guardedProbe(t *testing.T, stage *os.File, handler http.Handler) (*http.Client, *attachmentProbe, func() int32) {
	t.Helper()
	media, dials := loopbackMedia(t, handler)
	p := &attachmentProbe{base: media.Transport, stage: stage}
	media.Transport = p
	media.Timeout = 10 * time.Second
	return media, p, dials.Load
}

func newProbeStage(t *testing.T) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stage-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestPinnedAttemptAndByteBounds(t *testing.T) {
	stage := newProbeStage(t)
	if _, err := stage.WriteString("must be cleared"); err != nil {
		t.Fatal(err)
	}
	media, p, dials := guardedProbe(t, stage, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		chunk := make([]byte, 32<<10)
		for range (attemptBytes / len(chunk)) + 1 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	c := streamClient(t, []string{"media.whatsapp.net", "second.whatsapp.net", "third.whatsapp.net", "media.whatsapp.net"}, media)
	var hash, key [32]byte
	err := c.DownloadMediaWithPathToFile(t.Context(), "/synthetic?ccb=sim", hash[:], hash[:], key[:], whatsmeow.MediaImage, "", false, wrappedStage{stage})
	if !errors.Is(err, context.Canceled) || p.gets != 3 || dials() != 3 || p.bytes != 3*attemptBytes || p.resets != 3 ||
		p.perAttempt != [3]int64{attemptBytes, attemptBytes, attemptBytes} || len(p.beforeReset) != 3 || p.beforeReset[1] != attemptBytes || p.beforeReset[2] != attemptBytes {
		t.Fatalf("attempt/result accounting: %v GETs=%d dials=%d resets=%d before=%v bytes=%v", err, p.gets, dials(), p.resets, p.beforeReset, p.perAttempt)
	}
	t.Logf("GETs=%d dials=%d resets=%d bytes=%v cumulative=%d", p.gets, dials(), p.resets, p.perAttempt, p.bytes)
}

func TestPinnedRetryResetsStageAcrossHosts(t *testing.T) {
	stage := newProbeStage(t)
	plain, key := []byte("synthetic authenticated attachment"), make([]byte, 32)
	body := syntheticMedia(t, plain, key)
	enc, digest := sha256.Sum256(body), sha256.Sum256(plain)
	var requests atomic.Int32
	media, p, dials := guardedProbe(t, stage, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			if r.Host != "media.whatsapp.net" {
				t.Error("first host was not used")
			}
			_, _ = w.Write(bytes.Repeat([]byte{1}, 1024))
		case 2:
			if r.Host != "second.whatsapp.net" {
				t.Error("second host was not used")
			}
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
		case 3:
			if r.Host != "second.whatsapp.net" {
				t.Error("retry changed host")
			}
			_, _ = w.Write(body)
		default:
			t.Error("unexpected fourth GET")
		}
	}))
	c := streamClient(t, []string{"media.whatsapp.net", "second.whatsapp.net"}, media)
	if err := c.DownloadMediaWithPathToFile(t.Context(), "/synthetic?ccb=sim", enc[:], digest[:], key, whatsmeow.MediaImage, "", false, wrappedStage{stage}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(stage.Name())
	if err != nil || !bytes.Equal(got, plain) || p.resets != 3 || dials() != 3 || p.perAttempt != [3]int64{1024, 0, int64(len(body))} || p.beforeReset[1] != 1024 || p.beforeReset[2] != 0 {
		t.Fatalf("retry accounting/reset: %v dials=%d resets=%d attempts=%v before=%v", err, dials(), p.resets, p.perAttempt, p.beforeReset)
	}
	t.Logf("three GETs on two hosts; stage lengths before reset=%v and body bytes=%v", p.beforeReset, p.perAttempt)
}

// On Linux and macOS the stage reservation also moves the end of file. The pinned download must cut the
// file to the received length before it reads the file to its end, also after rejected attempts.
func TestPinnedDownloadIntoExtendedStage(t *testing.T) {
	stage := newProbeStage(t)
	plain, key := bytes.Repeat([]byte("synthetic authenticated attachment"), 4097), make([]byte, 32)
	body := syntheticMedia(t, plain, key)
	enc, digest := sha256.Sum256(body), sha256.Sum256(plain)
	var requests atomic.Int32
	media, p, dials := guardedProbe(t, stage, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			_, _ = w.Write(bytes.Repeat([]byte{1}, 1024))
		case 2:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
		case 3:
			_, _ = w.Write(body)
		default:
			t.Error("unexpected fourth GET")
		}
	}))
	p.extend = attemptBytes
	c := streamClient(t, []string{"media.whatsapp.net", "second.whatsapp.net"}, media)
	if err := c.DownloadMediaWithPathToFile(t.Context(), "/synthetic?ccb=sim", enc[:], digest[:], key, whatsmeow.MediaImage, "", false, wrappedStage{stage}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(stage.Name())
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("extended stage did not end as the plaintext: length=%d want=%d: %v", len(got), len(plain), err)
	}
	if p.resets != 3 || dials() != 3 || len(p.beforeReset) != 3 || p.beforeReset[1] != attemptBytes || p.beforeReset[2] != attemptBytes {
		t.Fatalf("rejected attempts did not run on an extended stage: dials=%d resets=%d before=%v", dials(), p.resets, p.beforeReset)
	}
	t.Logf("stage extended to %d bytes before each GET; lengths before reset=%v, final length=%d", int64(attemptBytes), p.beforeReset, len(got))
}

func TestAttachmentProbePolicy(t *testing.T) {
	media, p, dials := guardedProbe(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RawQuery {
		case "gzip":
			w.Header().Set("Content-Encoding", "gzip")
		case "headers":
			w.Header().Set("X-Synthetic", strings.Repeat("a", 64<<10))
		case "redirect":
			http.Redirect(w, r, "https://second.whatsapp.net/synthetic", http.StatusFound)
		}
	}))
	t.Setenv("HTTPS_PROXY", "http://not-a-real-proxy.invalid:1234")
	for _, raw := range []string{"http://media.whatsapp.net/synthetic", "https://media.whatsapp.net:444/synthetic", "https://unknown.whatsapp.net/synthetic", "https://whatsapp.net.invalid/synthetic", "https://user:pw@media.whatsapp.net/synthetic", "https://media.whatsapp.net/other"} {
		if resp, err := media.Get(raw); err == nil {
			resp.Body.Close()
			t.Fatalf("accepted synthetic forbidden URL: %s", raw)
		}
	}
	for _, header := range []string{"Authorization", "Proxy-Authorization", "Cookie", "Host"} {
		req, err := http.NewRequest(http.MethodGet, "https://media.whatsapp.net/synthetic", nil)
		if err != nil {
			t.Fatal(err)
		}
		if header == "Host" {
			req.Host = "bad.invalid"
		} else {
			req.Header.Set(header, "synthetic")
		}
		if resp, err := media.Do(req); err == nil {
			resp.Body.Close()
			t.Fatalf("accepted %s", header)
		}
	}
	if dials() != 0 {
		t.Fatalf("forbidden request dialed: %d", dials())
	}
	for _, raw := range []string{"gzip", "headers", "redirect"} {
		if resp, err := media.Get("https://media.whatsapp.net/synthetic?" + raw); err == nil {
			resp.Body.Close()
			t.Fatalf("accepted %s", raw)
		}
	}
	if dials() != 3 || p.gets != 3 {
		t.Fatalf("dials/GETs: %d/%d", dials(), p.gets)
	}
}

func TestAttachmentProbeTenSecondBody(t *testing.T) {
	media, _, _ := guardedProbe(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	start := time.Now()
	resp, err := media.Get("https://media.whatsapp.net/synthetic")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, err = io.Copy(io.Discard, resp.Body)
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) || elapsed < 9*time.Second || elapsed > 11*time.Second {
		t.Fatalf("body deadline: %v after %v", err, elapsed)
	}
	t.Logf("stalled body cut off at %s (10 s configured deadline)", elapsed)
}

func TestPinnedStreamingHeap(t *testing.T) {
	for _, size := range []int{1, 15 << 20} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			plain := bytes.Repeat([]byte{17}, size)
			key := make([]byte, 32)
			body := syntheticMedia(t, plain, key)
			enc, digest := sha256.Sum256(body), sha256.Sum256(plain)
			stage := newProbeStage(t)
			media, p, _ := guardedProbe(t, stage, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
			c := streamClient(t, []string{"media.whatsapp.net"}, media)
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			base := m.HeapAlloc
			peak := base
			done := make(chan error, 1)
			go func() {
				done <- c.DownloadMediaWithPathToFile(t.Context(), "/synthetic?ccb=sim", enc[:], digest[:], key, whatsmeow.MediaImage, "", false, wrappedStage{stage})
			}()
			ticker := time.NewTicker(time.Millisecond)
			var result error
		measure:
			for {
				select {
				case result = <-done:
					break measure
				case <-ticker.C:
					runtime.ReadMemStats(&m)
					peak = max(peak, m.HeapAlloc)
				}
			}
			ticker.Stop()
			runtime.ReadMemStats(&m)
			peak = max(peak, m.HeapAlloc)
			info, statErr := stage.Stat()
			if result != nil || statErr != nil || info.Size() != int64(size) || p.bytes != int64(len(body)) || peak-base > 8<<20 {
				t.Fatalf("size=%d result=%v stat=%v/%v body=%d incremental heap=%d", size, result, info, statErr, p.bytes, peak-base)
			}
			t.Logf("plaintext=%d body=%d peak incremental HeapAlloc=%d bytes (1 ms samples)", size, p.bytes, peak-base)
		})
	}
}

// TestAttachmentProbeHeaderBoundary sends response header blocks of exactly the 64 KiB limit and one byte
// more. The handler writes the raw response itself so the block size, from the status line through the
// blank line that ends the headers, is exact.
func TestAttachmentProbeHeaderBoundary(t *testing.T) {
	const limit = 64 << 10
	for _, tc := range []struct {
		size int
		ok   bool
	}{{limit, true}, {limit + 1, false}} {
		media, p, dials := guardedProbe(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			const head = "HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\nX-Pad: "
			const tail = "\r\n\r\n"
			block := head + strings.Repeat("a", tc.size-len(head)-len(tail)) + tail
			if len(block) != tc.size {
				t.Errorf("fixture block is %d bytes, want %d", len(block), tc.size)
			}
			_, _ = rw.WriteString(block)
			_ = rw.Flush()
		}))
		resp, err := media.Get("https://media.whatsapp.net/synthetic")
		if tc.ok {
			if err != nil {
				t.Fatalf("%d-byte header block refused: %v", tc.size, err)
			}
			_ = resp.Body.Close()
		} else {
			if err == nil {
				_ = resp.Body.Close()
				t.Fatalf("%d-byte header block accepted", tc.size)
			}
			if !strings.Contains(err.Error(), "server response headers exceeded") {
				t.Fatalf("%d-byte header block refused for another reason: %v", tc.size, err)
			}
		}
		if dials() != 1 || p.gets != 1 {
			t.Fatalf("%d-byte block: dials/GETs %d/%d, want 1/1", tc.size, dials(), p.gets)
		}
		t.Logf("%d-byte header block: accepted=%t", tc.size, err == nil)
	}
}
