package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/tiger-seo/whatsapp-mcp/internal/buildinfo"
	"github.com/tiger-seo/whatsapp-mcp/internal/config"
	"github.com/tiger-seo/whatsapp-mcp/internal/lock"
	"github.com/tiger-seo/whatsapp-mcp/internal/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/media"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
	"github.com/tiger-seo/whatsapp-mcp/internal/wa"
)

// runVersion prints the build information. It reads no configuration and touches no files, so it works
// whatever state the environment is in.
func runVersion(cmd *command, args []string, s *streams) int {
	if _, code, ok := parseFlags(cmd, args, s); !ok {
		return code
	}
	info := buildinfo.Get()
	fmt.Fprintf(s.stdout, "whatsapp-mcp %s\ncommit:  %s\nbuilt:   %s\ngo:      %s\ntarget:  %s\n",
		info.Version, info.Commit, info.Date, info.GoVersion, info.Target)
	return exitOK
}

// runStatus prints the offline local snapshot. It never connects, discovers a version, pairs,
// migrates or repairs, and it creates nothing for storage that does not exist.
func runStatus(cmd *command, args []string, s *streams) int {
	cfg, _, code, ok := loadStartup(cmd, args, s)
	if !ok {
		return code
	}
	snap, code, ok := statusSnapshot(cfg, s)
	if !ok {
		return code
	}
	fmt.Fprintf(s.stdout, "connected: false\nlogged_in: %t\npairing_required: false\nwa_version: %s (bundled; not refreshed)\n",
		snap.IdentityPresent, wa.BundledVersion())
	if snap.IdentityPresent {
		fmt.Fprintln(s.stderr, "Offline snapshot; saved credentials have not been verified with WhatsApp.")
	}
	if snap.Unsafe {
		fmt.Fprintln(s.stderr, "whatsapp-mcp: status: the storage is in an unsafe or unknown run state; offline recovery is required before any connection (start it with pair)")
		return exitError
	}
	return exitOK
}

// statusSnapshot observes the local storage. Absent storage is the empty snapshot and creates
// nothing. A lock held by another process is reported with its PID and the database is not read.
// Present storage is inspected under the normal owner lock, taken without creating a lock file
// unless a database already exists.
func statusSnapshot(cfg *config.Config, s *streams) (store.Inspection, int, bool) {
	dir := cfg.DataDir
	fail := func(err error) (store.Inspection, int, bool) {
		var he *lock.HeldError
		if !errors.As(err, &he) {
			var de *config.DataDirError
			if !errors.As(err, &de) && !errors.Is(err, store.ErrUnsafeStorage) && !isStoreError(err) {
				err = &config.DataDirError{Dir: dir, Err: err}
			}
		}
		fmt.Fprintln(s.stderr, config.FormatError(err))
		return store.Inspection{}, exitError, false
	}
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return store.Inspection{}, exitOK, true
		}
		return fail(&config.DataDirError{Dir: dir, Err: err})
	}
	if err := private.CheckDir(dir); err != nil {
		return fail(&config.DataDirError{Dir: dir, Err: err})
	}
	l, err := lock.AcquireExisting(dir)
	if errors.Is(err, fs.ErrNotExist) {
		present, perr := store.ArtifactsPresent(dir)
		if perr != nil {
			return fail(perr)
		}
		if !present {
			return store.Inspection{}, exitOK, true
		}
		// A database without a lock file: take the normal lock, which only adds lock metadata.
		l, err = lock.Acquire(dir)
	}
	if err != nil {
		return fail(err)
	}
	defer l.Release()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	snap, err := store.Inspect(ctx, dir)
	if err != nil {
		fmt.Fprintln(s.stderr, "whatsapp-mcp: "+err.Error())
		return store.Inspection{}, exitError, false
	}
	return snap, exitOK, true
}

// isStoreError reports whether err is one of the store's own classified errors, which carry their
// own text.
func isStoreError(err error) bool {
	var se *store.StorageError
	var sc *store.SchemaError
	return errors.As(err, &se) || errors.As(err, &sc)
}

// ownerDeps carries what the owner construction needs from the running command.
type ownerDeps struct {
	ctx   context.Context
	log   *slog.Logger
	store *store.Store
	// shell enables the bounded saved-session startup budget (stdio/serve); pair keeps its single
	// attempt.
	shell bool
	// reconcileFrom is where an unfinished startup LID reconciliation stopped; nil when it completed.
	reconcileFrom *wa.LIDCursor

	// discoveryTransport and sessionFactory are test seams; nil uses the approved defaults.
	discoveryTransport http.RoundTripper
	sessionFactory     wa.SessionFactory
}

