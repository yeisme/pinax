package hotreload

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// EnvInheritFlag signals a child process that it inherited a listening socket
	// and readiness pipe from a parent GracefulListener.
	EnvInheritFlag = "AGENTKIT_HOTRELOAD_INHERIT"
	// EnvListenerFD specifies the inherited listener file descriptor number (default 3).
	EnvListenerFD = "AGENTKIT_HOTRELOAD_LISTENER_FD"
	// EnvReadyFD specifies the inherited readiness pipe file descriptor number (default 4).
	EnvReadyFD = "AGENTKIT_HOTRELOAD_READY_FD"
	// EnvParentPID records the parent process PID during a hot upgrade handoff.
	EnvParentPID = "AGENTKIT_HOTRELOAD_PARENT_PID"

	// DefaultReadinessTimeout is how long the parent waits for a newly spawned
	// child to report healthy before aborting upgrade and falling back.
	DefaultReadinessTimeout = 5 * time.Second

	// DefaultDrainTimeout is the upper bound for draining in-flight HTTP requests.
	DefaultDrainTimeout = 30 * time.Second

	readySignalToken = "READY"
)

// ErrUpgradeUnsupported indicates fd-inheritance upgrades are unsupported on this platform.
var ErrUpgradeUnsupported = errors.New("hotreload: fd-inheritance upgrade unsupported on this platform")

// ErrUpgradeInProgress is returned when a second upgrade is triggered concurrently.
var ErrUpgradeInProgress = errors.New("hotreload: upgrade already in progress")

// ActivationSource describes how GracefulListener acquired its underlying socket.
type ActivationSource string

const (
	ActivationFresh     ActivationSource = "fresh"
	ActivationSystemd   ActivationSource = "systemd"
	ActivationInherited ActivationSource = "inherited"
)

// GracefulEventType classifies lifecycle transitions in GracefulListener.
type GracefulEventType string

const (
	EventListening       GracefulEventType = "listening"
	EventUpgradeStart    GracefulEventType = "upgrade_start"
	EventUpgradeReady    GracefulEventType = "upgrade_ready"
	EventUpgradeFallback GracefulEventType = "upgrade_fallback"
	EventDrainStart      GracefulEventType = "drain_start"
	EventDrainComplete   GracefulEventType = "drain_complete"
)

// GracefulEvent is a redacted operational event emitted by GracefulListener.
type GracefulEvent struct {
	Timestamp   time.Time         `json:"timestamp"`
	Type        GracefulEventType `json:"type"`
	Source      ActivationSource  `json:"source,omitempty"`
	Addr        string            `json:"addr,omitempty"`
	ChildPID    int               `json:"child_pid,omitempty"`
	ActiveConns int64             `json:"active_conns,omitempty"`
	Duration    time.Duration     `json:"duration,omitempty"`
	Error       string            `json:"error,omitempty"`
}

