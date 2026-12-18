package main

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/lock"
	"github.com/tiger-seo/whatsapp-mcp/internal/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/media"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
	"github.com/tiger-seo/whatsapp-mcp/internal/wa"
	"github.com/tiger-seo/whatsapp-mcp/internal/wasim"
	"go.mau.fi/whatsmeow/types"
)

// stopRuns is how many consecutive stops of each kind must all pass.
func stopRuns() int {
	if os.Getenv("WA_MEASURE") == "1" {
		return 50
	}
	return 10
}

var stopPeerLID = types.NewJID("100000000077", types.HiddenUserServer)

// linkedAccount is a saved identity whose commands connect to a simulated account.
type linkedAccount struct {
	dir    string
	srv    *wasim.Server
	sim    *wasim.SendSim
	owners chan wa.Owner
}

func newLinkedAccount(t *testing.T) *linkedAccount {
	t.Helper()
	a := &linkedAccount{dir: privateDir(t), owners: make(chan wa.Owner, 1)}
	seedSavedIdentity(t, a.dir)
	a.srv = wasim.Start(t)
	a.sim = a.srv.EnableSend()
	a.sim.Register(types.NewJID("491511000001", types.DefaultUserServer), stopPeerLID)
	withRealOwnerSeam(t, func(cfg wa.SessionConfig) (wa.SessionHandle, error) {
		cfg.PreLoginHTTP, cfg.WebsocketHTTP, cfg.MediaHTTP = a.srv.Client(), a.srv.Client(), a.srv.Client()
		return wa.OpenSession(cfg)
	})
	previous, limits := newOwner, sendLimits
	t.Cleanup(func() { newOwner, sendLimits = previous, limits })
	// The limits of one process would otherwise count the sends of every run.
	sendLimits = sync.OnceValue(func() *media.Limits { return media.NewLimits(sendClock) })
	newOwner = func(deps ownerDeps) (*ownerHandle, error) {
		oh, err := productionOwner(deps)
		if err == nil {
			a.owners <- oh.owner
		}
		return oh, err
	}
	return a
}