// ownerHandle bundles the owner with its lifecycle wiring.
type ownerHandle struct {
	owner wa.Owner
	// refreshDone closes when the version scheduler has returned; nil for a synthetic owner.
	refreshDone <-chan struct{}
}

// ownerSeam carries synthetic dependencies for tests; it is nil outside tests.
type ownerSeamConfig struct {
	discoveryRoundTripper http.RoundTripper
	sessionFactory        wa.SessionFactory
}

var ownerSeam *ownerSeamConfig

// productionOwner builds the real connection owner: a bounded version provider and the pinned
// adapter, with any synthetic test transports.
func productionOwner(deps ownerDeps) (*ownerHandle, error) {
	provider := wa.NewVersionProvider(deps.ctx)
	if ownerSeam != nil && ownerSeam.discoveryRoundTripper != nil {
		provider = wa.NewVersionProviderWithTransport(deps.ctx, ownerSeam.discoveryRoundTripper)
	}
	var sessions wa.SessionFactory
	if ownerSeam != nil && ownerSeam.sessionFactory != nil {
		sessions = ownerSeam.sessionFactory
	}
	owner := wa.NewOwner(productionOwnerConfig(deps, provider, sessions))
	// One owner-lifetime scheduler refreshes the candidate every six hours. It ends when the
	// command's context is cancelled and is joined by the owner stop step, before the store closes.
	refreshDone := make(chan struct{})
	go func() {
		defer close(refreshDone)
		provider.RunRefresh(func(err error) {
			deps.log.Warn("version refresh failed; keeping the last usable version",
				"event", "version_refresh_failed", "reason", wa.VersionFailureReason(err))
		})
	}()
	return &ownerHandle{owner: owner, refreshDone: refreshDone}, nil
}

// productionOwnerConfig is the owner configuration of the shipped binary. The link that WhatsApp requests right
// after pairing runs on a fresh client inside the owner; no setting or switch controls it, and the long-running
// shells never start a pairing window.
func productionOwnerConfig(deps ownerDeps, provider *wa.VersionProvider, sessions wa.SessionFactory) wa.OwnerConfig {
	return wa.OwnerConfig{
		Log:                deps.log,
		Store:              deps.store,
		Versions:           provider,
		Sessions:           sessions,
		ShellStartupBudget: deps.shell,
		StopBound:          shutdownTimeout,
		ReconcileFrom:      deps.reconcileFrom,
	}
}

// newOwner builds the owner; tests replace this factory.
var newOwner = productionOwner

// lifecycleFactory builds the lifecycle; tests replace it to drive signals.
var lifecycleFactory = newLifecycle

// Tests can inject the one-way failure latch without forcing a SQLite failure.
var toolStoreFailureSignal = (*store.Store).ToolStoreNotQuiescent

var stdioToolReader = func(st *store.Store) mcp.ChatContactReader { return st.ToolReader() }

var recoveryInteractive = terminalStreams

// stopStep is the owner's ordered cleanup: stop, then wait for the drain, before the store closes.
func (h *ownerHandle) stopStep() func(context.Context) error {
	return func(context.Context) error {
		h.owner.BeginStop()
		<-h.owner.Done()
		if h.refreshDone != nil {
			<-h.refreshDone
		}
		return h.owner.StopError()
	}
}

