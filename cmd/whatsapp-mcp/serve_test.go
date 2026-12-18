package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
	"github.com/tiger-seo/whatsapp-mcp/internal/token"
	"github.com/tiger-seo/whatsapp-mcp/internal/wa"
)

// listeningLine marks the one line that says where serve listens.
const listeningLine = "http listening"

// freeAddress is a loopback address nothing listens on. Port 0 is not a listen setting.
func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// withListen gives a serve command an address of its own; other commands take their arguments as they are.
func withListen(t *testing.T, kind string, args ...string) []string {
	t.Helper()
	if kind == "serve" {
		args = append(args, "--listen", freeAddress(t))
	}
	return args
}

// serveRun is serve running in the test process.
type serveRun struct {
	*shellRun
	signals chan os.Signal
	addr    string
	exited  atomic.Bool
}

// startServe runs serve on a free address. The test's cleanup stops it if the test did not.
func startServe(t *testing.T, dir string, args ...string) *serveRun {
	t.Helper()
	r := &serveRun{signals: make(chan os.Signal, 2), addr: freeAddress(t)}
	r.shellRun = startShell(t, "serve", r.signals, nil, append([]string{"--data-dir", dir, "--listen", r.addr}, args...)...)
	t.Cleanup(func() {
		if r.exited.Load() {
			return
		}
		r.signals <- os.Interrupt
		select {
		case <-r.done:
		case <-time.After(15 * time.Second):
			t.Error("serve did not stop")
		}
	})
	return r
}

func (r *serveRun) exit(t *testing.T, within time.Duration) int {
	t.Helper()
	code := r.waitExit(t, within)
	r.exited.Store(true)
	return code
}

// waitServing waits for the line that says where serve listens.
func (r *serveRun) waitServing(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(r.diagnostics(), listeningLine) {
		select {
		case code := <-r.done:
			r.exited.Store(true)
			t.Fatalf("serve exited with %d before listening\n%s", code, r.diagnostics())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve is not listening\n%s", r.diagnostics())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readToken(t *testing.T, dir string) string {
	t.Helper()
	value, err := token.Load(dir)
	if err != nil {
		t.Fatalf("the token file: %v", err)
	}
	return value
}

type tokenTransport struct {
	token string
	base  http.RoundTripper
}

func (a tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+a.token)
	return a.base.RoundTrip(r)
}

// connectServe connects an SDK client to a running serve with the token from its data directory.
func connectServe(t *testing.T, addr, value string) *sdk.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "serve-test", Version: "1"}, nil).Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint: "http://" + addr + "/mcp", HTTPClient: &http.Client{Transport: tokenTransport{value, tr}},
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func wantListening(t *testing.T, addr string, listening bool) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err == nil {
		_ = c.Close()
	}
	if (err == nil) != listening {
		t.Errorf("listening on %s = %v, want %v", addr, err == nil, listening)
	}
}

// The first start of an unpaired directory creates the token, says where it listens, serves the local reads and
// contacts nothing. The next start uses the same token.
func TestServeFirstStart(t *testing.T) {
	dir := privateDir(t)
	var dials atomic.Int64
	withRealOwnerSeam(t, refusedRealSessionFactory(&dials))
	var first string
	for start := range 2 {
		r := startServe(t, dir)
		r.waitServing(t)
		value := readToken(t, dir)
		if start == 0 {
			first = value
		} else if value != first {
			t.Error("the second start replaced the token")
		}
		cs := connectServe(t, r.addr, value)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		list, err := cs.ListTools(ctx, nil)
		if err != nil || len(list.Tools) != 12 {
			t.Fatalf("tools: %v, %v", list, err)
		}
		result, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "list_chats", Arguments: map[string]any{}})
		if err != nil || result.IsError {
			t.Fatalf("an offline read: %+v, %v", result, err)
		}
		_ = cs.Close()
		r.signals <- os.Interrupt
		if code := r.exit(t, 20*time.Second); code != exitOK {
			t.Fatalf("exit %d\n%s", code, r.diagnostics())
		}
		log := r.diagnostics()
		lines := 0
		for line := range strings.SplitSeq(log, "\n") {
			if strings.Contains(line, listeningLine) {
				lines++
				if !strings.Contains(line, r.addr) {
					t.Errorf("the line does not name the address: %s", line)
				}
			}
		}
		if lines != 1 {
			t.Errorf("%d listening lines\n%s", lines, log)
		}
		if strings.Contains(log, value) || r.output() != "" {
			t.Errorf("the token was printed, or stdout was written: %q\n%s", r.output(), log)
		}
		wantListening(t, r.addr, false)
		requireReleasedLock(t, dir)
	}
	if n := dials.Load(); n != 0 {
		t.Errorf("an unpaired serve tried to connect %d times", n)
	}
}