// GracefulConfig configures GracefulListener acquisition, upgrades, and draining.
type GracefulConfig struct {
	// Network passed to net.Listen when creating a fresh socket (default "tcp").
	Network string
	// Addr passed to net.Listen when creating a fresh socket (e.g. "127.0.0.1:8080").
	Addr string

	// Listener optionally wraps an already-opened net.Listener (primarily for tests
	// or callers that construct custom listeners).
	Listener net.Listener

	// SystemdFDIndex selects which systemd LISTEN_FDS slot to adopt (default 0 -> fd 3).
	SystemdFDIndex int
	// KeepActivationEnv preserves LISTEN_PID/LISTEN_FDS after adopting a systemd socket.
	KeepActivationEnv bool

	// BinaryPath overrides os.Executable() when spawning a replacement process.
	BinaryPath string
	// Args overrides os.Args[1:] when spawning a replacement process (if non-nil).
	Args []string
	// Env overrides os.Environ() when spawning a replacement process (if non-nil).
	Env []string
	// ChildStdout overrides stdout for the spawned replacement process (defaults to os.Stdout).
	ChildStdout io.Writer
	// ChildStderr overrides stderr for the spawned replacement process (defaults to os.Stderr).
	ChildStderr io.Writer

	// ReadinessTimeout bounds how long the parent waits for a replacement child to
	// signal ready and pass HealthProbe before killing the child and falling back.
	// Defaults to DefaultReadinessTimeout (5s).
	ReadinessTimeout time.Duration

	// DrainTimeout bounds http.Server.Shutdown(ctx) so long-lived SSE/MCP streams
	// cannot stall exit indefinitely. Defaults to DefaultDrainTimeout (30s).
	DrainTimeout time.Duration

	// ShutdownQuiesce is a brief grace period after closing the listener and
	// before calling http.Server.Shutdown so TCP connections accepted right at
	// handoff finish HTTP request header reads without hitting net/http's
	// shuttingDown() EOF window. Defaults to 25ms when <= 0; set < 0 to disable.
	ShutdownQuiesce time.Duration

	// HealthProbe is an optional parent-side check invoked after the child signals
	// READY on the handoff pipe. If it does not succeed before ReadinessTimeout,
	// the parent kills the child and falls back to serving itself.
	HealthProbe func(ctx context.Context) error

	// SelfHealthProbe is an optional child-side readiness check executed inside
	// ServeHTTP before signaling READY to the parent.
	SelfHealthProbe func(ctx context.Context) error

	// DisableSignals disables SIGINT/SIGTERM/SIGUSR2 handling inside ServeHTTP.
	DisableSignals bool
	// DisableSIGUSR2 disables SIGUSR2 upgrade handling while keeping SIGINT/SIGTERM.
	DisableSIGUSR2 bool

	// OnEvent receives redacted lifecycle events.
	OnEvent func(GracefulEvent)
}

// GracefulListener wraps a net.Listener with systemd socket activation,
// pure-Go SIGUSR2/fd-inheritance zero-downtime handoff, health-probe readiness
// fallback, and bounded http.Server.Shutdown draining.
type GracefulListener struct {
	ln     net.Listener
	cfg    GracefulConfig
	source ActivationSource

	readyPipe *os.File
	readyOnce sync.Once

	activeConns  atomic.Int64
	upgraded     atomic.Bool
	closed       atomic.Bool
	closeOnce    sync.Once
	closeErr     error
	lastChildPID atomic.Int64

	upgradeMu  sync.Mutex
	upgrading  atomic.Bool
	upgradeReq chan chan error
}

// NewGracefulListener acquires a listening socket according to priority:
//  1. Explicit cfg.Listener if supplied;
//  2. Inherited hot-upgrade fd (AGENTKIT_HOTRELOAD_INHERIT=1);
//  3. Systemd socket activation (LISTEN_PID == current PID && LISTEN_FDS >= 1);
//  4. Fresh net.Listen(cfg.Network, cfg.Addr).
func NewGracefulListener(cfg GracefulConfig) (*GracefulListener, error) {
	resolved := cfg
	if resolved.Network == "" {
		resolved.Network = "tcp"
	}
	if resolved.ReadinessTimeout <= 0 {
		resolved.ReadinessTimeout = DefaultReadinessTimeout
	}
	if resolved.DrainTimeout <= 0 {
		resolved.DrainTimeout = DefaultDrainTimeout
	}
	if resolved.ShutdownQuiesce == 0 {
		resolved.ShutdownQuiesce = 25 * time.Millisecond
	}

	var (
		ln        net.Listener
		readyPipe *os.File
		source    ActivationSource
		err       error
	)

	switch {
	case resolved.Listener != nil:
		ln = resolved.Listener
		source = ActivationFresh
	default:
		var ok bool
		ln, readyPipe, ok, err = adoptInheritedListener()
		if err != nil {
			return nil, err
		}
		if ok {
			source = ActivationInherited
		} else {
			ln, ok, err = adoptSystemdListener(resolved.SystemdFDIndex, !resolved.KeepActivationEnv)
			if err != nil {
				return nil, err
			}
			if ok {
				source = ActivationSystemd
			} else {
				if strings.TrimSpace(resolved.Addr) == "" {
					return nil, errors.New("hotreload: Addr is required when no inherited or systemd socket is present")
				}
				ln, err = net.Listen(resolved.Network, resolved.Addr)
				if err != nil {
					return nil, fmt.Errorf("hotreload: listen %s %s: %w", resolved.Network, resolved.Addr, err)
				}
				source = ActivationFresh
			}
		}
	}

	gl := &GracefulListener{
		ln:         ln,
		cfg:        resolved,
		source:     source,
		readyPipe:  readyPipe,
		upgradeReq: make(chan chan error, 1),
	}
	gl.emit(GracefulEvent{
		Timestamp: time.Now().UTC(),
		Type:      EventListening,
		Source:    source,
		Addr:      ln.Addr().String(),
	})
	return gl, nil
}