// runPair implements the pair command with the connection owner.
func runPair(cmd *command, args []string, s *streams) int {
	lc := lifecycleFactory(slog.New(slog.NewTextHandler(s.stderr, nil)))
	cfg, logger, code, ok := startup(cmd, args, s)
	if !ok {
		lc.close()
		return code
	}
	lc.setLogger(logger)
	if lc.ctx.Err() != nil {
		return lc.shutdown()
	}
	l, code, ok := acquireLock(cfg, logger, s)
	if !ok {
		lc.close()
		return code
	}
	lc.addStop("lock", func(context.Context) error { return l.Release() })
	logger.Info("lock acquired", "path", l.Path, "pid", os.Getpid())
	if lc.ctx.Err() != nil {
		return lc.shutdown()
	}
	st, code, ok := openStore(lc.ctx, cfg, logger, s)
	if !ok {
		lc.shutdown()
		return code
	}
	lc.addStoreStop(st.Close, st.Quiesced())
	if lc.ctx.Err() != nil {
		return lc.shutdown()
	}
	state, _, err := st.RunGuard(lc.ctx)
	if err != nil {
		fmt.Fprintln(s.stderr, "whatsapp-mcp: pair: invalid or missing run marker; external remediation is required")
		lc.shutdown()
		return exitError
	}
	if state == "unsafe" {
		ok := recoverOffline(lc.ctx, st, s)
		lc.requestStop("offline recovery finished")
		if lc.shutdown() != exitOK || !ok {
			return exitError
		}
		return exitOK
	}
	oh, err := newOwner(ownerDeps{ctx: lc.ctx, log: logger, store: st})
	if err != nil {
		fmt.Fprintf(s.stderr, "whatsapp-mcp: %s\n", safeError(err))
		if code := lc.shutdown(); code != exitOK {
			return code
		}
		return exitError
	}
	// A confirmed link ends with the run marker unsafe by design: any production Connect needs a
	// separately authorized offline recovery. That one outcome is reported as success with a
	// recovery notice; a storage fault or any other stop failure still fails the command.
	var linked, recoveryRequired atomic.Bool
	ownerStop := oh.stopStep()
	lc.addStop("owner", func(ctx context.Context) error {
		err := ownerStop(ctx)
		if err != nil && errors.Is(err, store.ErrUnsafeRun) && linked.Load() && !oh.owner.Health().StorageFault {
			recoveryRequired.Store(true)
			return nil
		}
		return err
	})
	success := pairingFlow(lc, oh, logger, s)
	linked.Store(success)
	lc.requestStop("pair finished")
	<-lc.ctx.Done()
	if code := lc.shutdown(); code != exitOK {
		reportStorageFailure(oh.owner, s)
		return code
	}
	if !success {
		reportStorageFailure(oh.owner, s)
		return exitError
	}
	if recoveryRequired.Load() {
		if reason := oh.owner.Health().QuietReason; reason != "" {
			fmt.Fprintf(s.stderr, "whatsapp-mcp: pair: linked. Offline recovery is required before the next run: the stop check failed (%s)\n", reason)
		} else {
			fmt.Fprintln(s.stderr, "whatsapp-mcp: pair: linked. Offline recovery is required before the next run: the connection used for pairing leaves the data directory marked unsafe")
		}
	} else if oh.owner.Health().QuietPassed {
		word := "connected"
		if snap, ok := oh.owner.PairingSnapshot(); ok && snap.Result == wa.PairingSucceeded {
			word = "linked"
		}
		fmt.Fprintf(s.stderr, "whatsapp-mcp: pair: %s. The saved session can be reused.\n", word)
	}
	if reportStorageFailure(oh.owner, s) {
		return exitError
	}
	return exitOK
}

// storageFailedMessage is the command's report of a message-storage failure, printed after the stop.
const storageFailedMessage = "whatsapp-mcp: message storage failed; messages may be missing. Fix the cause and start again."

// reportStorageFailure prints the storage message when the owner's terminal signal fired, and reports whether it
// did.
func reportStorageFailure(owner wa.Owner, s *streams) bool {
	select {
	case <-owner.Terminal():
		if s.diagnostics != nil {
			s.diagnostics.ReportTerminal(mcp.TerminalIngest)
			s.diagnostics.ReportHuman(mcp.HumanStorageFailure, 0)
			return true
		}
		fmt.Fprintln(s.stderr, storageFailedMessage)
		return true
	default:
		return false
	}
}

// waitShell waits for the first of the lifecycle's stop and the owner's terminal signal. A terminal signal
// requests the normal stop.
func waitShell(lc *lifecycle, oh *ownerHandle) {
	if oh != nil {
		select {
		case <-lc.ctx.Done():
		case <-oh.owner.Terminal():
			lc.requestStop("message storage failed")
		}
	}
	<-lc.ctx.Done()
}

// pairingFlow runs the pair journey and reports whether it succeeded. Pair exits successfully only
// with the durable identity plus a confirmed connection; every other outcome is a failure exit.
func pairingFlow(lc *lifecycle, oh *ownerHandle, logger *slog.Logger, s *streams) bool {
	owner := oh.owner
	events := make(chan wa.Event, 1)
	unsub := owner.Subscribe(func(ev wa.Event) {
		select {
		case events <- ev:
		default:
			// Keep the newest state notification rather than losing a terminal event behind
			// a full queue of stale transitions. Status itself is read from the owner.
			select {
			case <-events:
			default:
			}
			select {
			case events <- ev:
			default:
			}
		}
	})
	defer unsub()

	if err := owner.Start(lc.ctx); err != nil {
		fmt.Fprintf(s.stderr, "whatsapp-mcp: pair: %s\n", safeError(err))
		return false
	}
	if owner.Snapshot().LoggedIn {
		return waitSavedConnection(owner, events, s, lc.ctx, false)
	}
	return pairingWindowFlow(owner, events, s, lc.ctx)
}