func TestServeStartupRefusals(t *testing.T) {
	type refusal struct {
		args []string
		// prepare changes the data directory and returns what must be unchanged afterwards.
		prepare func(t *testing.T, dir string) []byte
		code    int
		names   string
	}
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	writeToken := func(t *testing.T, dir, content string) []byte {
		t.Helper()
		if _, err := token.Create(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(token.Path(dir), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return []byte(content)
	}
	readBack := func(t *testing.T, dir string) []byte {
		t.Helper()
		data, err := os.ReadFile(token.Path(dir))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	cases := map[string]refusal{
		"every address":      {args: []string{"--listen", "0.0.0.0:8000"}, code: exitUsage, names: "listen"},
		"every IPv6 address": {args: []string{"--listen", "[::]:8000"}, code: exitUsage, names: "listen"},
		"a LAN address":      {args: []string{"--listen", "192.168.1.10:8000"}, code: exitUsage, names: "listen"},
		"a host name":        {args: []string{"--listen", "example.com:8000"}, code: exitUsage, names: "listen"},
		"port 0":             {args: []string{"--listen", "127.0.0.1:0"}, code: exitUsage, names: "listen"},
		"connect":            {args: []string{"--connect", "http://127.0.0.1:8000/mcp"}, code: exitUsage, names: "connect"},
		"an address in use":  {args: []string{"--listen", held.Addr().String()}, code: exitError, names: held.Addr().String()},
		"an invalid token": {code: exitError, names: "token", prepare: func(t *testing.T, dir string) []byte {
			return writeToken(t, dir, "not a token\n")
		}},
		"a token with a second link": {code: exitError, names: "token", prepare: func(t *testing.T, dir string) []byte {
			if _, err := token.Create(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(token.Path(dir), token.Path(dir)+".second"); err != nil {
				t.Skipf("no hard links here: %v", err)
			}
			return readBack(t, dir)
		}},
		"a readable token": {code: exitError, names: "token", prepare: func(t *testing.T, dir string) []byte {
			if runtime.GOOS == "windows" {
				t.Skip("a Unix permission case; internal/token covers Windows access lists")
			}
			if _, err := token.Create(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(token.Path(dir), 0o644); err != nil {
				t.Fatal(err)
			}
			return readBack(t, dir)
		}},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			dir := privateDir(t)
			// A saved identity makes a started owner try to connect, and leaves the store at the current schema.
			seedSavedIdentity(t, dir)
			var want []byte
			if test.prepare != nil {
				want = test.prepare(t, dir)
			}
			var dials atomic.Int64
			withRealOwnerSeam(t, refusedRealSessionFactory(&dials))
			args := test.args
			if len(args) == 0 || args[0] != "--listen" {
				args = append([]string{"--listen", freeAddress(t)}, args...)
			}
			signals := make(chan os.Signal, 2)
			pr := startShell(t, "serve", signals, nil, append([]string{"--data-dir", dir}, args...)...)
			var code int
			select {
			case code = <-pr.done:
			case <-time.After(5 * time.Second):
				signals <- os.Interrupt
				pr.waitExit(t, 20*time.Second)
				t.Fatalf("serve did not refuse within 5s\n%s", pr.diagnostics())
			}
			if code != test.code || !strings.Contains(pr.diagnostics(), test.names) || pr.output() != "" {
				t.Errorf("exit %d, want %d naming %q; stdout %q\n%s", code, test.code, test.names, pr.output(), pr.diagnostics())
			}
			if strings.Contains(pr.diagnostics(), listeningLine) {
				t.Error("a refused start said it was listening")
			}
			if n := dials.Load(); n != 0 {
				t.Errorf("%d connection attempts", n)
			}
			if test.prepare != nil {
				if got := readBack(t, dir); string(got) != string(want) {
					t.Error("the token file was changed")
				}
			} else if _, err := os.Lstat(token.Path(dir)); test.code == exitUsage && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a usage error created the token: %v", err)
			}
			requireReleasedLock(t, dir)
		})
	}
}

func TestServeStopsOnSignals(t *testing.T) {
	for name, sig := range map[string]os.Signal{"interrupt": os.Interrupt, "terminate": syscall.SIGTERM} {
		t.Run(name, func(t *testing.T) {
			dir := privateDir(t)
			seedSavedIdentity(t, dir)
			var dials atomic.Int64
			withRealOwnerSeam(t, refusedRealSessionFactory(&dials))
			r := startServe(t, dir)
			r.waitServing(t)
			cs := connectServe(t, r.addr, readToken(t, dir))
			r.signals <- sig
			if code := r.exit(t, 20*time.Second); code != exitOK {
				t.Fatalf("exit %d\n%s", code, r.diagnostics())
			}
			_ = cs
			// The existing stop order runs to its end: the check of the quiet stop passes.
			if log := r.diagnostics(); !strings.Contains(log, "quiet_stop_passed") || strings.Contains(log, "run_guard_recovery_required") {
				t.Errorf("not a quiet stop:\n%s", log)
			}
			wantListening(t, r.addr, false)
			requireReleasedLock(t, dir)
		})
	}
}

// The signals a real process receives on Unix. Windows has its own test.
func TestServeProcessStopsOnUnixSignals(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("see the Windows test")
	}
	for _, sig := range []string{"interrupt", "terminate"} {
		t.Run(sig, func(t *testing.T) { testServeProcessStop(t, sig) })
	}
}

func testServeProcessStop(t *testing.T, sig string) {
	t.Helper()
	dir, addr := privateDir(t), freeAddress(t)
	p := start(t, false, childEnv(), "serve", "--data-dir", dir, "--listen", addr)
	p.waitFor(t, listeningLine, 10*time.Second)
	connectServe(t, addr, readToken(t, dir))
	if err := sendStop(p.cmd.Process, sig); err != nil {
		t.Fatalf("sending %s: %v", sig, err)
	}
	p.expectExit(t, exitOK, 15*time.Second)
	if p.stdout.String() != "" {
		t.Errorf("stdout: %q", p.stdout)
	}
	requireReleasedLock(t, dir)
}

// switchWriter is a stderr that can start to fail.
type switchWriter struct {
	buf    syncBuffer
	broken atomic.Bool
}

func (w *switchWriter) Write(p []byte) (int, error) {
	if w.broken.Load() {
		return 0, io.ErrClosedPipe
	}
	return w.buf.Write(p)
}

// Each failure that stops embedded stdio stops serve too, with exit 1.
func TestServeStopsOnFailures(t *testing.T) {
	// run starts serve with a scripted owner, lets it listen and then causes the failure.
	run := func(t *testing.T, so *scriptedOwner, stderr io.Writer, log func() string, fail func(value, addr string)) {
		t.Helper()
		withScriptedShellOwner(t, so)
		signals := make(chan os.Signal, 2)
		withTestLifecycleSignals(t, signals)
		dir, addr := privateDir(t), freeAddress(t)
		done := make(chan int, 1)
		var stdout syncBuffer
		go func() {
			done <- runServeCommand(dir, addr, &stdout, stderr)
		}()
		deadline := time.Now().Add(10 * time.Second)
		for !strings.Contains(log(), listeningLine) {
			select {
			case code := <-done:
				t.Fatalf("serve exited with %d before listening\n%s", code, log())
			default:
			}
			if time.Now().After(deadline) {
				signals <- os.Interrupt
				<-done
				t.Fatalf("serve is not listening\n%s", log())
			}
			time.Sleep(10 * time.Millisecond)
		}
		fail(readToken(t, dir), addr)
		select {
		case code := <-done:
			if code != exitError || stdout.String() != "" {
				t.Errorf("exit %d, stdout %q\n%s", code, stdout.String(), log())
			}
		case <-time.After(20 * time.Second):
			signals <- os.Interrupt
			<-done
			t.Fatalf("the failure did not stop serve\n%s", log())
		}
		if so.beginN.Load() == 0 {
			t.Error("the owner was not stopped through the normal stop")
		}
		wantListening(t, addr, false)
		requireReleasedLock(t, dir)
	}
	plain := func(t *testing.T, so *scriptedOwner, fail func()) {
		var stderr syncBuffer
		run(t, so, &stderr, stderr.String, func(string, string) { fail() })
	}

	t.Run("device storage fault", func(t *testing.T) {
		so := newScriptedOwner()
		plain(t, so, func() {
			so.mu.Lock()
			so.health.StorageFault = true
			so.mu.Unlock()
			so.setPhase(wa.PhaseStorageFailed, wa.Status{})
		})
	})
	t.Run("terminal ingest failure", func(t *testing.T) {
		so := newScriptedOwner()
		so.terminal = make(chan struct{})
		plain(t, so, func() {
			so.mu.Lock()
			so.health.IngestFailed = true
			so.mu.Unlock()
			close(so.terminal)
		})
	})
	t.Run("tool store failure", func(t *testing.T) {
		previous := toolStoreFailureSignal
		t.Cleanup(func() { toolStoreFailureSignal = previous })
		latch := make(chan struct{})
		var once sync.Once
		toolStoreFailureSignal = func(*store.Store) <-chan struct{} { return latch }
		plain(t, newScriptedOwner(), func() { once.Do(func() { close(latch) }) })
	})
	t.Run("SDK internal error", func(t *testing.T) {
		previous := newSDKLatch
		t.Cleanup(func() { newSDKLatch = previous })
		made := make(chan *mcp.SDKErrorLatch, 1)
		newSDKLatch = func() *mcp.SDKErrorLatch {
			l := mcp.NewSDKErrorLatch()
			made <- l
			return l
		}
		plain(t, newScriptedOwner(), func() {
			select {
			case l := <-made:
				l.Logger().Log(context.Background(), slog.LevelError, "synthetic internal error")
			case <-time.After(5 * time.Second):
				t.Error("no server was built")
			}
		})
	})
	t.Run("diagnostics failure", func(t *testing.T) {
		stderr := &switchWriter{}
		run(t, newScriptedOwner(), stderr, stderr.buf.String, func(value, addr string) {
			cs := connectServe(t, addr, value)
			stderr.broken.Store(true)
			// A refused call makes an audit record, which has to be written.
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = cs.CallTool(ctx, &sdk.CallToolParams{Name: "get_chat", Arguments: map[string]any{}})
		})
	})
}

func runServeCommand(dir, addr string, stdout, stderr io.Writer) int {
	return run([]string{"serve", "--data-dir", dir, "--listen", addr}, strings.NewReader(""), stdout, stderr, nil)
}