// connect lets the command's owner log in and waits until it is connected.
func (a *linkedAccount) connect(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	var owner wa.Owner
	select {
	case owner = <-a.owners:
	case <-ctx.Done():
		t.Fatal("no owner was built")
	}
	conn, err := a.srv.Accept(ctx)
	if err != nil {
		t.Fatalf("the command did not connect: %v", err)
	}
	if err := conn.SendSuccess(ctx, types.NewJID("490000000001", types.HiddenUserServer)); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			if _, err := conn.Recv(context.Background()); err != nil {
				return
			}
		}
	}()
	for !owner.Snapshot().Connected {
		if ctx.Err() != nil {
			t.Fatal("the owner did not connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// stopSteps notes the stop steps in the order they ran and how long each took.
type stopSteps struct {
	mu    sync.Mutex
	names []string
	took  map[string]time.Duration
}

// observe waits until serving has registered its step, which is the last one, and wraps every step.
func (s *stopSteps) observe(t *testing.T, lc *lifecycle) {
	t.Helper()
	s.took = map[string]time.Duration{}
	deadline := time.Now().Add(5 * time.Second)
	for {
		lc.mu.Lock()
		if slices.ContainsFunc(lc.steps, func(step stopStep) bool { return step.name == "http" }) {
			break
		}
		lc.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("serve registered no stop of its HTTP service")
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer lc.mu.Unlock()
	for i, step := range lc.steps {
		lc.steps[i].stop = func(ctx context.Context) error {
			started := time.Now()
			s.mu.Lock()
			s.names = append(s.names, step.name)
			s.mu.Unlock()
			err := step.stop(ctx)
			s.mu.Lock()
			s.took[step.name] = time.Since(started)
			s.mu.Unlock()
			return err
		}
	}
}

// stoppingCommand is a command of the linked account, with the means to stop it.
type stoppingCommand struct {
	signals    chan os.Signal
	lifecycles chan *lifecycle
	done       chan int
	log        syncBuffer
}

// start runs a command in the test process. The cleanup stops it if the test did not; release, which may be nil,
// lets go of whatever the test holds.
func (a *linkedAccount) start(t *testing.T, stdin io.Reader, stdout io.Writer, release func(), args ...string) *stoppingCommand {
	t.Helper()
	c := &stoppingCommand{signals: make(chan os.Signal, 2), lifecycles: make(chan *lifecycle, 1), done: make(chan int, 1)}
	previous := lifecycleFactory
	t.Cleanup(func() { lifecycleFactory = previous })
	lifecycleFactory = func(logger *slog.Logger) *lifecycle {
		lc := newLifecycleWith(logger, c.signals, func(int) {}, shutdownTimeout)
		c.lifecycles <- lc
		return lc
	}
	args = append(args, "--data-dir", a.dir, "--send-allowed-recipients", "*", "--log-level", "debug")
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		c.done <- run(args, stdin, stdout, &c.log, nil)
	}()
	t.Cleanup(func() {
		if release != nil {
			release()
		}
		select {
		case <-returned:
			return
		default:
		}
		c.signals <- os.Interrupt
		select {
		case <-returned:
		case <-time.After(30 * time.Second):
			t.Error("the command did not stop")
		}
	})
	return c
}

// wantQuietExit waits for the exit and checks that the stop was clean: the quiet check passed, nothing was left
// for recovery and the data directory is free.
func (a *linkedAccount) wantQuietExit(t *testing.T, c *stoppingCommand, requested time.Time) {
	t.Helper()
	var code int
	select {
	case code = <-c.done:
	case <-time.After(30 * time.Second):
		t.Fatalf("the command did not exit\n%s", c.log.String())
	}
	if took := time.Since(requested); took >= serveShutdownTimeout {
		t.Errorf("the stop took %v", took)
	}
	log := c.log.String()
	if code != exitOK {
		t.Errorf("exit %d\n%s", code, log)
	}
	if !strings.Contains(log, "quiet_stop_passed") || strings.Contains(log, "run_guard_recovery_required") || strings.Contains(log, "shutdown timed out") {
		t.Errorf("the stop was not quiet and in time:\n%s", log)
	}
	requireReleasedLock(t, a.dir)
	st, err := store.Open(context.Background(), a.dir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(context.Background())
	if state, _, err := st.RunGuard(context.Background()); err != nil || state != "clean" {
		t.Errorf("run marker = %q, %v; want clean", state, err)
	}
}

// historyRows counts what the local history holds.
func historyRows(t *testing.T, dir string) (chats, messages int) {
	t.Helper()
	// A plain path: a repeated subtest's directory has a '#', which would end the path of a file: URI.
	db, err := sql.Open("sqlite", dbPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow("SELECT (SELECT count(*) FROM chats), (SELECT count(*) FROM messages)").Scan(&chats, &messages); err != nil {
		t.Fatal(err)
	}
	return chats, messages
}

// servingClients is serve on a linked account, connected, with two HTTP sessions.
type servingClients struct {
	*stoppingCommand
	addr          string
	first, second *sdk.ClientSession
	steps         stopSteps
}

func (a *linkedAccount) serve(t *testing.T, release func()) *servingClients {
	t.Helper()
	s := &servingClients{addr: freeAddress(t)}
	var stdout syncBuffer
	s.stoppingCommand = a.start(t, strings.NewReader(""), &stdout, release, "serve", "--listen", s.addr)
	a.connect(t)
	s.steps.observe(t, <-s.lifecycles)
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(s.log.String(), listeningLine); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("serve is not listening\n%s", s.log.String())
		}
	}
	value := readToken(t, a.dir)
	s.first, s.second = connectServe(t, s.addr, value), connectServe(t, s.addr, value)
	return s
}

// call sends a tool call from the first session and reports whether it succeeded.
func (s *servingClients) call(t *testing.T, name string, arguments map[string]any) <-chan bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	succeeded := make(chan bool, 1)
	go func() {
		result, err := s.first.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: arguments})
		succeeded <- err == nil && !result.IsError
	}()
	return succeeded
}