// waitSavedConnection follows the saved-session attempt until it confirms or ends.
func waitSavedConnection(owner wa.Owner, events <-chan wa.Event, s *streams, ctx context.Context, afterPairing bool) bool {
	for {
		if ctx.Err() != nil {
			return false
		}
		status := owner.Snapshot()
		if status.Connected && status.LoggedIn {
			warnPendingRepairs(owner, s)
			return true
		}
		select {
		case ev := <-events:
			// Notifications can queue behind newer state changes; only inspect the latest one.
			for len(events) > 0 {
				ev = <-events
			}
			status := owner.Snapshot()
			if status.Connected && status.LoggedIn {
				warnPendingRepairs(owner, s)
				return true
			}
			switch ev.Phase {
			case wa.PhaseDisconnected:
				if afterPairing {
					fmt.Fprintln(s.stderr, "whatsapp-mcp: pair: linking could not be completed safely because the follow-up connection is not available; the phone may show a failure or, in some cases, a linked device; check Linked devices on the phone. Offline recovery is required before another attempt"+quietSuffix(owner))
					return false
				}
				fmt.Fprintln(s.stderr, "whatsapp-mcp: pair: the saved session did not connect; the identity was kept, no new pairing was started")
				return false
			case wa.PhaseLoggedOut, wa.PhaseStorageFailed:
				fmt.Fprintln(s.stderr, "whatsapp-mcp: pair: the saved session ended; the identity was kept")
				return false
			case wa.PhaseStopping:
				fmt.Fprintln(s.stderr, "whatsapp-mcp: pair: interrupted")
				return false
			}
		case <-ctx.Done():
			return false
		}
	}
}

// pairingWindowFlow runs one window to a terminal outcome, rendering the current code only.
func pairingWindowFlow(owner wa.Owner, events <-chan wa.Event, s *streams, ctx context.Context) bool {
	if _, err := owner.RequestPairing(context.Background()); err != nil {
		fmt.Fprintf(s.stderr, "whatsapp-mcp: pair: %s\n", safeError(err))
		return false
	}
	rendered := ""
	for {
		if ctx.Err() != nil {
			return false
		}
		snap, ok := owner.PairingSnapshot()
		if !ok {
			return false
		}
		switch snap.Result {
		case wa.PairingActive:
			// The owner already clears expired codes from the snapshot, so any code here is current.
			if snap.Code != "" && snap.Code != rendered {
				out, err := wa.RenderTerminal(snap.Code)
				if err != nil {
					fmt.Fprintf(s.stderr, "whatsapp-mcp: pair: %s\n", safeError(err))
					return false
				}
				if _, err := io.WriteString(s.stdout, out); err != nil {
					return false
				}
				rendered = snap.Code
			}
		case wa.PairingSucceeded:
			return waitSavedConnection(owner, events, s, ctx, true)
		case wa.PairingTimedOut:
			fmt.Fprintln(s.stderr, "whatsapp-mcp: pair: the pairing attempt timed out; an orphaned phone link may exist. Offline recovery is required before another attempt")
			return false
		case wa.PairingCancelled:
			fmt.Fprintln(s.stderr, "whatsapp-mcp: pair: the pairing attempt was cancelled")
			return false
		case wa.PairingFailed:
			fmt.Fprintln(s.stderr, "whatsapp-mcp: pair: the pairing attempt failed; the identity was kept, no keys were replaced")
			return false
		}
		select {
		case ev := <-events:
			for len(events) > 0 {
				ev = <-events
			}
			// Re-read the window before acting on notifications that may already be stale.
			if current, ok := owner.PairingSnapshot(); !ok || current.Result != wa.PairingActive {
				continue
			}
			switch ev.Phase {
			case wa.PhaseLoggedOut, wa.PhaseStorageFailed:
				fmt.Fprintln(s.stderr, "whatsapp-mcp: pair: the pairing attempt ended; the identity was kept")
				return false
			case wa.PhaseStopping:
				fmt.Fprintln(s.stderr, "whatsapp-mcp: pair: interrupted")
				return false
			}
		case <-ctx.Done():
			return false
		}
	}
}

// warnPendingRepairs emits the honest pending-repair warning after a successful pairing.
func warnPendingRepairs(owner wa.Owner, s *streams) {
	if owner.Health().RecoveryPending {
		fmt.Fprintln(s.stderr, "whatsapp-mcp: pair: device data repair is still pending; some history may sync later")
	}
}

func runServe(cmd *command, args []string, s *streams) int {
	return runShell("serve", cmd, args, s, func(ctx context.Context, lc *lifecycle, logger *slog.Logger, st *store.Store, s *streams, from *wa.LIDCursor) (*ownerHandle, bool) {
		oh, failed := attachOwner("serve", lc, logger, st, s, from)
		waitShell(lc, oh)
		return oh, failed
	})
}

var openStdioDownloads = media.OpenDownloads