// Accept implements net.Listener and tracks live connections.
func (g *GracefulListener) Accept() (net.Conn, error) {
	c, err := g.ln.Accept()
	if err != nil {
		return nil, err
	}
	g.activeConns.Add(1)
	return &trackedConn{
		Conn: c,
		onClose: func() {
			g.activeConns.Add(-1)
		},
	}, nil
}

// Close implements net.Listener idempotently so closing the listener before
// http.Server.Shutdown does not produce a duplicate net.ErrClosed error.
func (g *GracefulListener) Close() error {
	g.closed.Store(true)
	g.closeOnce.Do(func() {
		g.closeErr = g.ln.Close()
	})
	return g.closeErr
}

// Addr implements net.Listener.
func (g *GracefulListener) Addr() net.Addr {
	return g.ln.Addr()
}

// ActivationSource reports how the listener was acquired (fresh, systemd, or inherited).
func (g *GracefulListener) ActivationSource() ActivationSource {
	return g.source
}

// Inherited reports whether this listener was handed off from a parent process.
func (g *GracefulListener) Inherited() bool {
	return g.source == ActivationInherited
}

// ActiveConns returns the current number of open connections accepted by this listener.
func (g *GracefulListener) ActiveConns() int64 {
	return g.activeConns.Load()
}

// Upgraded reports whether this listener successfully handed off to a child process.
func (g *GracefulListener) Upgraded() bool {
	return g.upgraded.Load()
}

// LastChildPID returns the PID of the most recently promoted replacement child, or 0.
func (g *GracefulListener) LastChildPID() int {
	return int(g.lastChildPID.Load())
}

// MarkReady notifies the parent process (when running as an inherited child)
// that this process is serving traffic and ready to take over. Calling MarkReady
// when not inherited or more than once is a safe no-op.
func (g *GracefulListener) MarkReady() error {
	var writeErr error
	g.readyOnce.Do(func() {
		if g.readyPipe == nil {
			return
		}
		_, writeErr = io.WriteString(g.readyPipe, readySignalToken+"\n")
		closeErr := g.readyPipe.Close()
		g.readyPipe = nil
		if writeErr == nil {
			writeErr = closeErr
		}
	})
	return writeErr
}

// AbortReady closes the parent readiness pipe without sending READY so the
// parent immediately falls back without waiting for the full readiness timeout.
func (g *GracefulListener) AbortReady() {
	g.readyOnce.Do(func() {
		if g.readyPipe == nil {
			return
		}
		_ = g.readyPipe.Close()
		g.readyPipe = nil
	})
}

// MarkReadyWithProbe runs probe (retrying briefly until ctx expires) and only
// signals READY to the parent when probe returns nil. If probe fails, the
// readiness pipe is closed without READY so the parent falls back immediately.
func (g *GracefulListener) MarkReadyWithProbe(ctx context.Context, probe func(context.Context) error) error {
	if probe == nil {
		return g.MarkReady()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, g.cfg.ReadinessTimeout)
		defer cancel()
	}

	var lastErr error
	for {
		if err := probe(ctx); err == nil {
			return g.MarkReady()
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			g.AbortReady()
			if lastErr != nil {
				return fmt.Errorf("hotreload: self health probe failed: %w", lastErr)
			}
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// HTTPHealthProbe returns a HealthProbe function that sends a GET request to
// healthURL and succeeds when status is 2xx.
func HTTPHealthProbe(healthURL string, client *http.Client) func(context.Context) error {
	if client == nil {
		client = &http.Client{Timeout: 1 * time.Second}
	}
	return func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("health probe returned HTTP %d", resp.StatusCode)
		}
		return nil
	}
}

