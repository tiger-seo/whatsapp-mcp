// Package stop_test is probe F3: the real connection owner against the simulated WhatsApp server, with the scratch
// HTTP router serving sessions in the same process. It shows that closing sessions cancels a running tool, that
// the HTTP step stops within its wait, and that the owner's quiet-stop check passes with the HTTP server running
// and after it stops. Scratch harness, not production code.
package stop_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
	"github.com/tiger-seo/whatsapp-mcp/internal/wa"
	"github.com/tiger-seo/whatsapp-mcp/internal/wasim"
	h "github.com/tiger-seo/whatsapp-mcp/specs/010-http-daemon-connect/testdata/feasibility/harness"
)

const ownPhone = "490000000001"

type noNetwork struct{}

func (noNetwork) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("no version discovery in the probe")
}

type rig struct {
	t     *testing.T
	st    *store.Store
	owner interface {
		BeginStop()
		Done() <-chan struct{}
		StopError() error
		Health() wa.Health
		Snapshot() wa.Status
	}
}

// connectedOwner pairs a simulated account, takes the post-pair restart and returns a connected owner.
func connectedOwner(t *testing.T) *rig {
	t.Helper()
	// The simulated connection lives as long as the context given to Accept, so it ends with the test, not with this function.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	dir := filepath.Join(t.TempDir(), "data")
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := wasim.Start(t)
	phone, err := wasim.NewPhone(types.NewJID(ownPhone, types.DefaultUserServer), types.NewJID(ownPhone, types.HiddenUserServer))
	if err != nil {
		t.Fatal(err)
	}
	owner := wa.NewOwner(wa.OwnerConfig{
		Log:      slog.New(slog.DiscardHandler),
		Store:    st,
		Versions: wa.NewVersionProviderWithTransport(context.Background(), noNetwork{}),
		Sessions: func(cfg wa.SessionConfig) (wa.SessionHandle, error) {
			cfg.PreLoginHTTP = srv.Client()
			cfg.WebsocketHTTP = srv.Client()
			cfg.MediaHTTP = srv.Client()
			return wa.OpenSession(cfg)
		},
	})
	if err := owner.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := owner.RequestPairing(ctx); err != nil {
		t.Fatalf("request pairing: %v", err)
	}
	conn, err := srv.Accept(ctx)
	if err != nil {
		t.Fatalf("no connection: %v (failures %v)", err, srv.Failures())
	}
	if err := conn.SendPairDevice(ctx, "ref-1"); err != nil {
		t.Fatal(err)
	}
	var code string
	for code == "" {
		if snap, ok := owner.PairingSnapshot(); ok {
			code = snap.Code
		}
		select {
		case <-ctx.Done():
			t.Fatal("no QR code")
		case <-time.After(5 * time.Millisecond):
		}
	}
	link, err := phone.Scan(code)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.SendPairSuccess(ctx, phone, link); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Expect(ctx, wasim.IsPairConfirmation); err != nil {
		t.Fatalf("no pair confirmation: %v", err)
	}
	if err := conn.SendStreamError(ctx, "515"); err != nil {
		t.Fatal(err)
	}
	conn2, err := srv.Accept(ctx)
	if err != nil {
		t.Fatalf("no reconnect: %v", err)
	}
	if err := conn2.SendSuccess(ctx, phone.LID); err != nil {
		t.Fatal(err)
	}
	for !owner.Snapshot().Connected {
		select {
		case <-ctx.Done():
			t.Fatalf("not connected: %+v", owner.Snapshot())
		case <-time.After(5 * time.Millisecond):
		}
	}
	t.Cleanup(func() {
		owner.BeginStop()
		<-owner.Done()
		st.Close(context.Background())
	})
	return &rig{t: t, st: st, owner: owner}
}