func runStdio(cmd *command, args []string, s *streams) int {
	mcp.SetupDiagnosticSignals()
	local := *s
	local.diagnostics = mcp.NewDiagnostics(s.stderr, slog.LevelInfo)
	s = &local
	return runShell("stdio", cmd, args, s, func(ctx context.Context, lc *lifecycle, logger *slog.Logger, st *store.Store, s *streams, from *wa.LIDCursor) (*ownerHandle, bool) {
		// The allowed directories are checked before the owner exists, so a refused one stops the command before any
		// connection.
		cfg := s.config
		dirs, ok := prepareSending(lc, logger, cfg, s)
		if !ok {
			return nil, true
		}
		oh, failed := attachOwner("stdio", lc, logger, st, s, from)
		if failed || ctx.Err() != nil {
			return oh, failed
		}
		deviceWake := make(chan struct{}, 1)
		unsubscribe := oh.owner.Subscribe(func(wa.Event) {
			select {
			case deviceWake <- struct{}{}:
			default:
			}
		})
		defer unsubscribe()
		if oh.owner.Health().StorageFault {
			return oh, true
		}
		server := mcp.NewServer(mcp.NewSDKErrorLatch(), s.diagnostics)
		server.RegisterReadTools(stdioToolReader(st))
		sender, err := newSendService(cfg, st, oh.owner, dirs)
		if err != nil {
			s.diagnostics.ReportHuman(mcp.HumanStartupFailure, 0)
			return oh, true
		}
		server.RegisterSendTools(sender, sendClock)
		downloads := openStdioDownloads(ctx, media.DownloadOptions{Enabled: cfg.MediaDownloadEnabled, RetentionDays: cfg.MediaRetentionDays, DataDir: cfg.DataDir,
			Store: st, Port: wa.DownloadPortOf(oh.owner), Log: logger})
		lc.addStop("downloads", func(context.Context) error { return downloads.Close() })
		server.RegisterDownloadTool(downloads)
		session, err := server.ConnectStdio(ctx, s.stdin, s.stdout)
		if err != nil {
			if ctx.Err() != nil {
				return oh, false
			}
			s.diagnostics.ReportHuman(mcp.HumanStartupFailure, 0)
			return oh, true
		}
		lc.addStop("mcp", func(context.Context) error {
			if err := session.Close(); err != nil {
				if !s.diagnostics.Failed() {
					s.diagnostics.ReportTransportFailure()
				}
				return errMCPProtocol
			}
			return nil
		})
		for {
			select {
			case <-ctx.Done():
				return oh, false
			case <-oh.owner.Terminal():
				return oh, true
			case <-session.Stopped():
				return oh, false
			case <-deviceWake:
				if oh.owner.Health().StorageFault {
					return oh, true
				}
			}
		}
	})
}

var errMCPProtocol = errors.New("stdio MCP session failed")

// The send state of the process: one clock, and one send slot with its rate limits shared by every session.
var (
	sendClock  = media.SystemClock{}
	sendLimits = sync.OnceValue(func() *media.Limits { return media.NewLimits(sendClock) })
)

// prepareSending removes working directories an earlier run left behind and, when sending is enabled, checks and
// opens the allowed directories, creating the default outbox. It runs under the data-directory lock. The opened
// directories are closed after the owner has stopped.
func prepareSending(lc *lifecycle, logger *slog.Logger, cfg *config.Config, s *streams) ([]media.AllowedDir, bool) {
	if err := media.SweepWorkDirs(cfg.DataDir); err != nil {
		// A leftover that cannot be removed now does not keep the command from running.
		logger.Warn("leftover send working files could not be removed", "event", "send_sweep_failed")
	}
	dirs, err := config.OpenSendDirs(cfg)
	if err != nil {
		s.reportStartupError(err)
		return nil, false
	}
	lc.addStop("send directories", func(context.Context) error {
		config.CloseSendDirs(dirs)
		return nil
	})
	return dirs, true
}

// newSendService builds the send service on the configuration, the store's reads and the owner's send port. The
// tools get the service only.
func newSendService(cfg *config.Config, st *store.Store, owner wa.Owner, dirs []media.AllowedDir) (*media.Service, error) {
	return media.NewService(media.Options{
		Port:       wa.SendPortOf(owner),
		Store:      st,
		Limits:     sendLimits(),
		Clock:      sendClock,
		Recipients: cfg.SendAllowedRecipients,
		Dirs:       dirs,
		DataDir:    cfg.DataDir,
		FFmpeg:     cfg.FFmpeg,
	})
}

