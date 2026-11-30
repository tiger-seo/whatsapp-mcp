package network

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
	"github.com/tiger-seo/whatsapp-mcp/internal/wasim"
	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
)

type denyMedia struct{}

func (denyMedia) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("probe does not allow media HTTP requests")
}

func TestDownloadDiscoveryWaitObservesCancellation(t *testing.T) {
	probeDiscoveryWait(t, 10*time.Second, func(t *testing.T, holderCtx context.Context, _ *whatsmeow.Client, stopHolder context.CancelFunc, holder, waiter <-chan error) {
		select {
		case err := <-waiter:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("waiting download returned %v, want deadline exceeded", err)
			}
		case <-time.After(500 * time.Millisecond):
			t.Error("download remained blocked after its deadline while another call held media discovery")
			stopHolder()
			_ = awaitDiscovery(t, holderCtx, "waiter after holder cancellation", waiter)
		}
		stopHolder()
		_ = awaitDiscovery(t, holderCtx, "holder after cancellation", holder)
	})
}

func TestDownloadDiscoveryWaitDrainsAfterIQTimeout(t *testing.T) {
	probeDiscoveryWait(t, 90*time.Second, func(t *testing.T, ctx context.Context, _ *whatsmeow.Client, _ context.CancelFunc, holder, waiter <-chan error) {
		started := time.Now()
		assertDiscoveryWaitHeld(t, waiter)
		if err := awaitDiscovery(t, ctx, "holder after IQ timeout", holder); !errors.Is(err, whatsmeow.ErrIQTimedOut) {
			t.Errorf("holder returned %v, want library IQ timeout", err)
		}
		if err := awaitDiscovery(t, ctx, "waiter after IQ timeout", waiter); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("waiter returned %v, want its own expired deadline", err)
		}
		t.Logf("both calls drained after %s from waiter start", time.Since(started).Round(time.Millisecond))
	})
}

func TestDownloadDiscoveryWaitDrainsAfterDisconnect(t *testing.T) {
	probeDiscoveryWait(t, 15*time.Second, func(t *testing.T, ctx context.Context, client *whatsmeow.Client, _ context.CancelFunc, holder, waiter <-chan error) {
		assertDiscoveryWaitHeld(t, waiter)
		started := time.Now()
		client.Disconnect()
		if err := awaitDiscovery(t, ctx, "holder after Disconnect", holder); err == nil {
			t.Error("disconnected holder unexpectedly succeeded")
		}
		if err := awaitDiscovery(t, ctx, "waiter after Disconnect", waiter); err == nil {
			t.Error("disconnected waiter unexpectedly succeeded")
		}
		t.Logf("both calls drained after %s from Disconnect", time.Since(started).Round(time.Millisecond))
	})
}

func assertDiscoveryWaitHeld(t *testing.T, waiter <-chan error) {
	t.Helper()
	select {
	case err := <-waiter:
		t.Fatalf("waiter returned before the holder was released: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
}

func awaitDiscovery(t *testing.T, ctx context.Context, description string, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatalf("%s did not drain: %v", description, ctx.Err())
		return nil
	}
}

func probeDiscoveryWait(t *testing.T, timeout time.Duration, check func(*testing.T, context.Context, *whatsmeow.Client, context.CancelFunc, <-chan error, <-chan error)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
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
	client.SetMediaHTTPClient(&http.Client{Transport: denyMedia{}})
	if err := client.ConnectContext(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Disconnect)
	conn, err := sim.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	holding := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	conn.SetIQHandler(func(node *waBinary.Node) *waBinary.Node {
		if node.AttrGetter().OptionalString("xmlns") == "w:m" && node.GetChildByTag("media_conn").Tag == "media_conn" {
			select {
			case holding <- struct{}{}:
			default:
			}
			<-release
		}
		return nil
	})

	start := func(callCtx context.Context) <-chan error {
		t.Helper()
		file, err := os.CreateTemp(dir, "stage-")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			defer file.Close()
			var hash, key [32]byte
			done <- client.DownloadMediaWithPathToFile(callCtx, "/synthetic?ccb=sim", hash[:], hash[:], key[:], whatsmeow.MediaImage, "", false, file)
		}()
		return done
	}
	holderCtx, stopHolder := context.WithCancel(ctx)
	defer stopHolder()
	holder := start(holderCtx)
	select {
	case <-holding:
	case err := <-holder:
		t.Fatalf("first call returned before media discovery could be held: %v", err)
	case <-ctx.Done():
		t.Fatal("simulator did not receive the first media query")
	}
	waiterCtx, stopWaiter := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stopWaiter()
	check(t, ctx, client, stopHolder, holder, start(waiterCtx))
}