// stopOwner runs the owner's stop and reads the quiet-stop result.
func (r *rig) stopOwner() (time.Duration, wa.Health, string) {
	r.t.Helper()
	if !r.owner.Snapshot().Connected {
		r.t.Errorf("the owner was not connected when the stop began: %+v", r.owner.Snapshot())
	}
	start := time.Now()
	r.owner.BeginStop()
	select {
	case <-r.owner.Done():
	case <-time.After(30 * time.Second):
		r.t.Fatal("the owner did not stop")
	}
	took := time.Since(start)
	if err := r.owner.StopError(); err != nil {
		r.t.Errorf("StopError = %v", err)
	}
	state, _, err := r.st.RunGuard(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return took, r.owner.Health(), state
}

func (r *rig) requireQuiet(health wa.Health, marker string) {
	r.t.Helper()
	if !health.QuietPassed || health.QuietReason != "" || marker != "clean" {
		r.t.Errorf("quiet check: passed=%v reason=%q marker=%q", health.QuietPassed, health.QuietReason, marker)
	}
}

// httpGoroutines counts goroutines of the scratch router, the SDK's server transport and the guarded server.
func httpGoroutines() (int, string) {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	count := 0
	var first string
	for _, block := range bytes.Split(buf, []byte("\n\n")) {
		s := string(block)
		if strings.Contains(s, "feasibility/harness.") || strings.Contains(s, "go-sdk/mcp.(*StreamableServerTransport)") || strings.Contains(s, "go-sdk/mcp.(*streamableServerConn)") {
			count++
			if first == "" {
				first = s
			}
		}
	}
	return count, first
}

func awaitNoHTTPGoroutines(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		n, first := httpGoroutines()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("%d HTTP goroutines left; first:\n%s", n, first)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func holdCall(t *testing.T, d *h.Daemon, n int) []chan error {
	t.Helper()
	d.Reader.Hold.Store(true)
	var out []chan error
	for range n {
		cs := d.Connect(t)
		c := make(chan error, 1)
		go func() { _, err := h.GetChat(context.Background(), cs); c <- err }()
		<-d.Reader.Started
		out = append(out, c)
	}
	return out
}

// The production order: the HTTP step first, then the owner.
func TestHTTPStopThenOwnerStop(t *testing.T) {
	const rounds = 5
	for i := range rounds {
		// One simulator at a time: each round is a subtest so its simulator closes before the next starts.
		t.Run(fmt.Sprintf("round %d", i+1), func(t *testing.T) { httpThenOwner(t, i+1) })
	}
}

func httpThenOwner(t *testing.T, round int) {
	{
		r := connectedOwner(t)
		d := h.Start(t, h.ProductionLimits())
		calls := holdCall(t, d, 2)
		idle := d.Connect(t)
		_ = idle
		start := time.Now()
		clean := d.Stop(5 * time.Second)
		httpTook := time.Since(start)
		for _, c := range calls {
			select {
			case err := <-c:
				if err == nil {
					t.Error("a held call succeeded after the stop")
				}
			case <-time.After(5 * time.Second):
				t.Error("a held call was not ended by the stop")
			}
		}
		took, health, marker := r.stopOwner()
		t.Logf("round %d: HTTP stop %s (clean %v, cancelled %d), owner stop %s, quiet passed %v, marker %s", round, httpTook.Round(time.Millisecond), clean, d.Reader.Cancelled.Load(), took.Round(time.Millisecond), health.QuietPassed, marker)
		if !clean || httpTook > 5*time.Second || d.Reader.Cancelled.Load() != 2 {
			t.Errorf("HTTP stop clean=%v in %s, cancelled %d", clean, httpTook, d.Reader.Cancelled.Load())
		}
		r.requireQuiet(health, marker)
		awaitNoHTTPGoroutines(t)
		if d.LatchFired() {
			t.Error("SDK error latch fired")
		}
	}
}

// The owner's stop while the HTTP server and its sessions are still running: the check must not count them.
func TestOwnerStopWithHTTPServerRunning(t *testing.T) {
	r := connectedOwner(t)
	d := h.Start(t, h.ProductionLimits())
	calls := holdCall(t, d, 2)
	took, health, marker := r.stopOwner()
	t.Logf("owner stop with the HTTP server running: %s, quiet passed %v, reason %q, marker %s, sessions %d", took.Round(time.Millisecond), health.QuietPassed, health.QuietReason, marker, d.SessionCount())
	r.requireQuiet(health, marker)
	if d.SessionCount() != 2 {
		t.Errorf("sessions = %d", d.SessionCount())
	}
	if !d.Stop(5 * time.Second) {
		t.Error("HTTP stop was not clean")
	}
	for _, c := range calls {
		<-c
	}
	awaitNoHTTPGoroutines(t)
}

// A handler that ignores cancellation: the HTTP step returns at its 5 s wait, the owner still stops within its own
// bound and passes, and the late handler ends cleanly when it is finally released.
func TestHandlerIgnoringCancellation(t *testing.T) {
	r := connectedOwner(t)
	d := h.Start(t, h.ProductionLimits())
	d.Reader.IgnoreCancel.Store(true)
	calls := holdCall(t, d, 1)
	start := time.Now()
	clean := d.Stop(5 * time.Second)
	httpTook := time.Since(start)
	t.Logf("HTTP stop with a handler that ignores cancellation: %s, clean %v", httpTook.Round(10*time.Millisecond), clean)
	if clean || httpTook < 4900*time.Millisecond || httpTook > 6*time.Second {
		t.Errorf("clean=%v after %s", clean, httpTook)
	}
	took, health, marker := r.stopOwner()
	t.Logf("owner stop after the late HTTP step: %s, quiet passed %v, marker %s", took.Round(time.Millisecond), health.QuietPassed, marker)
	r.requireQuiet(health, marker)
	if took > 10*time.Second {
		t.Errorf("owner stop took %s, over its own 10 s bound", took)
	}
	d.Reader.Release <- struct{}{}
	select {
	case <-calls[0]:
	case <-time.After(5 * time.Second):
		t.Error("the late handler never returned")
	}
	d.WaitSessionsClosed()
	awaitNoHTTPGoroutines(t)
}