// runShell takes the data directory, attaches the owner and runs until a stop signal or stop
// request, then shuts down. The signal handler is installed before anything else, so an early signal
// still releases what was taken. The body's result makes a start failure an unsuccessful exit; a message-storage
// failure is reported after the stop and is an unsuccessful exit too.
func runShell(kind string, cmd *command, args []string, s *streams, body func(context.Context, *lifecycle, *slog.Logger, *store.Store, *streams, *wa.LIDCursor) (*ownerHandle, bool)) (result int) {
	handler := slog.Handler(slog.NewTextHandler(s.stderr, nil))
	if s.diagnostics != nil {
		handler = s.diagnostics.Handler()
	}
	lc := lifecycleFactory(slog.New(handler))
	defer lc.close()
	if d := s.diagnostics; d != nil {
		lc.keepSignalsDuringCleanup = true
		observed := make(chan struct{})
		if d.Failed() {
			lc.cancel()
		}
		go func() {
			defer close(observed)
			select {
			case <-d.Wake():
				lc.cancel()
			case <-lc.ctx.Done():
			}
		}()
		defer func() {
			lc.cancel()
			<-observed
			if !d.Finalize(lc.diagnosticFinalizing) {
				result = exitError
			}
		}()
	}
	cfg, logger, code, ok := startup(cmd, args, s)
	if !ok {
		return code
	}
	lc.setLogger(logger)
	if lc.ctx.Err() != nil {
		return lc.shutdown()
	}
	l, code, ok := acquireLock(cfg, logger, s)
	if !ok {
		return code
	}
	lc.addStop("lock", func(context.Context) error { return l.Release() })
	logger.Info("lock acquired", "path", l.Path, "pid", os.Getpid())
	if lc.ctx.Err() != nil {
		return lc.shutdown()
	}
	// The store's open and the identity reconciliation share one startup budget.
	budget, cancelBudget := context.WithTimeout(lc.ctx, startupBudget)
	defer cancelBudget()
	st, code, ok := openStore(budget, cfg, logger, s)
	if !ok {
		lc.shutdown()
		return code
	}
	lc.addStoreStop(st.Close, st.Quiesced())
	if kind == "stdio" {
		failed := toolStoreFailureSignal(st)
		report := sync.OnceFunc(func() { s.diagnostics.ReportTerminal(mcp.TerminalToolStore) })
		select {
		case <-failed:
			report()
			lc.shutdown()
			return exitError
		default:
		}
		observed := make(chan struct{})
		go func() {
			defer close(observed)
			select {
			case <-failed:
				// Do not make cancellation wait for a diagnostic write.
				lc.cancel()
				report()
			case <-lc.ctx.Done():
			}
		}()
		defer func() {
			<-observed
			// The closed channel is the latch. Even if EOF won the select, a
			// failure during cleanup takes precedence over the normal exit.
			select {
			case <-failed:
				report()
				result = exitError
			default:
			}
		}()
	}
	if lc.ctx.Err() != nil {
		return lc.shutdown()
	}
	state, _, err := st.RunGuard(lc.ctx)
	if err != nil || state != "clean" {
		if s.diagnostics != nil {
			s.diagnostics.ReportHuman(mcp.HumanRunMarkerFailure, 0)
		} else {
			fmt.Fprintf(s.stderr, "whatsapp-mcp: %s: unsafe or invalid run marker; offline recovery is required using pair\n", kind)
		}
		lc.shutdown()
		return exitError
	}
	from := startupReconcile(budget, st, logger)
	cancelBudget()
	if lc.ctx.Err() != nil {
		// A stop during the reconciliation stops the command like a stop at any other point of the start: the owner
		// is not started with a cancelled context.
		return lc.shutdown()
	}
	s.config = cfg
	oh, failed := body(lc.ctx, lc, logger, st, s, from)
	lc.requestStop("shell finished")
	<-lc.ctx.Done()
	code = lc.shutdown()
	if kind == "stdio" && oh != nil && oh.owner.Health().StorageFault {
		s.diagnostics.ReportTerminal(mcp.TerminalDevice)
		failed = true
	}
	if oh != nil && reportStorageFailure(oh.owner, s) {
		return exitError
	}
	if code != exitOK {
		return code
	}
	if failed {
		return exitError
	}
	return exitOK
}

// startupBudget bounds the store's open and the startup identity reconciliation together.
const startupBudget = 10 * time.Minute

// startupReconcile merges the data stored under mapped LIDs before the owner opens a generation, within what is
// left of the startup budget, and logs the result. Its failure never stops the command. A pass the budget ended
// returns its cursor, which the first generation continues; tests replace it.
var startupReconcile = func(ctx context.Context, st wa.LIDMergeStore, logger *slog.Logger) *wa.LIDCursor {
	res := wa.ReconcileLIDs(ctx, st, logger, "")
	status := "completed"
	switch {
	case res.Completed:
	case ctx.Err() != nil:
		status = "budget_exhausted"
	default:
		status = "incomplete"
	}
	logger.Info("identity reconciliation", "event", "lid_reconcile", "status", status, "merged", res.Merged,
		"failed", res.Failed, "skipped", res.Skipped)
	if res.Completed {
		return nil
	}
	return &wa.LIDCursor{After: res.Cursor}
}

