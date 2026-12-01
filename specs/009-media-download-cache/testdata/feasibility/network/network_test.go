package network

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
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

func TestDownloadDiscoveryCancellation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		want       error
		disconnect bool
	}{
		{name: "deadline", want: context.DeadlineExceeded},
		{name: "already canceled", want: context.Canceled},
		{name: "deadline before Disconnect", want: context.DeadlineExceeded, disconnect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probeDiscoveryWait(t, tc.want, tc.disconnect)
		})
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

func probeDiscoveryWait(t *testing.T, want error, disconnect bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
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

	var calls sync.WaitGroup
	defer func() {
		cancel()
		calls.Wait()
	}()
	start := func(callCtx context.Context) <-chan error {
		t.Helper()
		file, err := os.CreateTemp(dir, "stage-")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		calls.Go(func() {
			var hash, key [32]byte
			err := client.DownloadMediaWithPathToFile(callCtx, "/synthetic?ccb=sim", hash[:], hash[:], key[:], whatsmeow.MediaImage, "", false, file)
			done <- errors.Join(err, file.Close())
		})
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
	if want == context.Canceled {
		stopWaiter()
	}
	started := time.Now()
	waiter := start(waiterCtx)
	checkCtx, stopCheck := context.WithTimeout(ctx, time.Second)
	defer stopCheck()
	if err := awaitDiscovery(t, checkCtx, "waiter while holder is active", waiter); !errors.Is(err, want) {
		t.Fatalf("waiter returned %v, want %v", err, want)
	}
	select {
	case err := <-holder:
		t.Fatalf("discovery holder returned before cleanup: %v", err)
	default:
	}
	t.Logf("waiter returned in %s while the holder was active", time.Since(started).Round(time.Millisecond))
	if disconnect {
		client.Disconnect()
		if err := awaitDiscovery(t, ctx, "holder after Disconnect", holder); err == nil {
			t.Fatal("disconnected holder unexpectedly succeeded")
		}
	} else {
		stopHolder()
		if err := awaitDiscovery(t, ctx, "holder after cancellation", holder); !errors.Is(err, context.Canceled) {
			t.Fatalf("holder returned %v, want cancellation", err)
		}
	}
}