// Upgrade spawns a replacement process inheriting this listener's file descriptor
// and waits for its readiness handshake (and optional HealthProbe) within
// ReadinessTimeout. If the child fails readiness or exits early, the child is
// terminated and reaped while the parent keeps serving without interruption.
func (g *GracefulListener) Upgrade(ctx context.Context) (int, error) {
	if !fdInheritanceSupported() {
		return 0, ErrUpgradeUnsupported
	}
	if !g.upgrading.CompareAndSwap(false, true) {
		return 0, ErrUpgradeInProgress
	}
	defer g.upgrading.Store(false)

	g.upgradeMu.Lock()
	defer g.upgradeMu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}

	start := time.Now()
	g.emit(GracefulEvent{
		Timestamp:   start.UTC(),
		Type:        EventUpgradeStart,
		Addr:        g.Addr().String(),
		ActiveConns: g.ActiveConns(),
	})

	lnFile, err := dupListenerFile(g.ln)
	if err != nil {
		g.emitFallback(0, start, err)
		return 0, err
	}

	readyR, readyW, err := os.Pipe()
	if err != nil {
		_ = lnFile.Close()
		g.emitFallback(0, start, err)
		return 0, fmt.Errorf("hotreload: create readiness pipe: %w", err)
	}
	defer readyR.Close()

	binPath := g.cfg.BinaryPath
	if binPath == "" {
		binPath, err = os.Executable()
		if err != nil {
			_ = lnFile.Close()
			_ = readyW.Close()
			g.emitFallback(0, start, err)
			return 0, fmt.Errorf("hotreload: resolve executable: %w", err)
		}
	}

	args := g.cfg.Args
	if args == nil {
		args = os.Args[1:]
	}

	cmd := exec.Command(binPath, args...)
	cmd.Env = buildUpgradeEnv(g.cfg.Env)
	if g.cfg.ChildStdout != nil {
		cmd.Stdout = g.cfg.ChildStdout
	} else {
		cmd.Stdout = os.Stdout
	}
	if g.cfg.ChildStderr != nil {
		cmd.Stderr = g.cfg.ChildStderr
	} else {
		cmd.Stderr = os.Stderr
	}
	// ExtraFiles[0] => fd 3 (listener), ExtraFiles[1] => fd 4 (ready pipe).
	cmd.ExtraFiles = []*os.File{lnFile, readyW}

	if err := cmd.Start(); err != nil {
		_ = lnFile.Close()
		_ = readyW.Close()
		g.emitFallback(0, start, err)
		return 0, fmt.Errorf("hotreload: start replacement process: %w", err)
	}

	// Close parent copies immediately so EOF on readyR reflects child exit/abort.
	_ = lnFile.Close()
	_ = readyW.Close()

	childPID := cmd.Process.Pid
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	readyCh := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(readyR)
		if scanner.Scan() && strings.TrimSpace(scanner.Text()) == readySignalToken {
			readyCh <- nil
			return
		}
		if scanErr := scanner.Err(); scanErr != nil {
			readyCh <- fmt.Errorf("readiness pipe read error: %w", scanErr)
			return
		}
		readyCh <- errors.New("child closed readiness pipe before signaling READY")
	}()

	probeCtx, cancelProbe := context.WithTimeout(ctx, g.cfg.ReadinessTimeout)
	defer cancelProbe()

	var readyErr error
	select {
	case err := <-readyCh:
		readyErr = err
	case exitErr := <-waitCh:
		if exitErr != nil {
			readyErr = fmt.Errorf("replacement child exited before ready: %w", exitErr)
		} else {
			readyErr = errors.New("replacement child exited cleanly before signaling READY")
		}
		g.emitFallback(childPID, start, readyErr)
		return 0, readyErr
	case <-probeCtx.Done():
		readyErr = fmt.Errorf("replacement child did not signal READY within %s: %w", g.cfg.ReadinessTimeout, probeCtx.Err())
	}

	if readyErr == nil && g.cfg.HealthProbe != nil {
		readyErr = waitForHealthProbe(probeCtx, g.cfg.HealthProbe, waitCh)
	}

	if readyErr != nil {
		killAndReap(cmd.Process, waitCh)
		g.emitFallback(childPID, start, readyErr)
		return 0, readyErr
	}

	g.upgraded.Store(true)
	g.lastChildPID.Store(int64(childPID))
	g.emit(GracefulEvent{
		Timestamp:   time.Now().UTC(),
		Type:        EventUpgradeReady,
		Addr:        g.Addr().String(),
		ChildPID:    childPID,
		ActiveConns: g.ActiveConns(),
		Duration:    time.Since(start),
	})
	return childPID, nil
}