// attachOwner creates the owner after the store cleanup registration, starts it and stays with the
// shell until stop. A start failure is reported and makes the shell exit unsuccessfully.
func attachOwner(kind string, lc *lifecycle, logger *slog.Logger, st *store.Store, s *streams, from *wa.LIDCursor) (*ownerHandle, bool) {
	oh, err := newOwner(ownerDeps{ctx: lc.ctx, log: logger, store: st, shell: true, reconcileFrom: from})
	if err != nil {
		if s.diagnostics != nil {
			s.diagnostics.ReportHuman(mcp.HumanStartupFailure, 0)
		} else {
			fmt.Fprintf(s.stderr, "whatsapp-mcp: %s\n", safeError(err))
		}
		lc.requestStop("owner failed")
		return nil, true
	}
	// Registered after the store stop, so shutdown runs owner first and the store closes after the
	// device writes drained.
	stopOwner := oh.stopStep()
	lc.addStop("owner", func(ctx context.Context) error {
		err := stopOwner(ctx)
		if kind != "stdio" || !oh.owner.Health().StorageFault || err != nil {
			reportShellStop(kind, oh.owner, err, s)
		}
		return err
	})
	if err := oh.owner.Start(lc.ctx); err != nil {
		if s.diagnostics != nil {
			s.diagnostics.ReportHuman(mcp.HumanStartupFailure, 0)
		} else {
			fmt.Fprintf(s.stderr, "whatsapp-mcp: %s: %s\n", kind, safeError(err))
		}
		lc.requestStop("owner start failed")
		return oh, true
	}
	logger.Info(kind+": connection owner running", "event", "owner_running")
	return oh, false
}

func notImplemented(cmd *command, s *streams) int {
	fmt.Fprintf(s.stderr, "whatsapp-mcp: %s is not implemented yet\n", cmd.name)
	return exitError
}

// startup parses the flags, loads and validates the configuration, builds the logger and prepares the
// data directory. When ok is false the command must return code at once.
func startup(cmd *command, args []string, s *streams) (cfg *config.Config, logger *slog.Logger, code int, ok bool) {
	cfg, logger, code, ok = loadStartup(cmd, args, s)
	if !ok {
		return nil, nil, code, false
	}
	if err := config.PrepareDataDir(cfg.DataDir); err != nil {
		s.reportStartupError(err)
		return nil, nil, exitError, false
	}
	return cfg, logger, exitOK, true
}

// loadStartup parses the flags, loads and validates the configuration and builds the logger. It
// does not touch the data directory.
func loadStartup(cmd *command, args []string, s *streams) (cfg *config.Config, logger *slog.Logger, code int, ok bool) {
	flags, code, ok := parseFlags(cmd, args, s)
	if !ok {
		return nil, nil, code, false
	}
	cfg, warnings, err := config.Load(config.Inputs{Flags: flags, Environ: s.environ, UserConfigDir: os.UserConfigDir})
	if err != nil {
		s.reportStartupError(err)
		// An unusable data directory is a problem with the environment, not with the arguments.
		var de *config.DataDirError
		if errors.As(err, &de) {
			return nil, nil, exitError, false
		}
		return nil, nil, exitUsage, false
	}
	if s.diagnostics != nil {
		s.diagnostics.SetLevel(cfg.LogLevel)
		logger = slog.New(s.diagnostics.Handler())
	} else {
		logger = slog.New(slog.NewTextHandler(s.stderr, &slog.HandlerOptions{Level: cfg.LogLevel, ReplaceAttr: utcTime}))
		slog.SetDefault(logger)
	}
	for _, w := range warnings {
		logger.Warn("unknown environment variable", "name", w.Name)
	}
	if cfg.Connect != "" {
		// A command that cannot relay must not run as if the URL had not been given.
		reason := "applies to the stdio command only"
		if cmd.name == "stdio" {
			reason = "is not implemented yet"
		}
		s.reportStartupError(&config.SettingError{Setting: "connect", Origin: cfg.Origin("connect"), Redacted: true, Reason: reason})
		return nil, nil, exitUsage, false
	}
	for _, attrs := range cfg.LogValues() {
		logger.LogAttrs(context.Background(), slog.LevelDebug, "config", attrs...)
	}
	return cfg, logger, exitOK, true
}