// stopped requests the stop and checks everything a stop of serve must do.
func (s *servingClients) stopped(t *testing.T, a *linkedAccount, succeeded <-chan bool) {
	t.Helper()
	requested := time.Now()
	s.signals <- os.Interrupt
	a.wantQuietExit(t, s.stoppingCommand, requested)
	want := []string{"http", "downloads", "owner", "send directories", "store", "lock"}
	s.steps.mu.Lock()
	names := slices.Clone(s.steps.names)
	s.steps.mu.Unlock()
	if !slices.Equal(names, want) {
		t.Errorf("stop steps ran as %v, want %v", names, want)
	}
	wantListening(t, s.addr, false)
	select {
	case ok := <-succeeded:
		if ok {
			t.Error("the call in flight succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Error("the client's call did not end")
	}
}

// heldReads makes the next command's get_chat wait. It returns at the cancellation only once release is called.
func heldReads(t *testing.T) (reader *stdioHeldReader, release func()) {
	t.Helper()
	reader = &stdioHeldReader{entered: make(chan struct{}), cancelled: make(chan struct{}), release: make(chan struct{})}
	previous := stdioToolReader
	t.Cleanup(func() { stdioToolReader = previous })
	stdioToolReader = func(st *store.Store) mcp.ChatContactReader {
		reader.ChatContactReader = st.ToolReader()
		return reader
	}
	return reader, sync.OnceFunc(func() { close(reader.release) })
}

func TestServeStopWithACallInFlight(t *testing.T) {
	for range stopRuns() {
		if !t.Run("run", func(t *testing.T) {
			a := newLinkedAccount(t)
			reader, release := heldReads(t)
			release() // The handler returns as soon as it is cancelled.
			s := a.serve(t, nil)
			succeeded := s.call(t, "get_chat", map[string]any{"chat_jid": "1@lid"})
			awaitStdio(t, reader.entered, "the call")
			select {
			case <-reader.cancelled:
				t.Fatal("the call was cancelled before the stop")
			default:
			}
			s.stopped(t, a, succeeded)
			awaitStdio(t, reader.cancelled, "the cancellation")
			if took := s.steps.took["http"]; took >= 5*time.Second {
				t.Errorf("the HTTP step took %v for a handler that obeys cancellation", took)
			}
		}) {
			return
		}
	}
}

// A handler that ignores cancellation holds the HTTP step for its bound only; the rest of the stop runs, and the
// lock stays held until then.
func TestServeStopWithAHandlerThatIgnoresCancellation(t *testing.T) {
	for range stopRuns() {
		if !t.Run("run", func(t *testing.T) {
			a := newLinkedAccount(t)
			reader, release := heldReads(t)
			s := a.serve(t, release)
			succeeded := s.call(t, "get_chat", map[string]any{"chat_jid": "1@lid"})
			awaitStdio(t, reader.entered, "the call")
			held := make(chan struct{})
			go func() {
				defer close(held)
				<-reader.cancelled
				time.Sleep(time.Second)
				if l, err := lock.Acquire(a.dir); err == nil {
					_ = l.Release()
					t.Error("the lock was released while the stop was waiting for the handler")
				}
			}()
			s.stopped(t, a, succeeded)
			awaitStdio(t, held, "the lock check")
			if took := s.steps.took["http"]; took < 5*time.Second || took > 7*time.Second {
				t.Errorf("the HTTP step took %v, want its 5 s bound", took)
			}
			release()
		}) {
			return
		}
	}
}

// sendToPeer is the send that the simulated account holds.
func sendToPeer() map[string]any {
	return map[string]any{"recipient": stopPeerLID.String(), "message": "held at the stop"}
}

// stdioHistoryAfterAHeldSend stops an embedded stdio command while the account holds a send, and returns what its
// local history holds.
func stdioHistoryAfterAHeldSend(t *testing.T) (chats, messages int) {
	t.Helper()
	t.Run("stdio", func(t *testing.T) {
		a := newLinkedAccount(t)
		hold := a.sim.Hold(wasim.StepAck)
		t.Cleanup(hold.Release)
		p := newStdioPeer(t)
		c := a.start(t, p.stdin, p.stdout, p.close, "stdio")
		a.connect(t)
		p.initialize(t)
		p.send(t, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"send_message","arguments":{"recipient":"`+stopPeerLID.String()+`","message":"held at the stop"}}}`)
		awaitStdio(t, hold.Reached(), "the send")
		requested := time.Now()
		c.signals <- os.Interrupt
		a.wantQuietExit(t, c, requested)
		chats, messages = historyRows(t, a.dir)
		t.Logf("stdio leaves %d chats and %d messages", chats, messages)
	})
	return chats, messages
}

func TestServeStopWhileTheAccountHoldsASend(t *testing.T) {
	chats, messages := stdioHistoryAfterAHeldSend(t)
	if t.Failed() {
		return
	}
	for range stopRuns() {
		if !t.Run("run", func(t *testing.T) {
			a := newLinkedAccount(t)
			hold := a.sim.Hold(wasim.StepAck)
			t.Cleanup(hold.Release)
			s := a.serve(t, nil)
			succeeded := s.call(t, "send_message", sendToPeer())
			awaitStdio(t, hold.Reached(), "the send")
			s.stopped(t, a, succeeded)
			t.Logf("stop steps: http %v, owner %v", s.steps.took["http"], s.steps.took["owner"])
			if gotChats, gotMessages := historyRows(t, a.dir); gotChats != chats || gotMessages != messages {
				t.Errorf("history holds %d chats and %d messages, stdio leaves %d and %d", gotChats, gotMessages, chats, messages)
			}
		}) {
			return
		}
	}
}