// ShutdownServer gracefully drains srv using http.Server.Shutdown bounded by
// DrainTimeout (or ctx deadline, whichever is sooner), ensuring in-flight
// requests finish without drops while preventing hung streams from blocking exit.
func (g *GracefulListener) ShutdownServer(ctx context.Context, srv *http.Server) error {
	if srv == nil {
		return g.Close()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	drainCtx := ctx
	var cancel context.CancelFunc
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > g.cfg.DrainTimeout {
		drainCtx, cancel = context.WithTimeout(ctx, g.cfg.DrainTimeout)
		defer cancel()
	}

	start := time.Now()
	g.emit(GracefulEvent{
		Timestamp:   start.UTC(),
		Type:        EventDrainStart,
		Addr:        g.Addr().String(),
		ActiveConns: g.ActiveConns(),
	})

	// Stop accepting new connections first so all new arrivals go to the child
	// (when upgrading), then briefly quiesce active connections before flipping
	// http.Server's shuttingDown flag so freshly accepted connections complete
	// readRequest without encountering EOF.
	_ = g.Close()
	if g.cfg.ShutdownQuiesce > 0 && g.ActiveConns() > 0 {
		qTimer := time.NewTimer(g.cfg.ShutdownQuiesce)
		select {
		case <-qTimer.C:
		case <-drainCtx.Done():
			qTimer.Stop()
		}
	}

	err := srv.Shutdown(drainCtx)
	if err != nil {
		// Enforce strict upper bound when long-lived streams outlive DrainTimeout.
		_ = srv.Close()
	}

	ev := GracefulEvent{
		Timestamp:   time.Now().UTC(),
		Type:        EventDrainComplete,
		Addr:        g.Addr().String(),
		ActiveConns: g.ActiveConns(),
		Duration:    time.Since(start),
	}
	if err != nil {
		ev.Error = RedactString(err.Error())
	}
	g.emit(ev)
	return err
}

// TriggerUpgrade programmatically requests ServeHTTP to execute a zero-downtime
// upgrade handoff (equivalent to receiving SIGUSR2). It returns the upgrade
// outcome once readiness succeeds or falls back.
func (g *GracefulListener) TriggerUpgrade(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	reply := make(chan error, 1)
	select {
	case g.upgradeReq <- reply:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ServeHTTP serves srv on this GracefulListener, signals readiness if inherited,
// handles SIGUSR2/TriggerUpgrade zero-downtime handoffs with automatic fallback,
// and drains in-flight requests cleanly on SIGINT/SIGTERM/ctx cancellation.
func (g *GracefulListener) ServeHTTP(ctx context.Context, srv *http.Server) error {
	if srv == nil {
		return errors.New("hotreload: nil http.Server")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	serveErrCh := make(chan error, 1)
	go func() {
		err := srv.Serve(g)
		if errors.Is(err, http.ErrServerClosed) || (g.closed.Load() && errors.Is(err, net.ErrClosed)) {
			err = nil
		}
		serveErrCh <- err
	}()

	if g.Inherited() {
		if err := g.MarkReadyWithProbe(ctx, g.cfg.SelfHealthProbe); err != nil {
			_ = g.ShutdownServer(context.Background(), srv)
			<-serveErrCh
			return err
		}
	}

	var shutdownSig <-chan os.Signal
	stopShutdown := func() {}
	var usr2Sig <-chan os.Signal
	stopUSR2 := func() {}
	if !g.cfg.DisableSignals {
		shutdownSig, stopShutdown = notifyShutdownSignals()
		if !g.cfg.DisableSIGUSR2 {
			usr2Sig, stopUSR2 = notifySIGUSR2()
		}
	}
	defer stopShutdown()
	defer stopUSR2()

	for {
		select {
		case err := <-serveErrCh:
			return err
		case <-ctx.Done():
			drainErr := g.ShutdownServer(context.Background(), srv)
			serveErr := <-serveErrCh
			if drainErr != nil {
				return drainErr
			}
			return serveErr
		case <-shutdownSig:
			drainErr := g.ShutdownServer(context.Background(), srv)
			serveErr := <-serveErrCh
			if drainErr != nil {
				return drainErr
			}
			return serveErr
		case <-usr2Sig:
			if _, err := g.Upgrade(ctx); err != nil {
				// Automatic fallback: keep serving on the existing listener.
				continue
			}
			drainErr := g.ShutdownServer(context.Background(), srv)
			serveErr := <-serveErrCh
			if drainErr != nil {
				return drainErr
			}
			return serveErr
		case reply := <-g.upgradeReq:
			_, err := g.Upgrade(ctx)
			reply <- err
			if err != nil {
				// Automatic fallback: keep serving on the existing listener.
				continue
			}
			drainErr := g.ShutdownServer(context.Background(), srv)
			serveErr := <-serveErrCh
			if drainErr != nil {
				return drainErr
			}
			return serveErr
		}
	}
}

func (g *GracefulListener) emit(ev GracefulEvent) {
	if g.cfg.OnEvent != nil {
		g.cfg.OnEvent(ev)
	}
}

func (g *GracefulListener) emitFallback(childPID int, start time.Time, err error) {
	msg := ""
	if err != nil {
		msg = RedactString(err.Error())
	}
	g.emit(GracefulEvent{
		Timestamp:   time.Now().UTC(),
		Type:        EventUpgradeFallback,
		Addr:        g.Addr().String(),
		ChildPID:    childPID,
		ActiveConns: g.ActiveConns(),
		Duration:    time.Since(start),
		Error:       msg,
	})
}

func waitForHealthProbe(ctx context.Context, probe func(context.Context) error, waitCh <-chan error) error {
	var lastErr error
	for {
		if err := probe(ctx); err == nil {
			return nil
		} else {
			lastErr = err
		}
		select {
		case exitErr := <-waitCh:
			if exitErr != nil {
				return fmt.Errorf("replacement child exited during health probe: %w", exitErr)
			}
			return errors.New("replacement child exited before passing health probe")
		case <-ctx.Done():
			if lastErr != nil {
				return fmt.Errorf("replacement child health probe failed: %w", lastErr)
			}
			return ctx.Err()
		case <-time.After(30 * time.Millisecond):
		}
	}
}

func killAndReap(proc *os.Process, waitCh <-chan error) {
	if proc == nil {
		return
	}
	_ = terminateProcess(proc)
	select {
	case <-waitCh:
		return
	case <-time.After(300 * time.Millisecond):
	}
	_ = proc.Kill()
	select {
	case <-waitCh:
	case <-time.After(1 * time.Second):
	}
}

func buildUpgradeEnv(base []string) []string {
	if base == nil {
		base = os.Environ()
	}
	out := make([]string, 0, len(base)+4)
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case EnvInheritFlag, EnvListenerFD, EnvReadyFD, EnvParentPID,
			"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES":
			continue
		}
		out = append(out, kv)
	}
	out = append(out,
		EnvInheritFlag+"=1",
		EnvListenerFD+"=3",
		EnvReadyFD+"=4",
		EnvParentPID+"="+strconv.Itoa(os.Getpid()),
	)
	return out
}

type trackedConn struct {
	net.Conn
	once    sync.Once
	onClose func()
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		if c.onClose != nil {
			c.onClose()
		}
	})
	return err
}