func acquireLock(cfg *config.Config, logger *slog.Logger, s *streams) (*lock.Lock, int, bool) {
	l, err := lock.Acquire(cfg.DataDir)
	if err != nil {
		var perms *private.Error
		if s.diagnostics != nil && errors.As(err, &perms) {
			s.diagnostics.ReportPrivateFile(mcp.PrivateLockFile, filepath.Join(cfg.DataDir, lock.FileName), perms.Fix)
			return nil, exitError, false
		}
		var he *lock.HeldError
		if !errors.As(err, &he) {
			err = &config.DataDirError{Dir: cfg.DataDir, Err: err}
		}
		s.reportStartupError(err)
		return nil, exitError, false
	}
	return l, exitOK, true
}

func (s *streams) reportStartupError(err error) {
	if s.diagnostics == nil {
		fmt.Fprintln(s.stderr, config.FormatError(err))
		return
	}
	var held *lock.HeldError
	var dir *config.DataDirError
	var file *config.FileError
	var perms *private.Error
	var setting *config.SettingError
	switch {
	case errors.As(err, &held):
		s.diagnostics.ReportHuman(mcp.HumanLockHeld, held.PID)
	case errors.As(err, &file) && mcp.SendSetting(file.Key):
		s.diagnostics.ReportSendSetting(file.Key, file.Line)
	case errors.As(err, &file):
		switch {
		case errors.As(file, &perms):
			s.diagnostics.ReportPrivateFile(mcp.PrivateConfigFile, file.Path, perms.Fix)
		case errors.Is(err, config.ErrFileTooLarge):
			s.diagnostics.ReportConfigFileTooLarge()
		default:
			s.diagnostics.ReportConfigFile(file.Line, file.Column, false)
		}
	case errors.As(err, &dir):
		if errors.As(dir, &perms) {
			s.diagnostics.ReportPrivateDirectory(dir.Dir, perms.Fix)
		} else {
			s.diagnostics.ReportHuman(mcp.HumanDataDirFailure, 0)
		}
	case errors.As(err, &setting) && setting.Setting == "log_level":
		if setting.Origin.Source == config.File {
			s.diagnostics.ReportConfigFile(0, 0, true)
		} else {
			s.diagnostics.ReportHuman(mcp.HumanLogLevelFailure, 0)
		}
	case errors.As(err, &setting) && mcp.SendSetting(setting.Setting):
		s.diagnostics.ReportSendSetting(setting.Setting, 0)
	default:
		s.diagnostics.ReportHuman(mcp.HumanUsageFailure, 0)
	}
}

// utcTime renders the log time in UTC.
func utcTime(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey && a.Value.Kind() == slog.KindTime {
		a.Value = slog.TimeValue(a.Value.Time().UTC())
	}
	return a
}

// openStore opens the database after the lock is held. It gives the whole startup, including schema upgrades,
// the approved 10 minutes. On failure it prints the safe error and returns the environment-error exit code.
func openStore(ctx context.Context, cfg *config.Config, logger *slog.Logger, s *streams) (*store.Store, int, bool) {
	ctx, cancel := context.WithTimeout(ctx, startupBudget)
	defer cancel()
	st, err := store.Open(ctx, cfg.DataDir, logger)
	if err != nil {
		if s.diagnostics != nil {
			var schema *store.SchemaError
			var storage *store.StorageError
			switch {
			case errors.Is(err, store.ErrSchemaTooNew) && errors.As(err, &schema):
				s.diagnostics.ReportNewerSchema(schema.Schema == "device", schema.Observed, schema.Supported)
			case errors.Is(err, store.ErrNotDatabase):
				s.diagnostics.ReportHuman(mcp.HumanNotDatabase, 0)
			case errors.As(err, &storage) && storage.Code == "not_private" && storage.PrivatePath != "":
				s.diagnostics.ReportPrivateFile(mcp.PrivateStorageFile, storage.PrivatePath, storage.Fix)
			default:
				s.diagnostics.ReportHuman(mcp.HumanStartupFailure, 0)
			}
		} else {
			fmt.Fprintln(s.stderr, "whatsapp-mcp: "+err.Error())
		}
		return nil, exitError, false
	}
	return st, exitOK, true
}

// safeError renders an error for the terminal. Text can originate outside this program, so every
// control character, including escape, carriage return, bell, backspace, tab, the C1 range and the
// Unicode line separators, becomes a question mark, and the length is bounded.
func safeError(err error) string {
	if err == nil {
		return ""
	}
	const maxRunes = 256
	var b strings.Builder
	count := 0
	for _, r := range err.Error() {
		if count == maxRunes {
			b.WriteString("...")
			break
		}
		if unicode.IsControl(r) || r == 0x2028 || r == 0x2029 {
			r = '?'
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}
